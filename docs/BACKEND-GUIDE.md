# Writing your own backend

This guide is for building your own storage and search behind the EAAS
server in this module, so Engine OS players (tested: Denon SC LIVE 4) browse,
search and load from it while staying standalone. You implement Go interfaces;
the `server` package handles discovery, gRPC, HTTP downloads, events and every
Engine DJ quirk.

The rest of the docs, when you need them:
* [ARCHITECTURE.md](ARCHITECTURE.md) — packages and the contract in brief.
* [PROTOCOL.md](PROTOCOL.md) — the wire protocol (you only need it for exact
  list/search semantics, §8–9, events, §14, and player behaviour, §16).
* `cmd/eaas-example` — the smallest working backend (about 200 lines);
  `cmd/eaas-playground` — every capability in use (command-line search,
  generated tracks, live folders, suggestions API).

## 1. Run the example first

```sh
go run ./cmd/eaas-example -dir C:/Music -name "My Backend"
```

On the player, pick the source "My Backend". Load a track, open
"Recently loaded", type in the search box. Only one EAAS host can run per
computer (ports UDP 11224, TCP 50010 and 50020; players always download from
50020), so stop Engine DJ, `eaasd` and the playground first.

## 2. The required part: `library.Library`

```go
type Library interface {
	Info(ctx) (Info, error)                       // library UUID (+ name)
	Playlists(ctx) ([]*Playlist, error)           // the folder tree, display order
	Tracks(ctx) ([]*Track, error)                 // the whole collection
	PlaylistTracks(ctx, id) ([]TrackID, error)    // a folder's tracks, in order
	SmartlistTracks(ctx, id) ([]TrackID, error)   // or ErrNotFound
	Track(ctx, id) (*Track, error)                // or ErrNotFound
	PerformanceData(ctx, id) (*PerformanceData, error) // nil, nil = none
	Artwork(ctx, artworkID) ([]byte, error)
	OpenMedia(ctx, path) (MediaFile, error)       // the audio file
}
```

Rules that matter:

| rule | why |
|---|---|
| `Info().ID` is a UUID that never changes; every `TrackID` is `{Number, Database: that UUID}` | players remember track ids across sessions. Tracks from other sources may carry their own UUID (safe, Engine DJ does it), but keep each source's UUID stable. |
| Track numbers ≤ 2³¹−1 | players and Engine DJ parse them as integers; Engine DJ crashes on huge numbers. |
| Playlist ids are decimal strings (`"1"`, `"2001"`); smartlist ids are UUIDs | players send them back with the list type; a non-numeric id for a plain playlist is an error. |
| Unknown playlist → empty slice, not an error; unknown smartlist → `ErrNotFound` | matches Engine DJ. |
| Return current data on every call; don't expect the server to cache | players re-query after events. |
| `Media.Path` is what players request back; announce absolute, forward-slash paths | `OpenMedia` must return `ErrForbidden` for anything that is not one of your tracks (it is reachable over the network) and `ErrNotFound` for a missing file. |
| `PerformanceData` may be `nil` | the player then analyses the track itself (beat grid, waveform, BPM, key) and sends the result back (see §4). |
| `Track.Key` uses Engine's index (0 = 8B, 1 = 8A, … see `library/model.go`); unknown = `library.NoKey` | the server renders Camelot names. |
| Artwork: ≤ 256 px JPEG/PNG | players fetch 20–25 tracks per message with a 4 MB limit; big covers break lists. |

## 3. Optional capabilities

Implement an extra interface and the server uses it (type assertion; see
`library/extend.go`):

| interface | you get | use it for |
|---|---|---|
| `library.Searcher` `SearchTracks(ctx, SearchQuery) ([]*Track, error)` | the raw text the DJ typed, **on every keystroke**, plus fields/filters/sort; you return full tracks in display order | your own search engine, a query language, external catalogues, tracks created on the fly (they must then resolve through `Track` and `OpenMedia`) |
| `library.FilterProvider` `SearchFilters(ctx, SearchQuery) (FilterOptions, error)` | the genre/artist/album/BPM/key lists shown under search results | keep them consistent with your search. **Never fail it**: if it errors the player shows the whole search as an error. |
| `library.TrackLister` `ListTracks(ctx, ListType, id) ([]*Track, error)` | list contents as full tracks in one call | storage that queries per list; the server then never calls `Tracks()` or `Track()` per row |
| `library.TrackQuerier` `QueryTracks(ctx, ListQuery) ([]*Track, error)` | the whole GetTracks request (list, filters, sort) | answering lists entirely yourself, in your own order: the server does not re-sort (e.g. keep your ranking even though players ask smartlists for date-added order) |
| `library.MediaStater` `StatMedia(ctx, path) (int64, error)` | a size check when a track is loaded | remote or generated audio: confirm existence and size without opening the file |
| `Track.Artwork []byte` (field) | inline thumbnail | skips one `Artwork()` call per row |
| `library.LoadObserver` `TrackLoading(ctx, TrackID)` | a call when a deck loads a track (not which deck) | history, "what next" folders, telling your other programs |
| `library.Writer` | `UpdateTrackAnalysis` (BPM, key) and `UpdatePerformanceData` (beat grid, waveforms, cues, loops) from the player | keep the player's analysis and the DJ's cues; reload is then instant |
| `library.Watcher` `Watch(ctx) <-chan Change` | a way to push changes | live folders (§5) |
| `library.CallerFrom(ctx)` | the player's address and RPC name on every call | per-player behaviour |

