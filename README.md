# enginedj-eaas

A Go implementation of **EAAS** — the protocol behind Engine DJ's *Engine
Remote Library*, through which Denon/Engine OS players (SC LIVE 4, Prime,
SC6000 …) browse, search and load music from a computer.

It was reverse-engineered from **Engine DJ 5.1.0** (Windows) and the
**Engine OS 5.0.4** firmware of a Denon SC LIVE 4, and validated against both
the real Engine DJ server and a real SC LIVE 4. Engine DJ 5.4.0 and Engine OS
5.4.0 use the same protocol unchanged
([report 26](re/findings/26-engine-5.4.0-delta.md)). With it you can:

- **serve a library to players without Engine DJ** — a music folder, a managed
  library that stores songs and everything players analyse, or an existing
  Engine DJ database;
- **force players to resync** (reload playlists/lists, refresh tracks) over the
  event stream, exactly as Engine DJ does;
- serve **artwork**, beat grids, waveforms, cues and loops, and accept what
  players write back;
- answer **search** and filter browsing with Engine DJ's own semantics;
- act as a **client**: discover hosts, browse, search, download, watch events.

## Status

| area | how it was verified |
|---|---|
| Protocol schema | `.proto` regenerated from the descriptors embedded in Engine DJ 5.1.0 **and** the SC LIVE 4 firmware 5.0.4; Engine DJ 5.4.0 and firmware 5.4.0 embed the same bytes. A test proves equivalence with all four. |
| Discovery | Byte-exact against Engine DJ's captured announcement; SC LIVE 4 lists and connects to our hosts. |
| Browse / search semantics | 15 recorded Engine DJ answers reproduced exactly (order, filters, search, filter lists). |
| Performance data | Blob codecs round-trip Engine DJ's database blobs and the blobs an SC LIVE 4 wrote back; GetTrack cue/loop rendering matches Engine DJ. |
| Events / force resync | SC LIVE 4 reloads on our hierarchy/content events; Engine DJ's stream framing and echo rules reproduced. |
| Server end-to-end | Real SC LIVE 4 browsed `eaasd`, kept its event stream open, obeyed resync. |

Protocol specification: [`docs/PROTOCOL.md`](docs/PROTOCOL.md).
Code architecture and extension guide: [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).
Writing your own storage/search backend: [`docs/BACKEND-GUIDE.md`](docs/BACKEND-GUIDE.md) (example: `cmd/eaas-example`).

## Quick start

```sh
go build ./cmd/...

# Serve a music folder (each sub-folder becomes a playlist).
eaasd -dir ~/Music -name "My Library" -id 6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5

# Or keep a persistent library (tags, artwork, playlists and what players
# analyse survive restarts) and manage it through the loopback admin API.
eaasd -store ~/EAAS -import ~/Music -folder-playlists -name "My Library"
curl -X POST "http://127.0.0.1:50099/playlists?title=Warm%20Up&query=house"

# Or serve an existing Engine DJ library exactly as Engine DJ 5.1.0 would
# (do not run Engine DJ on it at the same time).
eaasd -engine "D:/Engine Library"

# Force every connected player to reload its lists.
curl -X POST http://127.0.0.1:50099/resync

# Find hosts and browse one like a player would.
eaas discover
eaas playlists -host grpc://192.168.1.4:50010
eaas tracks    -host grpc://192.168.1.4:50010 -playlist 1
eaas download  -host grpc://192.168.1.4:50010 -id "1 <library uuid>" -o track.mp3
eaas events    -host grpc://192.168.1.4:50010
```

Players find the host on the local network by themselves (UDP 11224) and
connect to gRPC 50010 and HTTP 50020; keep the announced `-id` stable so they
recognise the library across restarts. Engine DJ uses the same ports, so do not
run both on one computer.

## Using the library

```go
lib := memory.New("My Library", "")
id, _ := lib.AddTrack(library.Track{Title: "Song", Artist: "Me", Key: 1, BPM: ptr(124.0)},
	memory.Media{File: "/music/song.mp3"}, artworkPNG, nil)
lib.AddPlaylist("", "Favourites", id)

srv, _ := server.New(server.Config{Library: lib, Name: "My Library"})
go srv.Serve(ctx)       // discovery + gRPC + HTTP
srv.Resync()            // make connected players reload
```

Any storage can be published by implementing `library.Library` (plus
`library.Writer` to keep what players write back and `library.Watcher` to push
changes) — see [ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Layout

`proto/` `gen/` schema · `discovery/` · `server/` · `client/` · `library/`
(contract, query semantics, `memory/`) · `store/` · `enginedb/` · `perfdata/` ·
`conformance/` · `cmd/` (`eaasd`, `eaas`, `eaas-conformance`, `eaas-probe`).

The reverse-engineering workspace (`re/`: tools, findings, evidence) that the
docs and test comments cite is not published here; the tests that replay its
recordings skip when it is absent.

## Legal

Interoperability research on software and hardware the author owns. Engine DJ,
Engine OS and Denon DJ are trademarks of inMusic Brands; this project is not
affiliated with them.
