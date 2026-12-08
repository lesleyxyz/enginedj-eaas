# Architecture

`enginedj-eaas` is a Go implementation of **EAAS**, the protocol Engine DJ uses
to share its library with Engine OS players ("Engine Remote Library"): UDP
discovery, the `enginelibrary.v1` / `networktrust.v1` gRPC services and the
HTTP file server. It can act as a **library host** (players browse, search and
load tracks from it, exactly as from Engine DJ 5.1.0) and as a **client** (talk
to Engine DJ or to another host the way a player does). The wire protocol is
specified in [PROTOCOL.md](PROTOCOL.md); this document explains the code.

```
                  players (SC LIVE 4, Prime …) / Engine DJ
                                │
          UDP 11224             │ gRPC 50010 (h2c)          HTTP 50020
     ┌────────────────┐  ┌──────┴──────────────────┐  ┌──────────────────┐
     │ discovery      │  │ server                  │  │ server (http.go) │
     │ Beacon         │  │ EngineLibraryService    │  │ /ping /download  │
     │ Discoverer     │  │ NetworkTrustService     │  └────────┬─────────┘
     └────────────────┘  │ event hub, trust queue  │           │
                         └──────┬──────────────────┘           │
                                │ library.Library (+Writer, +Watcher)
             ┌──────────────────┼───────────────────────┐
             │                  │                       │
     library/memory        store (SQLite,          enginedb (Engine DJ's
     (in code)             managed library)        own m.db, read/write)
```

## Packages

| package | role |
|---|---|
| `proto/` | The `.proto` files **exactly as compiled into Engine DJ 5.1.0 and Engine OS 5.0.4** — regenerated from the descriptors embedded in both binaries (`re/tools/descdump`), with a test proving byte-equivalence. |
| `gen/` | Generated Go code (`go generate ./proto`). |
| `discovery/` | Discovery datagrams (Qt `QDataStream` layout), `Beacon` (answer requests the way Engine DJ does) and `Discover` (find hosts the way players do). |
| `server/` | The library host: gRPC services, HTTP file server, event hub, trust policy, discovery wiring. Reproduces Engine DJ's statuses, messages, paging, event framing and quirks (`Compat` toggles the quirks). |
| `client/` | A client that behaves like an Engine OS player: trust request, `GetLibrary`, paged `GetTracks`, `GetTrack`, downloads with the player's URL encoding, `EventStream`, `PutEvents`. |
| `library/` | The backend contract (`Library`, `Writer`, `Watcher`), the domain model, and Engine DJ's **query semantics** (`Select`, `Search`, `Options`) implemented once for every backend. |
| `library/memory/` | In-memory backend: build a library in code. |
| `store/` | Persistent managed library (SQLite): import files/folders with tags, artwork, playlists, smartlists; keeps what players write back. |
| `enginedb/` | Serve an existing Engine DJ library database (`Engine Library/Database2/m.db`) without Engine DJ. |
| `perfdata/` | Codecs for Engine's performance-data blobs (beat grid, overview waveforms, quick cues, loops) and their protocol mapping. |
| `conformance/` | Record a host's answers to a case file and compare recordings (Engine DJ vs this server). |
| `cmd/eaasd` | Daemon: serve a folder, a store or an Engine library; loopback admin API (resync, imports, playlists). |
| `cmd/eaas` | CLI client: discover, trust, browse, search, download, watch events, raw RPC calls. |
| `cmd/eaas-conformance` | Record/compare conformance runs. |
| `cmd/eaas-probe` | Research probe: a deliberately simple host that logs every interaction. |
| `re/` | Reverse-engineering workspace: tools, findings (`re/findings/*.md`), evidence. Not published in this repository; tests that replay its recordings skip when it is absent. |

## The backend contract

A backend implements `library.Library` (read side). The server never caches:
players re-query after events, so every call must reflect current data.

* **Identity** — `Info().ID` is the database UUID; every `TrackID` is
  `"<number> <that uuid>"` and `library_id` is either empty or that UUID.
* **Tracks** — metadata only; artwork is fetched per page through
  `Artwork(ArtworkID)` so large libraries stay cheap.