What the SC LIVE 4 actually sends (observed): search = one `SearchTracks` per
keystroke with fields `[TITLE, ARTIST]`, 20 per page, sorted by date added,
then a `GetSearchFilters`; a new keystroke cancels the previous stream.
Category entries under the results send one filter (Camelot key names such as
`"8A"`, BPM as a list of whole numbers ± the player's tolerance). Answer fast.

## 4. What the player writes back

After loading a track without analysis the player sends, through `Writer`:
first a provisional BPM of **120** (ignore it if you can tell), then the real
BPM and key, the beat grid and waveforms; every hot cue/loop edit later sends
the full cue/loop set again. Store the blobs as they are (formats: `perfdata/`,
PROTOCOL.md §11) and return them from `PerformanceData`. The server tells the
other players itself; **do not** emit Watch changes for these writes.

## 5. Pushing changes to the player

Send a `library.Change` on your `Watch` channel:

| change | the player | use it when |
|---|---|---|
| `ContentChanged{PlaylistIDs}` (`"0"` = collection) | re-fetches those lists **if one is on screen** | a folder's contents changed: this is the one you want most of the time |
| `HierarchyChanged` | re-reads the whole folder tree | folders added, removed, renamed or moved — sparingly |
| `TracksChanged{TrackIDs}` | updates title/artist/key of tracks it holds (loaded decks); rows on screen are **not** refreshed | renaming a loaded track |
| `PerformanceDataChanged{TrackIDs}` | replaces cues/loops/waveforms of tracks it holds | pushing cues to a loaded track |

`server.Server.Resync()` sends the "reload everything" pair.

## 6. Pitfalls we hit on real hardware

* **Renaming folders on every event** (e.g. "After: <track>" on each load)
  sends a hierarchy change each time; the SC LIVE 4 then sometimes leaves the
  list on screen empty until reopened. Prefer stable folder names and
  `ContentChanged`; if you must rename, also send a `ContentChanged` for the
  open lists ~0.7 s later (the playground does this).
* A row's title on screen doesn't change with `TracksChanged`; send
  `ContentChanged` for its folder.
* Key filters: Engine DJ only matches key **numbers**, so the player's Key
  categories (which send Camelot names) show nothing. Set
  `server.Compat.FixPlayerFilters` (or handle it in your `Searcher`).
* Keep track numbers small and ids stable; don't reuse numbers for other tracks.
* Generated or remote audio: the player downloads the **whole file** before
  playing, needs the size up front (`MediaFile.Size`), and analyses short mono
  clips badly (30 s mono WAVs came out as 132 BPM; 60 s stereo was exact).
* One host per computer; test a second instance on other ports
  (`server.Config{GRPCPort, HTTPPort, DiscoveryPort: -1}` with the client CLI:
  `go run ./cmd/eaas tracks -host grpc://127.0.0.1:PORT -http-port PORT2`).

## 7. Serving it

```go
srv, err := server.New(server.Config{
	Library: myBackend,
	ID:      announcedUUID,           // [16]byte; keep stable
	Name:    "My Library",
	Compat:  server.Compat{FixPlayerFilters: true, BlankUnknownKey: true},
})
srv.Serve(ctx) // discovery + gRPC + HTTP until ctx ends
```

`BlankUnknownKey` shows an empty key instead of Engine DJ's "8B" for tracks
the player hasn't analysed yet.

## 8. Checking it

* `go run ./cmd/eaas discover | playlists | tracks | search | track | download | events`
  talks to your host the way a player does.
* `conformance.Record` / `cmd/eaas-conformance` record a host's answers to a
  case file and diff them (that is how this server is compared with Engine DJ).
* Then the player: browse, search (type slowly and fast), load, let it
  analyse, set cues, reload the track, push a change while a folder is open.