* **Lists** — `Playlists()` returns the tree in display order;
  `PlaylistTracks(id)` a plain list's members followed by its descendants'
  (Engine DJ lists a list's own entries, which its editor fills with the
  descendants' tracks too); `SmartlistTracks(id)` evaluates rules.
* **Media** — `Track.Media.Path` is announced to players as `<path>` and
  requested back under `/download/`; `OpenMedia(path)` must refuse anything that
  is not a track's media (`ErrForbidden` → 403) and report missing files
  (`ErrNotFound` → 404, and `GetTrack` → `ABORTED "Could not locate track"`).

Optional capabilities:

* `library.Writer` — persist what players send in `PutEvents` (analysed BPM/key,
  beat grid, waveforms, cues, loops) with Engine DJ's replacement rules. Writes
  through `Writer` must not be echoed through `Watcher`; the server broadcasts
  them itself (the writing device gets one copy, every other device two — as
  Engine DJ does).
* `library.Watcher` — report your own changes; the server turns them into
  `EventStream` events. `HierarchyChanged` → players reload the playlist tree;
  `ContentChanged{ids}` → players re-fetch those lists if displayed (`"0"` is the
  collection); `TracksChanged` / `PerformanceDataChanged` → full records are pushed.

`Server.Resync()` sends the "reload everything" pair Engine DJ opens every event
stream with; `Server.Publish()` pushes a single change.

### Optional capabilities for custom storage and search

A backend that keeps its own storage or search engine can take over more of
the work. Each capability is an extra interface the server detects with a type
assertion (`library/extend.go`); implement only what you need.

| capability | replaces | use it to |
|---|---|---|
| `library.Searcher` — `SearchTracks(ctx, SearchQuery) ([]*Track, error)` | the built-in Engine DJ search over `Tracks()` | interpret the search box freely (query language, external catalogue, tracks created on the fly). You get the raw text the DJ typed, the fields, filters and sort; results come back as **full tracks** in display order. |
| `library.FilterProvider` — `SearchFilters(ctx, SearchQuery) (FilterOptions, error)` | the built-in `GetSearchFilters` over `Tracks()` | keep the genre/artist/album/BPM/key lists consistent with your search. |
| `library.TrackLister` — `ListTracks(ctx, ListType, id) ([]*Track, error)` | `Tracks()` + `PlaylistTracks`/`SmartlistTracks` + per-row `Track()` | return the collection, a playlist or a smartlist as **full tracks in one call**; the server then never scans the collection or looks rows up one by one. |
| `Track.Artwork []byte` (field) | per-row `Artwork(ArtworkID)` | inline the list thumbnail (JPEG/PNG, ideally ≤ 256 px; keep a 25-track page well under the players' 4 MB message limit). |
| `library.TrackQuerier` — `QueryTracks(ctx, ListQuery) ([]*Track, error)` | list resolution, `library.Select` filtering and sorting for `GetTracks` | answer `GetTracks` completely in your own order (no re-sorting, no tie-breaker); `enginedb` runs Engine DJ's SQL this way. |
| `library.MediaStater` — `StatMedia(ctx, path) (int64, error)` | `OpenMedia` in `GetTrack` | check existence and size only, as Engine DJ does (an empty file is loadable; its download then 404s). |
| `library.LoadObserver` — `TrackLoading(ctx, TrackID)` | — | learn when a player loads a track onto a deck (players don't say which deck). |
| `library.CallerFrom(ctx)` | — | every call made on a player's behalf carries the player's address and the RPC name (`"HTTP"` for downloads). |

Whatever the capabilities, `Track(id)`, `PerformanceData(id)` and
`OpenMedia(path)` must resolve every track you ever hand out: that is how a
player loads a result (`GetTrack` + download). Sorting and filtering of list
results still follow Engine DJ's semantics (`library.Select`) unless the
results come from a `Searcher`, which returns its own order.

Observed player behaviour worth designing for (SC LIVE 4, Engine OS 5.0.4):
it sends one `SearchTracks` per keystroke with fields `[TITLE, ARTIST]` and sort
`[DATE_ADDED]`, followed by a `GetSearchFilters`; it loads by `GetTrack`
and then downloads the whole file; after its own analysis it writes back a
provisional BPM of 120 and then the real BPM, key, beat grid and waveforms.
`cmd/eaas-playground` is a worked example using all of the above.

## Query semantics

`library.Select` (GetTracks), `library.Search` (SearchTracks) and
`library.Options` (GetSearchFilters) reproduce Engine DJ's SQL behaviour:
ASCII-case-insensitive `LIKE '%word%'` per word across the chosen fields, exact
`IN` filters (BPM by rounded value, key by index), `UPPER()` text ordering,
Camelot key ordering, NULLs first, stable paging. They are validated against
recorded Engine DJ 5.1.0 answers (`library/conformance_test.go`). The model
has no NULL distinct from `""`/0, so these semantics are close but not exact
where both occur; `enginedb` instead runs Engine DJ's own SQL and matches live
run 2 exactly (`enginedb/conformance_test.go`).

## Fidelity choices

The server reproduces Engine DJ 5.1.0 as observed on the wire, including:
`UNIMPLEMENTED` with an empty message for `GetLibraries`, `GetCredentials` and the
history calls; `ABORTED` with Engine DJ's exact messages for data errors; no
trust enforcement; the stream-start event pair; per-stream write coalescing;
keep-alive tolerance for the players' 2-second HTTP/2 pings (Engine DJ sets
`max_ping_strikes = 0`; grpc-go's default policy would hang up on players);
cpp-httplib-style HTTP (`Error Status:<code>\0` bodies, `Keep-Alive: timeout=5,
max=5`, no `Date`). Deviations that cannot be expressed in grpc-go (e.g. exact
HTTP/2 SETTINGS values) are listed in PROTOCOL.md.

## Extending

* **New storage** — implement `library.Library` (and optionally `Writer` /
  `Watcher`) and pass it in `server.Config.Library`. Use `library/memory` as a
  template; query semantics come for free.
* **Access control** — implement `server.TrustPolicy` (Engine DJ asks the user;
  trust is informational and never enforced).
* **Custom announcements** — `server.Config` sets the announced UUID, name and
  version; use a stable UUID so players keep recognising the library.
* **Clients** — `client.Client` exposes the typed helpers and the raw gRPC
  connection for anything else.
