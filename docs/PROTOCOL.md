# EAAS protocol specification

EAAS (the name used throughout Engine's code; users see *Engine Remote Library*) is
the protocol through which **Engine DJ** on a computer shares its music library with **Engine OS**
players on the same network: the player finds the computer, browses and searches the
library, loads tracks onto its decks, and writes its own analysis back.

This document specifies the protocol as implemented by **Engine DJ 5.1.0** (build
`5.1.0.2acfe893c4`, Windows) and consumed by **Engine OS 5.0.4** (validated against a
real Denon **SC LIVE 4**). **Engine DJ 5.4.0** and **Engine OS 5.4.0** speak the same
protocol: the same schema, the same server and client code, the same constants
([report 26](../re/findings/26-engine-5.4.0-delta.md)). Their only EAAS-related
change is that the player rebinds discovery when an interface's addresses change. It is written for engineers who implement their own EAAS
host (for example a custom storage or search layer behind this repository's `server`
package) or their own client, without reading the reverse-engineering notes.

The code in this repository implements this specification; its architecture is
described in [ARCHITECTURE.md](ARCHITECTURE.md).

---

## Contents

1. [Conventions and sources](#1-conventions-and-sources)
2. [Overview](#2-overview)
3. [Discovery (UDP 11224)](#3-discovery-udp-11224)
4. [gRPC transport (TCP 50010)](#4-grpc-transport-tcp-50010)
5. [Trust: `networktrust.v1`](#5-trust-networktrustv1)
6. [Identifiers](#6-identifiers)
7. [Common message rendering](#7-common-message-rendering)
8. [`EngineLibraryService` reference](#8-enginelibraryservice-reference)
9. [Query semantics: sort, filter, search](#9-query-semantics-sort-filter-search)
10. [Track download and the HTTP server (TCP 50020)](#10-track-download-and-the-http-server-tcp-50020)
11. [Performance data](#11-performance-data)
12. [Artwork](#12-artwork)
13. [Smartlists](#13-smartlists)
14. [Events: `EventStream`](#14-events-eventstream)
15. [Write-back: `PutEvents`](#15-write-back-putevents)
16. [Player behaviour (Engine OS 5.0.4, SC LIVE 4)](#16-player-behaviour-engine-os-504-sc-live-4)
17. [Engine DJ 5.1.0 quirks and crashes](#17-engine-dj-510-quirks-and-crashes)
18. [Deliberate deviations: `server.Compat`](#18-deliberate-deviations-servercompat)
19. [Known deviations of this implementation](#19-known-deviations-of-this-implementation)
20. [Open questions](#20-open-questions)
21. [Source index](#21-source-index)

---

## 1. Conventions and sources

### 1.1 Confidence labels

Every non-obvious statement is backed by one of these, either inline or for a whole
section:

| label | meaning |
|---|---|
| **OBSERVED** | Seen on the wire against the real Engine DJ 5.1.0 or the real SC LIVE 4, or read in their code. |
| **INFERRED** | Reasoned from observed facts; the basis is given or referenced. |
| **UNKNOWN** | Not determined. Implementations should be tolerant here. |

Unlabelled statements in a section inherit the section's label. Statements about the
behaviour of *this repository's* code are marked as such ("this implementation").

### 1.2 Sources, and which wins

Sources are listed from most to least authoritative. When they disagree, the
higher one wins and the conflict is noted.

The `re/` workspace cited here and throughout this document (findings and
evidence) is not published in this repository, so those links and paths do not
resolve here.

1. **Live recordings.**
   - Engine DJ 5.1.0 as a server, *run 2* (a synthetic library built to hit edge
     cases): `re/evidence/live/enginedj-5.1.0-run2/` — `phase-a/` (432 read-only
     cases), `writes/` (PutEvents and the event streams they caused), `risky/`
     (corrupt data and id overflow, recorded last). The synthetic library is defined
     in `internal/synth/spec.go`.
   - Engine DJ 5.1.0, *run 1* (a copy of a real library):
     [re/findings/11-live-enginedj.md](../re/findings/11-live-enginedj.md),
     `re/evidence/live/enginedj-5.1.0-run1/`.
   - The SC LIVE 4 against our probe and server:
     [re/findings/10-hardware-sclive4.md](../re/findings/10-hardware-sclive4.md),
     `re/evidence/captures/` (in particular `playground-01.log` and
     `eaasd-live-02.log`, and the pcaps).
2. **This repository's code and tests** (`proto/`, `discovery/`, `server/`,
   `client/`, `library/query.go`, `perfdata/`). They encode verified behaviour; the
   tests replay recorded answers.
3. **Static reverse engineering** of Engine DJ 5.1.0 and the Engine OS 5.0.4 firmware:
   `re/findings/01`–`09` and `12`–`19`.

Run 2 was recorded after most of the static reports were written; where it
contradicts them it wins, and so it does over this repository's code, whose
remaining mismatches are listed in [section 19](#19-known-deviations-of-this-implementation).

### 1.3 Terms

| term | meaning |
|---|---|
| **host** | The machine sharing a library (Engine DJ, or an implementation of this spec). |
| **client**, **player** | The machine browsing it (an Engine OS player; Engine DJ also contains a client). |
| **library** | One Engine library database (`Engine Library/Database2/m.db`) identified by a UUID. |
| **collection** | All tracks of the library ("All tracks" / "Collection" on a player). |
| **list** | A playlist (plain list, may have children, i.e. be a folder) or a smartlist (rule-based). |
| **origin pair** | `(originTrackId, originDatabaseUuid)`: the track's identity, see [6.2](#62-track-ids). |
| **qCompress** | Qt's compression framing: big-endian `u32` uncompressed length + zlib stream. |

Protobuf field names are those of the `.proto` files in `proto/`. JSON examples use
protojson field names as they appear in the recordings.

---

## 2. Overview

### 2.1 Components and ports

| port | transport | purpose | who listens |
|---|---|---|---|
| **UDP 11224** | broadcast request, unicast reply | discovery | host (beacon) |
| **TCP 50010** | gRPC over plaintext HTTP/2 (h2c, prior knowledge) | `enginelibrary.v1.EngineLibraryService`, `networktrust.v1.NetworkTrustService` | host |
| **TCP 50020** | HTTP/1.1 | `/ping`, `/download/<…>` (audio files) | host |

OBSERVED: the ports are hard-coded in Engine DJ (`0xc35a`, `0xc364`). The gRPC
port reaches the client inside the discovery URL; the HTTP port is **not**
announced — clients always use 50020 on the gRPC host's address (OBSERVED in the
client code and on the SC LIVE 4). A host therefore has no choice but to serve
HTTP on 50020.

There is no TLS, no authentication and no per-call credentials anywhere
(OBSERVED). Only IPv4 is used.

### 2.2 A session

OBSERVED on the SC LIVE 4 (report 10, `probe-session-*.jsonl`, live pcaps):

```
player                                                     host
  │ UDP "EAAS" 01 00  → 255.255.255.255:11224 (every 2 s)     │
  │ ← unicast announcement {uuid, name, grpc://ip:50010, …}   │
  │      … the DJ selects the library on the player …         │
  │ HTTP GET /ping (50020)                                    │
  │ gRPC CreateTrust {ed25519_pk: <device uuid>, device_name} │  (first time only)
  │ gRPC GetLibrary {}                       → playlist tree  │
  │ gRPC EventStream {device_id}             → kept open      │
  │      ← [hierarchy_changed, content_changed] immediately   │
  │ gRPC GetTracks {page_size 25, sort DATE_ADDED, PLAY} …    │
  │      … browsing, searching …                              │
  │ gRPC GetTrack {track_id}   (load onto a deck)             │
  │ HTTP GET /download/%3C…%3E (whole file, no Range)         │
  │ gRPC PutEvents (analysis, cues, loops written back)       │
```

Everything the player displays is re-queried on demand; the host keeps no session
state other than the open event streams. Players do not cache list contents across
reloads, so a host's answers must always reflect current data.

### 2.3 Schema

The protobuf schema is in `proto/` (`service.proto`, `library.proto`,
`events.proto`, `network_trust_service.proto`). These files were regenerated from the
`FileDescriptorProto`s embedded in Engine DJ 5.1.0 **and** in the Engine OS 5.0.4
firmware, which are byte-identical. The sets in Engine DJ 5.4.0 and Engine OS 5.4.0
are byte-identical to them too (OBSERVED; `proto/descriptor_test.go` proves the
equivalence for all four). Field numbers matter and contain gaps that must be preserved, for
example `EventStreamRequest` has fields 2 and 3 only, `TrackMetadata` has no field
2 and `ListTrack` has fields 1 and 4.

---

## 3. Discovery (UDP 11224)

All of section 3 is OBSERVED (live captures of the SC LIVE 4 and Engine DJ; Engine
DJ's encoder and decoder) unless marked. Tests: `discovery/discovery_test.go`.
Details: [re/findings/01-discovery.md](../re/findings/01-discovery.md).

### 3.1 Request (client → broadcast)

Exactly six bytes, sent to `255.255.255.255:11224`:

| offset | size | value | meaning |
|---|---|---|---|
| 0 | 4 | `45 41 41 53` | `"EAAS"` |
| 4 | 1 | `01` | protocol version |
| 5 | 1 | `00` | message type: request |

- The SC LIVE 4 sends it every **2.0 s** from one fixed ephemeral source port,
  whether or not anybody answers.
- Engine DJ (as a client) sends from a socket bound to each up, running,
  broadcast-capable, non-loopback interface's IPv4 address, every 2000 ms, and
  re-reads interfaces every 5 s.
- A host must ignore any datagram that is not exactly these six bytes (one byte
  more or less, another version or another type).

### 3.2 Announcement (host → requester)

The reply is sent **unicast to the request's source address and port**, from
port 11224, immediately, every time (no rate limit). One datagram is sent per
announced source; Engine DJ sends exactly one.

Layout: the 6-byte header followed by a Qt `QDataStream` (version 18, big-endian,
32-bit sizes):

| field | encoding | Engine DJ value |
|---|---|---|
| magic | `45 41 41 53` | `"EAAS"` |
| version | `u8` `01` | |
| type | `u8` `01` | announcement |
| id | 16 bytes, RFC 4122 byte order (the canonical text order) | Engine DJ's `Analytics/Uuid`, stable per installation; **not** the database UUID |
| name | `QString`: `u32be` byte length, then UTF-16BE | the computer's host name |
| url | `QByteArray`: `u32be` length, then the bytes of `QUrl::toEncoded()` (ASCII) | `grpc://<ipv4>:50010` |
| version | `QString` | `5.1.0.2acfe893c4` |
| source type | `u8` | `1` = the host's own library; `2` = an additional shared source |
| key | `QString` | `"_"` for type 1 |

`QString`/`QByteArray` length `0xFFFFFFFF` means null. The stream must end exactly
after the key.

Example, Engine DJ 5.1.0 on host `HexaGG` (109 bytes, OBSERVED):

```
45414153 01 01                                       "EAAS" v1 announcement
ad74d14c 84ac 4896 bb4e f2fa00a97c2a                 id
0000000c 0048 0065 0078 0061 0047 0047               name "HexaGG"
00000018 677270633a2f2f3139322e3136382e312e343a3530303130    "grpc://192.168.1.4:50010"
00000020 0035 002e 0031 002e 0030 002e 0032 0061 0063 0066 0065 0038 0039 0033 0063 0034
                                                     version "5.1.0.2acfe893c4"
01                                                   type 1 (library)
00000002 005f                                        key "_"
```

The 95-byte announcement our probe sent (name `EAAS Probe`, version `5.1.0`) was
accepted and listed by the SC LIVE 4 (golden test `TestAnnouncementGolden`), so any
non-empty version string works.

**Client validation** (OBSERVED in Engine DJ's decoder, shared with Engine OS; the
SC LIVE 4 is INFERRED to apply the same code): a response is ignored when it is
truncated or has trailing bytes, when the id is the nil UUID, when name, version or
key are empty or null, when the URL does not parse, or when the type is not 1 or 2.
Implementations that send announcements should never produce such datagrams; the
encoder in `discovery/message.go` refuses them.

**Type 2** sources (one per shared drive or device, `key` = a unique device key) are
accepted by the client but never emitted by Engine DJ desktop. Do not rely on them.

### 3.3 Which requests a host answers

Engine DJ's beacon (OBSERVED in code and live):

1. It binds `0.0.0.0:11224` (IPv4, shared-address bind) once its gRPC and HTTP
   listeners are up.
2. It serves the first IPv4 address (with its prefix) of every interface that is up,
   running, broadcast-capable and not loopback, including link-local
   `169.254.0.0/16` (direct cable to a player). Interfaces are re-read every 5 s.
3. A request from outside every served subnet is dropped.
4. A request whose source address is one of the host's own addresses is dropped
   (so Engine DJ cannot be discovered from the same machine; this
   implementation's `AnswerOwnAddresses` option lifts that for tests).
5. Otherwise it answers with the announcement whose URL carries the address of the
   **interface whose subnet contains the requester**.

It never sends unsolicited announcements. To disappear, a host stops answering.

### 3.4 Client side: liveness

- A source is keyed by `{uuid}` + key (and its URL). Name and version changes of a
  known source are ignored until the client restarts — keep them stable.
- A source is marked unavailable after **12 s** without an answer (checked every
  3 s), i.e. 12–15 s after the host goes silent, and re-enabled on the next answer.
- Nothing is opened over TCP until the DJ selects the source on the player
  (OBSERVED on the SC LIVE 4).

Implementation: `discovery.ListenBeacon` (host side, Engine DJ's rules) and
`discovery.Discover` (client side, 2 s interval, 12 s expiry).

---

## 4. gRPC transport (TCP 50010)

OBSERVED (live pcaps and Engine DJ's server code) unless marked. Details:
[re/findings/03-grpc-server.md](../re/findings/03-grpc-server.md).

### 4.1 Connection

- Plaintext HTTP/2 with prior knowledge (h2c). No TLS, no ALPN.
- Engine DJ binds each LAN IPv4 address separately (the address it announces), never
  `0.0.0.0`; binding `0.0.0.0` is functionally equivalent for clients.
- Engine DJ's server settings (gRPC C++ 1.60.1 defaults except one option):

  ```
  SETTINGS  MAX_CONCURRENT_STREAMS = 2147483647
            INITIAL_WINDOW_SIZE    = 4194304
            MAX_FRAME_SIZE         = 4194304
            MAX_HEADER_LIST_SIZE   = 16384
            0xFE03 (grpc allow true binary metadata) = 1
  WINDOW_UPDATE stream 0, increment 4128769
  ```

- The one non-default option is `grpc.http2.max_ping_strikes = 0`: **the host must
  tolerate client PINGs every 2 s, also when no call is active**. The SC LIVE 4
  pings about every 2 s; a server with grpc-go's default enforcement policy answers
  `GOAWAY ENHANCE_YOUR_CALM "too_many_pings"` after a few pings, and the player then
  doubles its ping interval and loses its event stream (OBSERVED with an early
  probe). In grpc-go use
  `keepalive.EnforcementPolicy{MinTime: <tiny positive value>, PermitWithoutStream: true}`
  (a zero `MinTime` means the 5-minute default). The host itself sends no keepalive
  pings.
- Message sizes: the host accepts requests up to 4 MiB and sends responses of any
  size. Clients use the gRPC default **4 MiB receive limit** (INFERRED for the
  SC LIVE 4 from the shared client code). A `GetTracks` page of 100 tracks with
  artwork was 6.07 MB in run 1, so a host must keep each streamed message under
  4 MiB — in practice: small artwork and the page sizes clients ask for.
- No compression is used. Responses carry `content-type: application/grpc` and
  `grpc-accept-encoding: identity, deflate, gzip`.

### 4.2 What clients send

SC LIVE 4 (OBSERVED): `user-agent: grpc-c++/1.60.1 grpc-c/37.0.0 (linux; chttp2)`,
`grpc-accept-encoding: identity, deflate, gzip`, `:authority` = the announced
`host:port`. Unary calls carry a **5 s deadline** (`grpc-timeout` ≈ 5010 ms);
streaming calls carry none. No metadata the host has to read.

### 4.3 Status conventions

| situation | status | message |
|---|---|---|
| success (unary or end of stream) | `OK` | — (no `grpc-message`) |
| data or validation error | **`ABORTED` (10)** | a fixed human-readable text, listed per RPC |
| method Engine DJ does not implement, unknown service or method, health, reflection | `UNIMPLEMENTED` (12) | **empty** |
| a C++ exception escaped a handler before the first write | `UNIMPLEMENTED` (12) | empty (see [17](#17-engine-dj-510-quirks-and-crashes)) |
| the client cancelled | `CANCELLED` (1) | empty |

Immediate errors are trailers-only responses (one HEADERS frame with
`:status: 200`, `content-type: application/grpc`, `grpc-status`, and
`grpc-message` only if non-empty). Engine DJ never sends GOAWAY in normal operation.

Note that grpc-go's generated `Unimplemented…Server` answers
`"method X not implemented"`; an exact host must answer an empty message.

---

## 5. Trust: `networktrust.v1`

OBSERVED (Engine DJ's code; live run 1; SC LIVE 4) unless marked. Details:
[re/findings/02-trust.md](../re/findings/02-trust.md). Tests: `TestCreateTrust`.

```proto
service NetworkTrustService { rpc CreateTrust(CreateTrustRequest) returns (CreateTrustResponse); }
message CreateTrustRequest  { string ed25519_pk = 1; uint32 wireguard_port = 2; string device_name = 3; }
message CreateTrustResponse { oneof response { CreateTrustGranted granted = 1;
                                               CreateTrustDenied denied = 2;
                                               CreateTrustBusy busy = 3; } }
```

**Request.** Despite its name, `ed25519_pk` carries the player's **device UUID as a
brace-less string** (SC LIVE 4: `"557a0d7b-98b3-467c-81b3-51d50587c196"`), the same
string it later sends as `EventStreamRequest.device_id`. `device_name` is the model
name (`"SC LIVE 4"`). `wireguard_port` is never sent. Engine DJ never decodes the key.

**Answer.**

| outcome | body bytes | status |
|---|---|---|
| user accepted | `granted {}` = `0a 00` | OK |
| user denied | `denied {}` = `12 00` | OK |
| a newer `CreateTrust` with the same `ed25519_pk` arrived while this one was pending | — | `CANCELLED`, empty |
| the client gave up (deadline, RST_STREAM) | — | `CANCELLED` |

- Engine DJ shows a dialog and waits **indefinitely**: no server-side timeout (a
  call stayed open 240 s in run 1). Requests are queued and decided one at a time.
- Engine DJ never answers `busy`; the client treats `busy`, `denied` and an
  unset oneof as failure. Only `granted` is success.
- **Trust is not enforced.** Every library RPC and every download works without
  any `CreateTrust` (OBSERVED live and in code). Nothing is persisted in a way the
  protocol can observe; the SC LIVE 4 did not repeat `CreateTrust` when it
  reconnected after our host restarted (OBSERVED), so the player remembers it
  (INFERRED).

Implementation: `server.TrustPolicy` (default `AcceptAll`), queueing and same-device
cancellation as above.

---

## 6. Identifiers

### 6.1 `library_id`

Every `EngineLibraryService` request carries a `library_id`. **Clients always send
the empty string** (OBSERVED: SC LIVE 4 and Engine DJ's own client); it means "the
library" (in Engine DJ: the union of every attached, writable library database,
see [6.5](#65-several-databases-behind-one-host)).

Engine DJ also accepts its database UUID (`Information.uuid`, lowercase, 36
characters). Anything else fails (OBSERVED run 2):

| `library_id` | GetLibrary, GetSearchFilters, GetTrack, PutEvents | GetTracks, SearchTracks | EventStream |
|---|---|---|---|
| `""` | OK | OK | OK |
| the database UUID, exact case | OK | OK | OK |
| the UUID in upper case, the nil UUID, 36 other characters, `"garbage"` | `ABORTED "Database connection error"` | `ABORTED "Unable to read tracks"` | ignored (INFERRED from code; only the valid UUID was tried live) |

The comparison is exact and case-sensitive; Engine DJ logs `Malformed Uuid` for
lengths other than 0 and 36. A rejected `PutEvents` writes nothing (OBSERVED). A
host may simply accept `""` and its own UUID; no client depends on the error cases.

The announced discovery id ([section 3](#3-discovery-udp-11224)) is *not* the
database UUID in Engine DJ, and clients never compare the two.

### 6.2 Track ids

A track id is the string

```
<originTrackId> " " <originDatabaseUuid>          e.g. "1 5fe8f859-5b7b-4884-a459-ee28e0a8afef"
```

- `originTrackId` is decimal; `originDatabaseUuid` is the UUID of the database
  where the track was first created, copied **verbatim**, case included (run 2
  served `"28 AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"`). For a track created in the
  library itself the pair is `(Track.id, Information.uuid)`. Tracks imported from
  other libraries or drives keep their origin pair (`"900 11111111-…"`), and a row
  whose origin number differs from its row id is addressed by the origin number only
  (`"3300 <own uuid>"` worked, `"29 <own uuid>"` for the same row did not).
  OBSERVED run 2.
- The same id appears in `TrackMetadata.id`, `GetTrackRequest.track_id`,
  `TrackPerformanceData.id` (events and `PutEvents`) and in every track event. A
  player sends it back **verbatim** and matches events by it (OBSERVED), so ids must
  be **stable** across restarts and never reused for another track.
- Ids from several origin databases may be mixed freely in one library; nothing in
  the client or in Engine DJ compares the UUID with the library's (OBSERVED in code;
  Engine DJ itself does this when drives are attached). A host composed of several
  sources should give each source its own stable UUID.

**How Engine DJ parses a track id** (`GetTrack`, `PutEvents`; OBSERVED run 2 and
code): it *searches* the string for the first match of

```
([0-9]+) ([a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12})
```

without anchors. Consequences:

| request id | result |
|---|---|
| `"1 <uuid>"`, `"01 <uuid>"` | track 1 |
| `" 1 <uuid>"`, `"1 <uuid> "`, `"x1 <uuid>"`, `"-1 <uuid>"`, `"1 <uuid>x"` | **track 1** (whatever surrounds the match is ignored) |
| `""`, `"abc"`, `"1"`, `"1  <uuid>"` (two spaces), `"1 {<uuid>}"` | `ABORTED "Track id error"` (GetTrack) / `ABORTED "Data error"` (PutEvents) |
| `"1 <the UUID in another case>"` | parses, then `ABORTED "Could not locate track"`: the UUID is compared case-sensitively with the stored one |
| a number ≥ 2³², e.g. `"9223372036854775807 <uuid>"`, `"18446744073709551616 <uuid>"` | **Engine DJ 5.1.0 crashes** (the process dies; OBSERVED for both values, see [17](#17-engine-dj-510-quirks-and-crashes)) |

The number is converted with `std::stoul`, which is 32-bit on Windows. Keep numbers
in `[0, 2³¹−1]`. The SC LIVE 4 handled `"1402597260 <uuid>"` without trouble
(OBSERVED, `playground-01.log`).

A conforming host should accept exactly `"<decimal> <uuid>"`; tolerating the looser
forms above is optional, since no client sends them.

### 6.3 Playlist and smartlist ids

| list | `PlaylistMetadata.id` | `list_type` |
|---|---|---|
| plain playlist (and folder) | decimal `Playlist.id`, e.g. `"12"` | `LIST_TYPE_PLAY` (1) |
| smartlist | its `listUuid`, e.g. `"5a5a5a5a-0000-4000-8000-000000000001"` | `LIST_TYPE_SMART` (2) |
| the collection (requests only) | `""` or `"0"` | `PLAY` or `UNSPECIFIED` |

Players echo both the id and the `list_type` of the node they open (OBSERVED). How
`GetTracks` interprets unusual ids is specified in [8.3](#83-gettracks).

### 6.4 Device ids

`EventStreamRequest.device_id`, `Event.device_id` (in `PutEvents`) and
`CreateTrustRequest.ed25519_pk` all carry the player's device UUID string (OBSERVED:
SC LIVE 4 `557a0d7b-98b3-467c-81b3-51d50587c196`). Engine DJ uses it only to key
event streams and to avoid echoing a device's own writes back to it
([14.5](#145-echo-and-fan-out)).

### 6.5 Several databases behind one host

INFERRED from Engine DJ's code and an SQL replay
([re/findings/18-multi-database-semantics.md](../re/findings/18-multi-database-semantics.md));
not observed live with drives attached.

- `library_id ""` spans every attached, writable `m.db` (the collection plus Engine
  drives), in registration order. Read-only databases are left out.
- Tracks are de-duplicated by origin pair; the copy from the database whose UUID is
  the id's UUID wins, otherwise the first database. Sorting and paging happen after
  de-duplication.
- Playlists are merged by playlist id; a list is shown if it is persisted in any
  database. Smartlists come only from the primary database.
- `SEARCH_QUERY_FIELD_BPM` works only in this multi-database mode
  ([17](#17-engine-dj-510-quirks-and-crashes)).
- A host that composes several sources should behave the same way: one id space,
  unique `(number, uuid)` identities, one merged tree.

---

## 7. Common message rendering

### 7.1 `TrackMetadata`

How Engine DJ fills `TrackMetadata` in `GetTracks`, `SearchTracks`, `GetTrack` and
track events. OBSERVED in runs 1 and 2 unless marked.

| field | value | absent / edge cases |
|---|---|---|
| `id` (1) | track id, [6.2](#62-track-ids) | always present |
| `title` (3), `artist` (4), `album` (5), `genre` (10), `comment` (11), `label` (12) | raw UTF-8 | NULL and `""` are both omitted (proto3) |
| `bpm` (6, optional double) | `CAST(COALESCE(bpmAnalyzed, bpm) + 0.5 AS int)` as a double: the analysed tempo (tag tempo as fallback), rounded half up, **integer-valued** (`127.49999` → 127, `127.5` → 128, `125.00000000000001` → 125) | omitted when NULL **or when the rounded value is negative** (`-5` → omitted); `0` is sent as `0` |
| `key` (7) | Camelot name of the key index, [7.3](#73-musical-keys) | index NULL → `"8B"` (INFERRED from code, not seen live); any value outside 0–23 (`-1`, `24`, `99`) → `""`, i.e. omitted |
| `rating` (8) | raw, 0–100 (20 per star; values above 100 are sent as stored, e.g. 255) | 0 / NULL omitted |
| `year` (9) | raw | 0 / NULL omitted |
| `length_seconds` (13) | raw integer seconds | 0 / NULL omitted |
| `composer` (14), `remixer` (15) | **never set**, even when the database has them | |
| `date_added` (16, optional Timestamp) | `{seconds: dateAdded, nanos: 0}` (unix seconds, no time-zone conversion) | **always present**; NULL → `seconds: -1`; 0 and negative values are sent as stored |

Field 2 does not exist. The same rendering is used wherever a `TrackMetadata`
appears, including events (OBSERVED: run 2's event payloads equal the GetTrack
metadata of the same track).

Players show rating as stars (80 → four stars; a rating of 4 shows none) (OBSERVED,
report 10).

### 7.2 `ListTrack`

`ListTrack { metadata = 1; preview_artwork = 4; }`: `metadata` always, the artwork
bytes when the track has artwork ([section 12](#12-artwork)).

### 7.3 Musical keys

Engine stores a key as an integer index along the Camelot wheel. The wire uses two
representations:

- **Camelot names** in `TrackMetadata.key`, in `GetSearchFilters` key lists, for
  `SEARCH_QUERY_FIELD_KEY` matching, and in the KEY filter values that players send
  after the DJ picks a key category ([16.4](#164-search-and-categories)).
- **Decimal index strings** in `PutEvents` metadata (`key: "1"`), in the players'
  "Match" filters, and as the only KEY filter values Engine DJ actually matches
  ([9.2](#92-filters)).

| index | Camelot | key | index | Camelot | key |
|---|---|---|---|---|---|
| 0 | 8B | C major | 12 | 2B | F♯ major |
| 1 | 8A | A minor | 13 | 2A | D♯ minor |
| 2 | 9B | G major | 14 | 3B | D♭ major |
| 3 | 9A | E minor | 15 | 3A | B♭ minor |
| 4 | 10B | D major | 16 | 4B | A♭ major |
| 5 | 10A | B minor | 17 | 4A | F minor |
| 6 | 11B | A major | 18 | 5B | E♭ major |
| 7 | 11A | F♯ minor | 19 | 5A | C minor |
| 8 | 12B | E major | 20 | 6B | B♭ major |
| 9 | 12A | C♯ minor | 21 | 6A | G minor |
| 10 | 1B | B major | 22 | 7B | F major |
| 11 | 1A | G♯ minor | 23 | 7A | D minor |

OBSERVED: the Camelot table is read from Engine DJ (key notation table 4) and agrees
with every live rendering; index 1 = 8A was confirmed by the SC LIVE 4 writing
`key: "1"` for A-minor click tracks.

Sort rank ("Camelot order" 1A, 1B, 2A, …, 12B): Engine DJ sorts by the SQL
expression `CASE key WHEN -1 THEN NULL ELSE (key + 15 - 2*(key % 2)) % 24 END`, so
index −1 and NULL sort first and out-of-range values sort by the same formula
(OBSERVED run 2: key 24 sorts next to 8B, key 99 next to 9A).

### 7.4 `PlaylistMetadata` and the tree

```proto
message PlaylistMetadata { string id = 1; string title = 2; uint32 track_count = 3;
                           repeated PlaylistMetadata playlists = 4; ListType list_type = 5; }
```

- `track_count` is **never set** (always 0) (OBSERVED runs 1 and 2).
- `playlists` holds the children; smartlists have none.
- Order at every level is the user's arrangement in Engine DJ (the `nextListId`
  chain), smartlists interleaved at their position (OBSERVED run 2: a smartlist
  placed before playlist 1 is listed before it).
- Playlists that are not persisted (`isPersisted = 0`) are **left out of the tree**
  together with their children, but `GetTracks` on their id still works (OBSERVED
  run 2: lists 8 and 9). In Engine DJ such lists mirror lists that live on attached
  drives (report 18).
- A smartlist whose position chain points at a list that does not exist was left
  out of the tree but is still fetchable by id (OBSERVED run 2, "Orphan Chain"; the
  cause is INFERRED).

---

## 8. `EngineLibraryService` reference

### 8.1 Summary

| RPC | kind | used by players | Engine DJ 5.1.0 |
|---|---|---|---|
| `GetLibrary` | unary | yes: playlist tree | implemented |
| `GetTracks` | server stream | yes: list contents | implemented |
| `SearchTracks` | server stream | yes: search box and categories | implemented |
| `GetSearchFilters` | unary | yes: category lists next to a search | implemented |
| `GetTrack` | unary | yes: loading a track | implemented |
| `EventStream` | server stream, never ends normally | yes: kept open | implemented |
| `PutEvents` | unary | yes: analysis, cues, loops | implemented |
| `GetLibraries`, `GetCredentials`, `GetHistorySessions`, `GetHistoryPlayedTracks` | unary | never called (OBSERVED) | **`UNIMPLEMENTED`, empty message** |

All requests carry `library_id` ([6.1](#61-library_id)); it is not repeated below.

The service is defined in `proto/service.proto`. Tests that pin these behaviours:
`server/server_test.go`, `server/putevents_test.go`, `server/extend_test.go`, and the
conformance tests in `library/conformance_test.go`.

### 8.2 `GetLibrary`

`GetLibraryRequest {library_id}` → `GetLibraryResponse { repeated PlaylistMetadata playlists = 1; }`

Returns the complete playlist tree (plain playlists, folders and smartlists) as
described in [7.4](#74-playlistmetadata-and-the-tree). There is no paging.
Error: `ABORTED "Database connection error"` (bad `library_id` or database failure).

Players call it when the library is opened and after every
`playlist_hierarchy_changed` event ([14.7](#147-what-players-do-with-events)).

### 8.3 `GetTracks`

```proto
message GetTracksRequest { string library_id = 1; string playlist_id = 2; uint32 page_size = 3;
                           repeated Sort sort = 4; ListType list_type = 5; repeated SearchFilter filters = 6; }
message GetTracksResponse { repeated ListTrack tracks = 1; }
```

Streams the tracks of the collection, a playlist or a smartlist, filtered and
sorted ([section 9](#9-query-semantics-sort-filter-search)).

**Selecting the list** (OBSERVED run 2 unless marked):

| `list_type` | `playlist_id` | list |
|---|---|---|
| `PLAY` or `UNSPECIFIED` | `""` or `"0"` | the collection |
| `PLAY` | decimal N > 0 | playlist N; an unknown N gives **OK with no messages** |
| `PLAY` | anything else | parsed like C++ `std::stoll` (leading white space, optional sign, digits, the rest ignored), then truncated to 32 bits: `" 1"`, `"01"`, `"+1"`, `"1abc"`, `"1.5"`, `"4294967297"` all select playlist 1, and a smartlist UUID such as `"5a5a5a5a-…"` selects playlist **5**. A value of 0 means the collection. |
| `PLAY` | negative | `ABORTED "Unable to read tracks"` |
| `PLAY` | no leading digits (`"abc"`), or beyond the int64 range (`"9223372036854775808"`) | `ABORTED "Unable to read tracks"` (the static analysis predicted `UNIMPLEMENTED`; run 2 shows `ABORTED`) |
| `SMART` | a smartlist `listUuid` (exact, case-sensitive) | the smartlist ([section 13](#13-smartlists)) |
| `SMART` | unknown id, a numeric id, or a smartlist whose rules fail | `ABORTED "Unable to read tracks"` |
| `UNSPECIFIED` | numeric | as `PLAY` |
| `UNSPECIFIED` | other non-empty | as `SMART` (a smartlist UUID works; `"abc"` → `ABORTED "Unable to read tracks"`) |
| any value other than 0, 1, 2 (e.g. 3) | | treated as `UNSPECIFIED` |

**Membership of a playlist.** The list is the playlist's entries
(`PlaylistEntity` rows) whose `(trackId, databaseUuid)` resolves to a track's origin
pair (exact, case-sensitive). Entries that do not resolve — a deleted track, a
database that is not attached, a UUID in the wrong case — are **skipped silently**,
and each track appears **once** (Engine DJ selects DISTINCT). OBSERVED run 2
(list 11: 7 entries, 3 tracks).

**Folders** (INFERRED, with one OBSERVED data point): Engine DJ returns *all*
entries of the requested list and applies no `membershipReference` filter.
Engine DJ's own editor stores the tracks of child playlists as additional entries
of their ancestors, so on a real Engine DJ database a folder lists its own tracks
and those of its descendants. Run 2's synthetic database had no such inherited
rows, and its folder 3 returned only its own four entries. A host that keeps no
inherited entries should list a folder's own tracks followed by its descendants'
(this implementation's `library.Library.PlaylistTracks` contract).

**Paging and streaming** (OBSERVED; code in report 04):

1. `page_size == 0` → `ABORTED "Invalid page size"`. There is no maximum
   (`4294967295` works) and no default.
2. The host sends one `GetTracksResponse` per batch of **exactly `page_size`**
   tracks, the last one shorter, then ends the stream with OK. 48 tracks at
   page size 25 → messages of 25 and 23; page size 1 → 48 messages.
3. **An empty result is OK with zero messages** (unknown playlist, empty
   playlist, no match).
4. Engine DJ produces each batch only after the previous write completed (a fresh
   `LIMIT page_size OFFSET sent` query each time), so a client that reads slowly
   holds the stream open. Players rely on this: they read the next page only when
   the DJ scrolls ([16.3](#163-browsing)).
5. A failed write ends the stream with `ABORTED "TrackWriterHandler write failed"`;
   a cancelled call ends `CANCELLED`; during shutdown Engine DJ ends batches with
   `ABORTED "Server is unavailable"`.

The message size limit ([4.1](#41-connection)) bounds `page_size × artwork size`.

**Errors:** `ABORTED "Invalid page size"`, `ABORTED "Unable to read tracks"`
(library id, list id, smartlist, SQL failure such as `ORDER_PLAYLIST` on the
collection), plus the stream errors above.

### 8.4 `SearchTracks`

```proto
message SearchTracksRequest { string library_id = 1; optional string query = 2;
                              repeated SearchQueryField query_fields = 3; repeated SearchFilter filters = 4;
                              uint32 page_size = 5; repeated Sort sort = 6; }
message SearchTracksResponse { repeated ListTrack tracks = 1; }
```

Searches the **whole collection** (there is no list scope) and streams the result
exactly like `GetTracks` (same batching, empty result = OK with no messages).
Matching rules: [9.3](#93-search). Errors (OBSERVED run 2):

| condition | status |
|---|---|
| `page_size == 0` | `ABORTED "Invalid page size"` |
| `query_fields` empty | `ABORTED "Query fields is empty"` (observed with a non-empty query; INFERRED to apply to an empty one too) |
| bad `library_id` | `ABORTED "Unable to read tracks"` |
| `SEARCH_QUERY_FIELD_BPM` among the fields | `ABORTED "Unable to read tracks"` (Engine DJ bug, [17](#17-engine-dj-510-quirks-and-crashes)) |
| sort by `ORDER_PLAYLIST` | `ABORTED "Unable to read tracks"` |
| only `SEARCH_QUERY_FIELD_UNSPECIFIED` | OK, no results |

An absent query, an empty query and a query of white space only all match every
track (OBSERVED). Filters and sort work as in `GetTracks`.

### 8.5 `GetSearchFilters`

```proto
message GetSearchFiltersRequest  { string library_id = 1; optional string query = 2; repeated SearchQueryField query_fields = 3; }
message GetSearchFiltersResponse { SearchFilterOptions search_filters = 1; }
message SearchFilterOptions { repeated SearchFilterValue genres = 1; repeated SearchFilterValue artists = 2;
                              repeated SearchFilterValue albums = 3; repeated SearchFilterValue bpms = 4;
                              repeated SearchFilterValue keys = 5; }
message SearchFilterValue { string value = 1; }
```

Returns the distinct genres, artists, albums, BPMs and keys of the tracks that the
same query would find with `SearchTracks` (no filters, no sort). Players use the
lists as browsable categories ([16.4](#164-search-and-categories)).

OBSERVED run 2 (and run 1 for the plain case):

| list | content and order |
|---|---|
| `genres`, `artists`, `albums` | DISTINCT raw values (case-sensitive: `"House"` and `"house"` are two entries), ordered by ASCII upper case. NULL and `""` **each** contribute an empty value, so a library that has both starts with two empty entries. |
| `bpms` | DISTINCT rounded BPMs ([7.1](#71-trackmetadata)) as decimal strings in numeric order; NULL contributes nothing; `0` and negative values (`"-4"`) are listed. |
| `keys` | DISTINCT **stored key values** in Camelot sort order ([7.3](#73-musical-keys)), each rendered as its Camelot name; values without a name (−1, out of range) render as `""`, so `""` can appear several times and in the middle of the list. |

Request handling:

- No query, an empty query, or `query_fields` without a query → lists over the
  whole collection.
- A non-empty query **without** `query_fields` → OK with all five lists empty.
- A query with `SEARCH_QUERY_FIELD_BPM` → `ABORTED "Database connection error"`.
- Bad `library_id` → `ABORTED "Database connection error"`.

An empty value in a list is what a player shows as "No Genre", "No Key", "No Bpm"
and so on.

### 8.6 `GetTrack`

```proto
message GetTrackRequest  { string library_id = 1; string track_id = 2; }
message GetTrackResponse { TrackBlob blob = 1; TrackPerformanceData performance_data = 2; TrackMetadata metadata = 3; }
message TrackBlob        { oneof type { TrackBlobUrl url = 1; } }
message TrackBlobUrl     { string url = 1; uint32 file_size = 2; }
```

Players call `GetTrack` when the DJ loads a track onto a deck, then download the
file from `blob.url` ([section 10](#10-track-download-and-the-http-server-tcp-50020)).
It is the only "this track is being loaded" signal a host gets.

- `blob.url.url` = `"<" + absolute path + ">"`; `file_size` = the file's current
  size in bytes (uint32; omitted when 0). Path rules: [10.1](#101-the-url-in-gettrack).
- `performance_data`: [section 11](#11-performance-data). `id` is left empty in
  GetTrack (OBSERVED).
- `metadata`: [7.1](#71-trackmetadata).

| condition | status |
|---|---|
| track id does not parse | `ABORTED "Track id error"` |
| bad `library_id` | `ABORTED "Database connection error"` |
| no track with that origin pair | `ABORTED "Could not locate track"` |
| the track's file does not exist | `ABORTED "Could not locate track"` |
| the file exists but is empty | **OK**, `file_size` omitted (the download then fails with 404) |
| the track is flagged unavailable (`isAvailable = 0`) but the file exists | OK (the flag is not checked) |
| corrupt performance data | see [17](#17-engine-dj-510-quirks-and-crashes) |

All OBSERVED in run 2. Players use a 5 s deadline.

### 8.7 `EventStream` and `PutEvents`

Specified in [section 14](#14-events-eventstream) and
[section 15](#15-write-back-putevents).

### 8.8 Unimplemented methods

`GetLibraries`, `GetCredentials`, `GetHistorySessions` and `GetHistoryPlayedTracks`
answer `UNIMPLEMENTED` with an **empty** message (OBSERVED). Their messages exist
in the schema (library list with logos, cloud blob-provider credentials, play
history), but no Engine DJ 5.1.0 server path fills them and players never call them.
A host should answer the same way.

---

## 9. Query semantics: sort, filter, search

Engine DJ evaluates every list request as SQL on its SQLite database; the rules below
are that SQL's observable behaviour. OBSERVED in runs 1 and 2 (15 recorded answers
in run 1 are replayed by `library/conformance_test.go`; run 2 probed the edge cases)
unless marked. Static detail:
[04-library-browse.md](../re/findings/04-library-browse.md),
[06-search.md](../re/findings/06-search.md).

### 9.1 Sort

`sort` is a list of `{field, direction}` applied in order (multi-key `ORDER BY`).
`direction` `DESC` (2) is descending; `ASC` and `UNSPECIFIED` are ascending.
Entries with `SORT_FIELD_UNSPECIFIED` or unknown values are dropped.

| `SortField` | expression |
|---|---|
| `TITLE`, `ARTIST`, `ALBUM`, `GENRE`, `COMMENT`, `LABEL` | `UPPER(column)`: ASCII-only upper-casing, then binary comparison, so non-ASCII initials sort after `Z` |
| `BPM` | rounded tempo `CAST(COALESCE(bpmAnalyzed, bpm) + 0.5 AS int)` |
| `KEY` | Camelot rank ([7.3](#73-musical-keys)) |
| `LENGTH`, `RATING`, `YEAR`, `DATE_ADDED` | the stored number |
| `ORDER_PLAYLIST` | playlists: position in the playlist (1 = first); **smartlists: the BPM expression**; collection and `SearchTracks`: **`ABORTED "Unable to read tracks"`** |

- NULL sorts **first** when ascending and last when descending, and NULL sorts
  before `""` and before 0 (OBSERVED: a NULL title precedes an empty title, a NULL
  rating precedes rating 0).
- **Ties have no defined order** in Engine DJ (no implicit tie-breaker in its SQL).
  Observed: without any sort, and among ties of text, BPM and key sorts, rows came
  in `(originDatabaseUuid, originTrackId)` byte order (upper-case UUIDs before
  lower-case ones); among ties of `RATING`, `YEAR`, `LENGTH` and `DATE_ADDED` in
  descending order they came in reverse row order. Clients do not depend on tie
  order. A host should use a deterministic tie-break, such as
  `(originDatabaseUuid, originTrackId)` ascending, so that paging is stable.

### 9.2 Filters

```proto
message SearchFilter { SearchFilterField field = 1; repeated string value = 2; }
enum SearchFilterField { UNSPECIFIED = 0; GENRE = 1; ARTIST = 2; ALBUM = 3; BPM = 4; KEY = 5; }
```

Used by `GetTracks` and `SearchTracks` (after smartlist rules and search matching).

- Different fields are combined with AND; the values of one field with OR; several
  filters on the same field are merged into one OR set.
- A filter with no values, or with field `UNSPECIFIED`, is ignored.
- `GENRE`, `ARTIST`, `ALBUM`: exact, case-sensitive comparison with the stored text.
- `BPM`: the rounded tempo compared **numerically** with the value (`"120"` and
  `"120.0"` both match 120; `"-4"` matches a stored −5).
- `KEY`: the **stored key index** compared numerically with the value. `"1"`
  matches 8A; Camelot names such as `"8A"` match **nothing**; `"-1"`, `"24"` match
  tracks storing those values.
- The empty value `""` matches **NULL only** — not an empty string, not 0.

Players send Camelot names as KEY values when the DJ opens a key category, which
Engine DJ never matches ([16.4](#164-search-and-categories)).

### 9.3 Search

`SearchTracks` and `GetSearchFilters` match `query` against the `query_fields`:

1. The query is split into words at white space. An absent, empty or all-white
   query matches every track.
2. **Every word** must match **at least one** of the fields (AND across words, OR
   across fields): `"wave house"` over title, artist, album and genre found exactly
   the two tracks titled "Alpha Wave" whose genre is House/house; in run 1,
   `"house work"` found the title "House Work".
3. A word matches a field when SQLite `field LIKE '%word%'` is true:
   case-insensitive for ASCII letters only (`"WEEKND"` finds "The Weeknd";
   `"ünïcode"` does **not** find "Ünïcode Artist"; no accent folding: `"cafe"` does
   not find "café"); `%` and `_` in the word are wildcards (`"%"` matches every
   non-NULL value, including `""`; `"_"` every non-empty one); `\`, `'` and `"`
   are literal.
4. NULL never matches.

Field renderings:

| `SearchQueryField` | matched text |
|---|---|
| `TITLE`, `ARTIST`, `ALBUM`, `GENRE`, `COMMENT`, `LABEL` | the stored text |
| `FILENAME` | `Track.filename`, the file name with extension |
| `LENGTH` | `mm:ss` of `max(length, 1) mod 3600` seconds (0 → `"00:01"`, 3600 → `"00:00"`, 3661 → `"01:01"`, 359999 → `"59:59"`) |
| `YEAR` | decimal (`0` → `"0"`) |
| `DATE_ADDED` | `dd/mm/yyyy` in the **host's local time zone** |
| `KEY` | the Camelot name (`"8a"` finds 8A, `"8"` finds 8A and 8B, `"12"` finds 12A and 12B); keys without a name never match |
| `BPM` | the rounded tempo as decimal — but Engine DJ fails the whole call, see [8.4](#84-searchtracks) |
| `UNSPECIFIED` | matches nothing |

Players only ever send `[TITLE, ARTIST]` (OBSERVED, [16.4](#164-search-and-categories)).

---

## 10. Track download and the HTTP server (TCP 50020)

Engine DJ's file server is cpp-httplib (about v0.10–0.12). OBSERVED in runs 1 and 2
and on the SC LIVE 4 unless marked. Static detail:
[05-track-and-http.md](../re/findings/05-track-and-http.md),
[17-track-path-url-and-validator.md](../re/findings/17-track-path-url-and-validator.md).

### 10.1 The URL in `GetTrack`

`TrackBlobUrl.url` is not a URL but a wrapped path:

```
"<" + absolute path + ">"        e.g. "<C:/Users/Lesle/Music/Engine Library/EAASTest/Probe Beat 120.wav>"
```

How Engine DJ builds it from `Track.path` (stored relative to the `Engine Library`
folder that contains `Database2/`):

- joined to the absolute `Engine Library` folder, then **lexically normalised**:
  `.` and `..` segments resolved, `\` treated as a separator, repeated separators
  collapsed, **forward slashes** throughout, drive letter in upper case; no
  file-system canonicalisation (the case of the stored path is kept). Run 2: stored
  `EAASSynth\backslash.wav`, `./EAASSynth/../EAASSynth/dot.wav` and
  `EAASSynth//double.wav` became `<…/Engine Library/EAASSynth/backslash.wav>`,
  `<…/EAASSynth/dot.wav>` and `<…/EAASSynth/double.wav>`.
- an absolute stored path is not joined: one that starts with a root name and a
  separator. A root name is a drive letter, but also any `[A-Za-z][A-Za-z0-9$]*:`
  or `\\server`. The root name's first character is upper-cased, the rest is
  normalised the same way (OBSERVED in code, report 17). Engine DJ 5.4.0 stores a
  saved streaming track's `streaming://` URI as its path (schema 3.0.4, report 26).
  `streaming://Beatport%20LINK/Track/12345` therefore becomes
  `Streaming:/Beatport%20LINK/Track/12345` (INFERRED). That file does not exist,
  so `GetTrack` answers `Could not locate track`.
- raw UTF-8, no escaping: `<…/EAASSynth/Ünïcødé 東京 🔥.wav>` and
  `<…/EAASSynth/100% a+b&c=d #1.wav>` are sent as such.
- only handed out when the file exists ([8.6](#86-gettrack)).

For a client the string is opaque: the SC LIVE 4 sends it back verbatim, and it
accepted a path with backslashes (`<C:\EAASProbe\Probe Beat 120.wav>`) from our
probe. Keep the real file extension directly before `>`: Engine DJ's own client
requires `(<)(.*)(\.)(.*)(>)` and picks the decoder from the extension (OBSERVED in
code; INFERRED to hold for Engine OS, whose client is the same code). A host may
use any path-like key that its download handler maps back to the file.

### 10.2 The download request

The client percent-encodes the **whole** wrapped string — every byte outside the
RFC 3986 unreserved set `A–Z a–z 0–9 - . _ ~`, including `<`, `>`, `:`, `/`, `\`
and space, UTF-8 bytes individually (`QUrl::toPercentEncoding`) — and requests it
under `/download/`:

```
GET /download/%3CC%3A%5CEAASProbe%5CProbe%20Beat%20120.wav%3E HTTP/1.1
Host: 192.168.1.4:50020
Accept: */*
User-Agent: EngineOS/1.0 DenonDJ
```

Those two headers are the only ones the SC LIVE 4 sends. It sends **no `Range`**:
it downloads the whole file in one request right after `GetTrack`, over a
keep-alive connection (the one opened for `/ping` when possible), shows a 0–100 %
progress, and decodes the file itself (a broken WAV header gave "failed to load
track, file may be corrupted or unsupported"). The host is on the same address as
the gRPC server, port 50020. Implementation: `client.DownloadPath`
(`client/client_test.go` pins the SC LIVE 4's encoding).

### 10.3 Server behaviour

Routes:

| request | answer |
|---|---|
| `GET /ping` (query string ignored) | `200`, empty body, `Content-Type: text/html`, `Content-Length: 0` |
| `HEAD /ping` | the same plus `Accept-Ranges: bytes` |
| `GET /download/<…>` | the file, see below |
| `HEAD /download/<…>` | `200`, `Content-Type: application/octet-stream`, `Content-Length: <size>`, `Accept-Ranges: bytes`, no body |
| `POST` (any path), `/PING`, `/ping/`, `/`, `/download/`, any other path | `404` |

Headers on every response: no `Date`; `Keep-Alive: timeout=5, max=5`, except that
the fifth response on a connection, and the response to a request carrying
`Connection: close`, carry `Connection: close` instead (and the connection is
closed); idle connections are closed after 5 s. Errors have a 17-byte
`text/html` body:

```
Error Status:<code>\0          e.g. "Error Status:403" followed by one NUL byte
```

A successful download is `200`, `Content-Type: application/octet-stream`, exact
`Content-Length`, the file's bytes.

**Which download paths are served.** The path is percent-decoded (no `+` → space)
and must match `^/download/<(.*)>$`; the query string is ignored. Engine DJ then
requires the inner path to name **a track of the library** — relative to the
`Engine Library` folder, it must equal some `Track.path` (INFERRED: compared with
SQL `UPPER()`, so case differences below that folder would pass; above it the
comparison is case-sensitive). Run 2 results:

| request (decoded) | status |
|---|---|
| the exact URL from `GetTrack` | 200 |
| the same with `\` separators (sent as `%5C`) | 200 |
| the same with unencoded `/` separators | 200 |
| the same with a query string | 200 |
| the path in lower case, or in upper case | 403 |
| a non-library file (`C:/Windows/win.ini`), the library's own `Database2/m.db` | 403 |
| `<…/EAASSynth/../EAASSynth/t1.wav>` (not normalised) | 403 |
| `<<…>>` (doubled brackets), `<>` | 403 |
| the path without `<` `>` | 404 |
| a library track whose file is missing | 404 |
| a library track whose file is **empty** | 404 |
| the URL that `GetTrack` returned for a track whose **stored** path is not in normal form (`\`, `./…/../`, `//`, or an absolute stored path) | **403** — Engine DJ cannot serve such tracks ([17](#17-engine-dj-510-quirks-and-crashes)) |

A host only needs: 403 for anything that is not the media of one of its tracks,
404 when it is but the file cannot be opened or is empty, and the file otherwise.
Accepting the `\`-separated variant of the paths it hands out is recommended.

**Range requests** (no player was ever seen using them). Run 2, file of 17684 bytes:

| `Range` | status | notable headers / body |
|---|---|---|
| `bytes=0-99` | 206 | `Content-Range: bytes 0-99/17684`, `Content-Length: 100` |
| `bytes=-100` | 206 | `Content-Range: bytes 17584-17683/17684` |
| `bytes=100-` | 206 | `Content-Range: bytes 100-17683/17684` |
| `bytes=0-0` | 206 | one byte |
| `bytes=0-999999999` | 206 | the whole file, but `Content-Range: bytes 0-999999999/17684` (the end is **not** clamped) |
| `bytes=999999-` | 416 | empty body, `Content-Type: application/octet-stream`, `Content-Range: bytes 999999-17683/17684`, `Connection: close` |
| `bytes=5-2`, `bytes=abc`, `items=0-1` | 416 | `Error Status:416\0` (`text/html`) |
| `bytes=0-9,20-29` | 206 | `multipart/byteranges; boundary=--cpp-httplib-multipart-data-<16 characters>` |
| `HEAD` with `bytes=0-99` | 206 | `Content-Range: bytes 0-99/17684`, `Content-Length: 100`, `Accept-Ranges: bytes`, no body |
| `HEAD` without `Range` | 200 | `Accept-Ranges: bytes` (a `GET` response carries no `Accept-Ranges`) |

There is no authentication on HTTP (OBSERVED). An uncaught exception in a handler
would give `500` with an `EXCEPTION_WHAT` header (INFERRED from code).

---

## 11. Performance data

`TrackPerformanceData` carries a track's analysis and DJ annotations. Engine stores
them as binary blobs in its database; EAAS sends the beat grid and overview
waveforms as those blobs **verbatim** and converts cues and loops to protobuf maps.
Codecs: `perfdata/` (golden tests `perfdata/perfdata_test.go`, `perfdata/cues_test.go`
on blobs from an Engine database, from Engine DJ's `GetTrack` answers and from an
SC LIVE 4's `PutEvents`). Static detail:
[05-track-and-http.md](../re/findings/05-track-and-http.md),
[13-putevents-perfdata-roundtrip.md](../re/findings/13-putevents-perfdata-roundtrip.md),
[14-external-blob-stores.md](../re/findings/14-external-blob-stores.md).

### 11.1 Fields

```proto
message TrackPerformanceData {
  string id = 1;                                  // empty in GetTrack; the track id in events and PutEvents
  bytes beat_grid = 3;                            // qCompress blob, 11.3
  map<uint32, QuickCue> quick_cues = 4;           // slot 0..7 -> cue
  map<uint32, Loop> loops = 5;                    // slot 0..7 -> loop
  MainCue main_cue = 6;
  bytes overview_waveform = 7;                    // qCompress blob, 11.4
  optional InitialImportSource initial_import_source = 8;
  optional double bpm = 9;
  optional bytes overview_waveform_rgb = 10;      // qCompress blob, 11.4
}
message QuickCue { string name = 1; double position = 2; Color color = 3; }
message Loop     { string name = 1; optional double loop_in = 2; optional double loop_out = 3; Color color = 4; bool active_on_load = 5; }
message MainCue  { double position = 1; bool is_set_manually = 2; double initial_position = 3; }
message Color    { uint32 r = 1; uint32 g = 2; uint32 b = 3; uint32 a = 4; }
```

All positions are in **samples** of the decoded audio (at the file's sample rate)
and may be negative or fractional.

How Engine DJ renders `GetTrack.performance_data` (OBSERVED runs 1 and 2;
`TestQuickCuesMatchEngineDJ` reproduces two real tracks exactly):

| field | rule |
|---|---|
| `id` | empty |
| `beat_grid` | the `beatData` blob as stored; absent when NULL/empty |
| `overview_waveform` | the `overviewWaveFormData` blob as stored |
| `overview_waveform_rgb` | the bytes of the file `Database2/OverviewData/<database uuid>/<Track.id>.rgb` as stored; absent when the file is missing or empty; a 4-byte `00000000` file is sent as is |
| `quick_cues` | **only set slots** (position ≠ −1), keyed by slot index; `name`, `position`, `color` with its alpha (an alpha of 0 is simply omitted) |
| `main_cue` | present **iff the track has a quick-cues blob**: `position` = the main cue in use, `is_set_manually` = whether the DJ moved it, `initial_position` = the analysed default; an empty quick-cues blob gives `main_cue {}` |
| `loops` | only slots whose start **and** end are set; `loop_in`, `loop_out`, `name`, `color`; `active_on_load` = bit *slot* of the track's `activeOnLoadLoops` mask. A loop with a reversed range is sent; a loop whose end was +∞ was **left out** (run 2) |
| `bpm` | the raw tempo `COALESCE(bpmAnalyzed, bpm)` as a double (`124.00000000000001`, `-5`, `0`), not rounded; sent even for tracks that have no performance-data row (run 2); absent when both are NULL (INFERRED) |
| `initial_import_source` | from `thirdPartySourceId`: 0 → `SERATO`, 1 → `REKORDBOX`, 2 → `TRAKTOR`, any other value → `UNSPECIFIED` (present); NULL → absent (run 2) |

Engine's `trackData` blob (sample rate, sample count, key, loudness) is never sent.

### 11.2 qCompress framing

```
u32 BE   uncompressed length
...      zlib stream (RFC 1950) of the uncompressed bytes
```

Qt's `qCompress` of empty input is just `00 00 00 00` with no zlib stream; players
send exactly that for "no data" ([11.6](#116-what-players-send)). Engine DJ never
decompresses or validates these blobs on the EAAS path: whatever a client writes is
stored and served back verbatim (OBSERVED in code, report 13).

### 11.3 Beat grid (`beat_grid`, Engine `beatData`)

qCompress-framed; inflated layout (mixed endianness):

| offset | type | field |
|---|---|---|
| 0 | f64 BE | sample rate (e.g. 44100) |
| 8 | f64 BE | sample count of the track |
| 16 | u8 | grid is set (1) |
| 17 | u64 BE | marker count *n* of the **default** (analysed) grid |
| 25 | *n* × 24 bytes | markers |
| … | u64 BE | marker count *m* of the **adjusted** (user-edited) grid |
| … | *m* × 24 bytes | markers |
| … | 9 bytes | trailer, all zero in every observed blob; keep it |

Marker, **little-endian**:

| offset | type | field |
|---|---|---|
| 0 | f64 LE | sample offset of the marker |
| 8 | i64 LE | beat index at that offset |
| 16 | i32 LE | number of beats until the next marker |
| 20 | i32 LE | opaque (uninitialised-looking values on Engine OS; preserve them) |

Two markers per grid gives 138 bytes. The SC LIVE 4 writes a constant-tempo grid as
one marker four beats before the first downbeat (beat index −4) and one at the end
of the track (`perfdata.NewConstantBeatGrid` reproduces it exactly).

### 11.4 Overview waveforms (`overview_waveform`, `overview_waveform_rgb`)

Both are qCompress-framed with the same inflated layout:

| offset | type | field |
|---|---|---|
| 0 | u64 BE | entry count *n* (1024 in every observed blob) |
| 8 | u64 BE | entry count again |
| 16 | f64 BE | samples per entry (sample count / *n*) |
| 24 | *n* × 3 bytes | per entry: low, mid, high band value |
| 24 + 3*n* | 3 bytes | trailer: per-band maximum for `overview_waveform`; in the RGB variant the first byte differs from the band maximum (keep it verbatim) |

1024 entries give 3099 bytes. What the RGB variant's three bytes mean in colour terms
is UNKNOWN; players compute and send both.

### 11.5 Quick cues and loops (database blobs)

These are only relevant to hosts that keep Engine's database format; on the wire
cues and loops travel as protobuf maps.

Quick cues (`quickCues`), qCompress-framed, **big-endian**:

```
i64          slot count (8)
per slot:    u8 name length, UTF-8 name, f64 position (-1 = empty), u8 a, u8 r, u8 g, u8 b
f64          main cue position (the one in use)
u8           main cue moved by the user (1/0)
f64          analysed default main cue position
```

Loops (`loops`), **not** compressed, **little-endian**:

```
i64 LE       slot count (8)
per slot:    u8 name length, UTF-8 name, f64 LE start, f64 LE end,
             u8 start set, u8 end set, u8 a, u8 r, u8 g, u8 b
```

Which loops play on load is a separate integer column, `activeOnLoadLoops` (bit *n*
= slot *n*).

### 11.6 What players send

OBSERVED from the SC LIVE 4 (`re/evidence/golden/sclive4-putevents-*.bin`):

- `quick_cues` with **all eight slots**; empty slots have `position: -1` and an empty
  `color {}`.
- `loops` with all eight slots; empty ones `loop_in: -1`, `loop_out: -1`.
- `main_cue` always.
- `beat_grid` (62–65 bytes compressed), `overview_waveform` and
  `overview_waveform_rgb` — first as `00000000` (not yet computed), later with full
  data (330–500 bytes compressed for 30 s click tracks).
- `id` set to the track id; no `bpm`, no `initial_import_source`.

---

## 12. Artwork

`ListTrack.preview_artwork` (in `GetTracks` and `SearchTracks` only; `GetTrack` and
events carry no artwork) holds the bytes of the track's album art. OBSERVED runs 1
and 2 and code:

- Source: `AlbumArt.albumArt` if not NULL; otherwise, when `AlbumArt.hash` is a
  20-byte blob, the file `Engine Library/Artwork/<base64url-no-padding(hash)>.jpg`.
- Bytes are copied **verbatim**: no decoding, resizing or re-encoding. Run 2 sent a
  12-byte non-image blob (`"not an image"`) as is. An empty blob, a missing file, a
  missing `AlbumArt` row or no art id → field omitted.
- Formats seen: PNG (Engine's stored thumbnails, 256 px wide, 7–153 KB, ~55 KB
  average) and JPEG (5.1.0's `Artwork/` cache). Players display both (OBSERVED for
  200×200 JPEG on the SC LIVE 4).
- Keep thumbnails small: every page must fit the 4 MiB message limit
  ([4.1](#41-connection)); ≤ 256 px and a few tens of KB per image is safe.

OBSERVED oddity on the SC LIVE 4: two tracks of the same album showed and lost their
artwork alternately although both carried a JPEG — possibly a per-album cache in the
player (UNKNOWN).

---

## 13. Smartlists

A smartlist is a rule-based list. For the protocol it is just a list with a UUID id
and `list_type SMART`; how a host evaluates it is up to the host. What Engine DJ
does (OBSERVED run 2 and code;
[16-smartlist-rules-compiler.md](../re/findings/16-smartlist-rules-compiler.md)):

- `GetLibrary` lists smartlists at their place in the tree, with no children.
- `GetTracks {playlist_id: <listUuid>, list_type: SMART}` re-evaluates the rules on
  every call; filters are AND-ed after the rules; results are DISTINCT by origin
  pair; batching as for playlists.
- `ORDER_PLAYLIST` on a smartlist sorts **by rounded BPM** (Engine DJ rewrites it);
  other sorts as usual. Players open smartlists with `DATE_ADDED ASC`.
- Errors (missing smartlist, NULL/empty rules, invalid JSON, a rule SQLite rejects,
  every rule skipped as too new) → `ABORTED "Unable to read tracks"`, never
  `UNIMPLEMENTED`.
- Any change to a smartlist (create, rename, move, edit rules, delete) produces only
  `playlist_hierarchy_changed` ([14.6](#146-change-catalogue)); content events never
  name smartlists.

Engine DJ's stored rule format (needed only by hosts that read Engine databases):

```json
{"match":"all","rules":[{"col":"ROUND(bpmAnalyzed)","con":"BETWEEN","param":"120 AND 130","v":"2.20.0"},
                        {"col":"genre","con":"LIKE","param":"'%House%'","v":"2.20.0"}],"rv":2}
```

`match` `"all"` joins rules with AND, anything else (Engine DJ writes `"one"`) with
OR; `col` and `con` are spliced into SQL verbatim, `param` is bound (numbers for
numeric columns, text with its quotes removed for text columns); rules whose `v` is
newer than 2.21.0 are skipped. Report 16 gives the exact compiler; run 2 recorded
20 smartlists covering its edge cases (`internal/synth/spec.go` lists them).

---

## 14. Events: `EventStream`

The event stream is how a host tells players that something changed. It is the
only server-initiated traffic in EAAS. OBSERVED (runs 1 and 2, SC LIVE 4, code)
unless marked. Static detail:
[07-events-sync.md](../re/findings/07-events-sync.md),
[12-event-emission-catalogue.md](../re/findings/12-event-emission-catalogue.md).

### 14.1 Messages

```proto
rpc EventStream(EventStreamRequest) returns (stream EventStreamResponse);
message EventStreamRequest  { string library_id = 2; string device_id = 3; }   // no field 1
message EventStreamResponse { repeated Event event = 1; }
message Event {
  string library_id = 1;
  string device_id = 2;
  oneof data {
    EventPlaylistHierarchyChanged    playlist_hierarchy_changed     = 3;  // {}
    EventPlaylistsContentChanged     playlists_content_changed      = 4;  // { repeated string playlist_id = 1; }
    EventTrackMetadataChanged        track_metadata_changed         = 5;  // { repeated TrackMetadata track_metadata = 1; }
    EventTrackPerformanceDataChanged track_performance_data_changed = 6;  // { repeated TrackPerformanceData track_performance_data = 1; }
  }
}
```

`EventStream` is **server-streaming** (some prior-art implementations declared it
unary, which makes players reconnect in a loop). In events sent by the host,
`Event.library_id` and `Event.device_id` are always empty; players ignore them
anyway (OBSERVED: the SC LIVE 4 reacted identically with empty, foreign or its own
ids). `EventAck` exists in the schema but is never used.

### 14.2 Opening a stream

The SC LIVE 4 opens one stream right after `GetLibrary`:
`EventStreamRequest {device_id: "<its uuid>"}` (`1a 24 "557a0d7b-…"` on the wire),
`library_id` empty, no deadline.

| condition | result |
|---|---|
| `device_id` empty | `ABORTED "Device id was empty"` |
| another stream with the same `device_id` is open | the **new** stream fails with `ABORTED "Device id was already registered"`; the old one stays |
| otherwise | registered; `library_id` is not checked (OBSERVED for `""` and the database UUID) |

The duplicate rule can lock a player out until its stale stream dies (for example
after a network loss the host has not noticed); see `Compat.ReplaceDuplicateDeviceStreams`
([18](#18-deliberate-deviations-servercompat)).

### 14.3 Stream start

Immediately after registering, the host sends **one** message with two events:

```
EventStreamResponse { event: [ {playlist_hierarchy_changed {}}, {playlists_content_changed {}} ] }
payload bytes: 0a 02 1a 00 0a 02 22 00
```

The player reacts by reloading the tree (`GetLibrary`) and the list on screen
(`GetTracks`). Every (re)opened stream therefore re-synchronises the player.
`server.Server.Resync()` sends the same pair to every open stream.

### 14.4 Framing, ordering, termination

- One `EventStreamResponse` per change while the stream is idle. Changes that arrive
  while a write is still in flight are sent **together** in the next message, in
  order (coalescing). OBSERVED in code; run 2's writes, a few milliseconds apart,
  arrived as separate messages.
- Each track event names **one track** and carries its **full current record**,
  re-read at send time (`TrackMetadata` as in [7.1](#71-trackmetadata);
  `TrackPerformanceData` as in [11.1](#111-fields) but with `id` set).
- The stream never ends with OK. Engine DJ ends it with:

  | status | when |
  |---|---|
  | `ABORTED "Server restarting"` | its gRPC server restarts; Engine DJ polls network interfaces every 5 s and restarts on any change |
  | `ABORTED "Server shutting down"` | application exit (new streams are then refused with `UNIMPLEMENTED`) |
  | `ABORTED "Write to event stream failed"` | a write failed |
  | `CANCELLED` | the client cancelled |

- There is no application-level heartbeat; liveness relies on the client's HTTP/2
  pings ([4.1](#41-connection)).

The SC LIVE 4 **cancels and reopens** its stream from time to time even when
nothing is wrong: in `eaasd-live-02.log` the streams lasted 4 min 19 s, 9 min 47 s
and 13 min 3 s, and each time a new stream was opened about 5 s later. Each reopen
is followed by the stream-start pair and a full reload, so a host sees a burst of
`GetLibrary` + `GetTracks` roughly every ten minutes from an idle player.

### 14.5 Echo and fan-out

Who receives a change depends on where it came from. OBSERVED run 2
(`writes/write-events.json`, one writer stream and one observer stream) and run 1:

| change | the writing device's stream | every other stream |
|---|---|---|
| `PutEvents` metadata that **changes** the stored tempo or key | 1 `track_metadata_changed` | **2** identical `track_metadata_changed`, in two messages |
| `PutEvents` metadata that changes nothing (tempo ≤ 0 or equal, key equal or empty) | none | 1 |
| `PutEvents` performance data | none | 1 `track_performance_data_changed` |
| `PutEvents` whose `Event.device_id` is empty | 2 (it matches no registered device) | 2 |
| a change made on the host itself | 1 (INFERRED from code) | 1 |

Why (OBSERVED in code, report 12): Engine DJ's track save notifies "changed, origin
none" whenever a column really changed, which reaches every stream; the PutEvents
handler then notifies "changed, origin = `Event.device_id`", which reaches every
stream except the one registered with that device id. Performance data never goes
through the track save. A metadata write naming two tracks produced the events per
track (three deliveries for the first, then three for the second).

A clean host may send a single copy to the other devices (players treat repeats as
no-ops, INFERRED from their code): `Compat.SingleWriteEvent`.

### 14.6 Change catalogue

What Engine DJ emits for edits made in its own library (INFERRED from its code,
report 12; the PutEvents rows and resync behaviour are OBSERVED):

| change | events |
|---|---|
| tracks added to playlist L (also via drag and drop of a list) | `playlists_content_changed [ancestors of L…, L]`, then `playlist_hierarchy_changed` |
| tracks removed from L | content changed for L's ancestors, L and L's descendants |
| entries of L reordered or renumbered | content changed `[L]` |
| list moved | content changed for old and new ancestors, the list and its descendants, then hierarchy |
| top-level playlist deleted | hierarchy only (the empty content set is dropped) |
| nested playlist deleted | hierarchy, then content changed for its former ancestors |
| playlist created, renamed, packed; any smartlist change | hierarchy only |
| tracks imported (files, Rekordbox/Serato/Traktor, streaming, stems) | `playlists_content_changed ["0"]` (`"0"` = the collection) — **no** track events for new tracks |
| tracks deleted from the collection | content changed for the lists that held them, then `"0"` — no track event |
| track metadata edited, re-imported or re-analysed in Engine DJ | `track_metadata_changed` (full record) |
| cues, loops, grid edited in Engine DJ | `track_performance_data_changed` (full record) |
| `PutEvents` from a player | see [14.5](#145-echo-and-fan-out) and [section 15](#15-write-back-putevents) |

Content ids are decimal playlist ids, de-duplicated; Engine DJ never sends an
empty `playlists_content_changed` for a library change (an empty one is valid,
see below).

### 14.7 What players do with events

OBSERVED on the SC LIVE 4 (report 10) and in the shared client code (report 12):

| event | player reaction |
|---|---|
| `playlist_hierarchy_changed` | immediately `GetLibrary {}`, then `GetTracks` of the list on screen |
| `playlists_content_changed [ids]` | `GetTracks` of the list on screen **if** its id is in the set (`"0"` = the collection view) **or the set is empty**; otherwise nothing — a list that is not displayed is fetched anyway when the DJ opens it |
| `track_metadata_changed` | no request; no browse row is refreshed. The player updates its **local copy** of tracks it already holds (loaded before): title, artist, album, genre, key and so on; for a track currently on a deck the tempo is not changed |
| `track_performance_data_changed` | no request; updates the local copy of a held track: cues, main cue, loops, active-on-load loops, waveforms when non-empty, and the beat grid only if the track is **not** loaded on a deck; the deck reloads cues, loops and waveforms |

When one message holds both kinds of list events, the hierarchy is processed first
(INFERRED from code). Players do not filter events by `library_id` or `device_id`
(OBSERVED).

### 14.8 Driving players

A host can make connected players refresh at will (OBSERVED on the SC LIVE 4):

| goal | send |
|---|---|
| reload everything (tree and visible list) | the stream-start pair, or `playlist_hierarchy_changed {}` |
| refresh the list on screen, whatever it is | `playlists_content_changed {}` (empty set) |
| refresh one list if it is on screen | `playlists_content_changed {playlist_id: ["<id>"]}` |
| change a title shown in a list | the content event for that list (track events do not touch browse rows) |
| force a full reconnect | end the stream with `ABORTED "Server restarting"` |

This is how "live" folders work: change what `GetLibrary`/`GetTracks` return, then
send the corresponding event. `server.Server.Resync()` and `server.Server.Publish()`
implement it; `library.Watcher` turns backend changes into events.

---

## 15. Write-back: `PutEvents`

Players write their analysis and DJ annotations back to the host. OBSERVED (run 2
`writes/`, run 1, SC LIVE 4) unless marked. Static detail:
[07-events-sync.md](../re/findings/07-events-sync.md),
[13-putevents-perfdata-roundtrip.md](../re/findings/13-putevents-perfdata-roundtrip.md).
Tests: `TestPutEventsWriteBack`, `TestPutEventsEchoAndKeys`.

```proto
message PutEventsRequest  { string library_id = 1; repeated Event events = 2; }
message PutEventsResponse { uint64 latest_event_processed = 1; }
```

### 15.1 Request handling

- `library_id` is checked as in [6.1](#61-library_id): an invalid one fails with
  `ABORTED "Database connection error"` and **nothing is written** (OBSERVED run 2;
  an earlier static report claimed it was ignored).
- Events are applied in order; each must hold `track_metadata_changed` or
  `track_performance_data_changed`, each of which may name several tracks. The call
  stops at the first error; earlier events stay applied (INFERRED from code).
- `Event.device_id` names the writer for echo suppression ([14.5](#145-echo-and-fan-out));
  it may be empty (then every stream gets every copy).
- The answer is an empty `PutEventsResponse` (`latest_event_processed` = 0). The
  SC LIVE 4 also accepted `1`; it does not use the value.

| condition | status |
|---|---|
| no events | `ABORTED "Request had no events"` |
| an event with no data, or with a hierarchy or content event | `ABORTED "Invalid event type"` |
| a track id that does not parse | `ABORTED "Data error"` |
| a track id not in the library | `ABORTED "Could not locate track"` |
| a quick-cue slot ≥ 8 | `UNIMPLEMENTED`, empty message; that track's data is not applied (OBSERVED) |
| a non-empty `key` without leading digits | `UNIMPLEMENTED` (INFERRED: `std::stoi` throws) |
| the database refuses the save | `ABORTED "Failed to save metadata"` / `"Failed to save performance data"` (code) |
| `track_metadata_changed` with an empty list | OK, nothing happens |

### 15.2 `track_metadata_changed`

Only two fields of each `TrackMetadata` are used; everything else (title, artist,
rating, …) is **ignored** (OBSERVED: run 1 and run 2 sent title, artist and rating
changes; none was applied).

| field | effect |
|---|---|
| `id` | the track ([6.2](#62-track-ids)) |
| `bpm` | stored as the analysed tempo (`bpmAnalyzed`, unrounded: 131.5 stays 131.5 and renders as 132) **only if > 0**; 0, negative or absent leave it unchanged |
| `key` | decimal key index parsed like `std::stoi`: leading digits count, the rest is ignored (`"3"` → 9A, `"8A"` → **8** = 12B); `"-1"`, `"24"` are stored as such (and then render as no key); `""` leaves the key unchanged while the tempo still applies |

Players send `key` as the decimal index (`"1"` = 8A), never a Camelot name
(OBSERVED).

### 15.3 `track_performance_data_changed`

Per `TrackPerformanceData` (blobs as in [section 11](#11-performance-data)):

| field | effect |
|---|---|
| `beat_grid` + `overview_waveform` | replaced **only if both are non-empty**; a 4-byte `00000000` counts as non-empty and is stored as is. One without the other is silently ignored |
| `overview_waveform_rgb` | replaced when non-empty, independently |
| `quick_cues` + `main_cue` | **always rewritten**: eight slots rebuilt from the map (missing slots become empty, `position -1` means empty), the main cue from `main_cue`. If `main_cue` is absent Engine DJ stores uninitialised values (read back as `position ≈ 1e-311`, `is_set_manually: true`) — send it, or store "no main cue" |
| `loops` | **always rewritten**: eight slots; a loop counts as set only when both `loop_in` and `loop_out` are present and not −1; slots ≥ 8 are ignored |
| active-on-load | rebuilt from the loops' `active_on_load` flags |
| `bpm`, `initial_import_source`, `id` beyond identifying the track | ignored (the tempo only changes through metadata) |

No blob is decoded or validated: garbage is stored and served back verbatim.

### 15.4 Events caused

After applying, the host re-reads the track and pushes the full record:
`track_metadata_changed` or `track_performance_data_changed`, with the fan-out of
[14.5](#145-echo-and-fan-out).

---

## 16. Player behaviour (Engine OS 5.0.4, SC LIVE 4)

What a host must be ready for. OBSERVED on a real SC LIVE 4 (report 10, the probe
sessions, `eaasd-live-02.log`, `playground-01.log`, `sclive4-eaasd-live-02.pcapng`)
unless marked; the client code is shared with Engine DJ's desktop client (report
08, report 15), which fills gaps marked INFERRED.

### 16.1 Connecting

1. Discovery requests every 2 s, all the time ([3.1](#31-request-client--broadcast)).
2. Nothing else until the DJ selects the library. Then `GET /ping` on 50020,
   `CreateTrust` on first contact (later reconnects skip it), `GetLibrary {}`,
   `EventStream {device_id}`, and `GetTracks` for the view on screen.
3. After the host restarts, the player reconnects by itself to the library it had
   selected: `EventStream`, `GetLibrary`, `GetTracks` (no `CreateTrust`).
4. A player that got `NOT_FOUND` from our early probe for a `GetTrack` fell back to
   refreshing the list; it had kept the previous list on screen until the source was
   re-selected.

### 16.2 Transport habits

- HTTP/2 PING about every 2 s on idle connections; the host must not police them
  ([4.1](#41-connection)).
- Unary calls with a 5 s deadline; streams without one.
- The event stream is cancelled and reopened every few minutes
  ([14.4](#144-framing-ordering-termination)).
- One HTTP/1.1 keep-alive connection for `/ping` and downloads, reused when possible.

### 16.3 Browsing

| view | request |
|---|---|
| collection ("All tracks") | `GetTracks {page_size: 25, sort: [DATE_ADDED ASC], list_type: PLAY}` (no `playlist_id`) |
| playlist | `GetTracks {playlist_id, page_size: 25, sort: [ORDER_PLAYLIST ASC], list_type: PLAY}` |
| smartlist | `GetTracks {playlist_id, page_size: 25, sort: [DATE_ADDED ASC], list_type: SMART}` |

In the live capture every `GetTracks` (67 of them) had this shape: no filters, no
`library_id`. The player does not issue a new call for the next page: it keeps
**reading the same stream** and asks for more when the DJ scrolls past 50 % of what
it has (OBSERVED in code, report 15). End of results is a message shorter than
`page_size` or the end of the stream. One message holding all tracks was accepted
too. The player does not cache lists: it re-requests on every open and after
events.

### 16.4 Search and categories

- **Free-text search** (OBSERVED live): on **every keystroke** one
  `SearchTracks {query: <text as typed>, query_fields: [TITLE, ARTIST], page_size: 20, sort: [DATE_ADDED ASC]}`
  (no filters unless "Match" is on; no `library_id`), and once the first results
  have been read (also when there are none) one
  `GetSearchFilters {query, query_fields: [TITLE, ARTIST]}`. The text is
  not trimmed or case-folded (`"T"`, `"Tg"`, `"Tgh"`). There is no debounce: a new
  keystroke cancels the previous search stream. Clearing the text sends nothing.
  `SEARCH_QUERY_FIELD_BPM` was never sent.
- **Categories** (INFERRED from the Engine OS QML and the client code, report 15):
  under search results the player offers Genre, Artist, Album, BPM and Key
  containers built from `GetSearchFilters`. Opening a value sends `SearchTracks` with
  the same `query`, `query_fields` and sort, `page_size: 25`, plus one filter:

  | category | filter values sent |
  |---|---|
  | Genre, Artist, Album | the value exactly as listed |
  | BPM | integers from *bpm − t* to *bpm + t*, *t* = the "BPM Filter Tolerance" preference (0, 1, 2, 3, 5, 10 or 15) |
  | Key | the **Camelot name as listed**, e.g. `"8A"` — which Engine DJ never matches ([9.2](#92-filters)), so key categories are always empty against Engine DJ |
  | "No Genre", "No Artist", "No Album", "No Key" | `""` |
  | "No Bpm" | nothing: the player fails with "An internal error occurred" before sending (`stoi("")`) |

- **Match** (deck tempo range / key compatibility) adds a BPM filter and a KEY filter
  to every request; its KEY values are **decimal indexes** (`"1"` = 8A).

### 16.5 Loading a track

`GetTrack {track_id}` (the id exactly as listed, `library_id` empty), then the whole
file over HTTP ([10.2](#102-the-download-request)). The player decodes the file
itself. `GetTrack` is the host's only signal that a track is being loaded; it does
not say which deck.

### 16.6 Analysis write-back

When the loaded track came without analysis (no beat grid or waveform from the
host), the SC LIVE 4 analyses it and writes back with `PutEvents`, **one event per
call**, `device_id` = its UUID, `library_id` empty (whether it also writes back for
tracks that arrive analysed is UNKNOWN):

1. about 1 s after `GetTrack`: `track_performance_data_changed` with a beat grid,
   cues, loops, main cue and **empty** waveforms (`00000000`), and
   `track_metadata_changed {id, bpm, key}` with a **provisional `bpm: 120`** and a
   key;
2. about 1 s later: the same pair with the full overview waveforms, the real tempo
   and key (`playground-01.log`: `bpm=120 key=8B` then `bpm=132 key=8B`);
3. occasionally a third identical pair.

`key` is the decimal index ([7.3](#73-musical-keys)). Against Engine DJ each of these
metadata writes that changes something produces two events at every other player
([14.5](#145-echo-and-fan-out)). A host that wants to remember the analysis must
implement [section 15](#15-write-back-putevents); a host that ignores writes still
works, but then serves the track unanalysed again next time (INFERRED: the player
re-analyses it). (Development note: very short mono
test files were analysed at a wrong tempo; 60 s stereo files were analysed
correctly.)

### 16.7 What players ignore

`track_count`, `composer`, `remixer`, `Event.library_id` and `Event.device_id`,
`PutEventsResponse.latest_event_processed`, the announced version string; they
never call `GetLibraries`, `GetCredentials` or the history methods.

---

## 17. Engine DJ 5.1.0 quirks and crashes

Behaviour of Engine DJ 5.1.0 that an interoperable host does **not** need to copy,
but a client talking to Engine DJ must survive. All OBSERVED unless marked.

| # | quirk | effect / advice |
|---|---|---|
| 1 | **Crash on large track numbers.** `GetTrack` with an id number ≥ 2³² (`9223372036854775807 <uuid>` in run 2, `18446744073709551616 <uuid>` in an earlier attempt) kills the Engine DJ process: the call fails with a reset connection and the port refuses connections afterwards. Cause: an uncaught `std::out_of_range` from `std::stoul` (INFERRED from code). | Clients must never send such ids; tests must run them last. A host should answer `ABORTED "Track id error"` or `"Could not locate track"`. |
| 2 | **Key categories return nothing.** Players send Camelot names (`"8A"`) as KEY filter values; Engine DJ compares them with the stored integer index. | Every Key category on a player is empty against Engine DJ. A host may also match Camelot names (`Compat.FixPlayerFilters`). |
| 3 | **"No Bpm" category fails on the player** before any request. | Nothing a host can fix by answering differently; omitting empty BPM entries hides it (Engine DJ never lists NULL tempos anyway). |
| 4 | **BPM search fails** on a single-database host: `SearchTracks` → `ABORTED "Unable to read tracks"`, `GetSearchFilters` → `ABORTED "Database connection error"` (SQLite: `no such column: combinedBPM`). It works only with several databases attached (INFERRED). | Players never send it; a host may implement it (`Compat.AllowBPMSearch`). |
| 5 | **Duplicate device ids are refused**, so a player whose old stream the host still considers open cannot reconnect its event stream. | `Compat.ReplaceDuplicateDeviceStreams`. |
| 6 | **Unloadable tracks.** For a track whose stored path is not in normal form (backslashes, `./`/`../`, doubled `/`, an absolute stored path) `GetTrack` hands out a normalised URL that the download handler then refuses with **403**. | Hosts should serve exactly the URLs they hand out. |
| 7 | **Empty files**: `GetTrack` succeeds (`file_size` omitted), the download then fails with 404. | A host may answer `Could not locate track` instead. |
| 8 | **Corrupt quick cues** (a blob with nine slots): `GetTrack` → `UNIMPLEMENTED` (an exception). **Corrupt loops** (a truncated blob): `GetTrack` answers with a loop name that is not valid UTF-8; gRPC C++ only logs it, but strict protobuf decoders (Go) reject the whole response. | Hosts must validate stored blobs; clients should expect failures on bad data. |
| 9 | **`PutEvents` without `main_cue`** stores uninitialised memory as the main cue (`≈ 1e-311`, "set manually"). A quick-cue slot ≥ 8 makes the call fail with `UNIMPLEMENTED`. | Players always send all eight slots and `main_cue`. |
| 10 | **Lenient list ids**: `"1abc"`, `" 1"`, `"+1"`, `"4294967297"` select playlist 1; a smartlist UUID sent as `PLAY` selects playlist 5 (its leading digit). | Clients echo ids exactly; hosts need not copy this. |
| 11 | **Lenient track ids**: any string containing `"<digits> <uuid>"` is accepted (`"x1 <uuid>"`, `"-1 <uuid>"` → track 1). | Hosts need not copy this. |
| 12 | **`ORDER_PLAYLIST` outside a playlist** (collection, search) is an SQL error → `ABORTED "Unable to read tracks"`; on a smartlist it means BPM order. | Players never sort the collection or search results by it. |
| 13 | **HTTP Range oddities** (cpp-httplib): the end of `Content-Range` is not clamped to the file size; 416 has two different shapes ([10.3](#103-server-behaviour)). | No player uses Range. |
| 14 | **No discovery from the same machine**: Engine DJ ignores requests from its own addresses. | Test discovery from another host. |
| 15 | **Smartlist edge cases** fail the whole call: an empty rule list, broken JSON, `=` or `!=` on a value containing `\`, `%` or `_`. | ABORTED "Unable to read tracks". |
| 16 | **Background analysis**: a track that was not analysed got a tempo, key, beat grid and waveforms from Engine DJ itself while it was serving (run 2, track 13). Whether events were sent for it is UNKNOWN. | Expect tracks to change without client writes. |
| 17 | **NULL key renders as `"8B"`** (INFERRED from code), so players show 8B for unanalysed tracks; stored values outside 0–23 render as no key. | `Compat.BlankUnknownKey`. |
| 18 | Trust is requested but never enforced; `latest_event_processed` is always 0; `track_count` is always 0. | Informational. |

---

## 18. Deliberate deviations: `server.Compat`

This repository's server reproduces Engine DJ 5.1.0 by default. `server.Config.Compat`
(`server/config.go`) switches individual quirks off; the zero value is faithful.

| option | Engine DJ (default) | with the option |
|---|---|---|
| `AllowBPMSearch` | `SearchTracks` with `SEARCH_QUERY_FIELD_BPM` and a non-empty query → `ABORTED "Unable to read tracks"` | BPM is searched as the rounded tempo |
| `ReplaceDuplicateDeviceStreams` | a second `EventStream` with an open device id → `ABORTED "Device id was already registered"` | the new stream replaces the old one, which ends with that status |
| `FixPlayerFilters` | KEY filters match only decimal indexes; `GetSearchFilters` passes on whatever BPM list the backend computes | KEY filters also match Camelot names (players' key categories work); empty BPM entries (which players show as a broken "No Bpm") are dropped from `GetSearchFilters` |
| `BlankUnknownKey` | a track without a key is sent with key `"8B"` | it is sent with no key |
| `SingleWriteEvent` | a `PutEvents` that changes tempo or key reaches the writer once and every other device twice | every other device gets it once; the writer nothing |

`cmd/eaas-playground` runs with `BlankUnknownKey` and `FixPlayerFilters`. Other
configuration that departs from Engine DJ on purpose: `Config.AnswerOwnAddresses`
(answer discovery from the same machine), `Config.Trust` (a `TrustPolicy`; Engine
DJ asks the user, the default grants everyone), and the backend capabilities of
`library/extend.go` (a `library.Searcher` answers `SearchTracks` freely — any query
language, any fields including BPM, its own order).

---

## 19. Known deviations of this implementation

Differences between this repository's code and the evidence, found by reading the
code and by replaying run 2's `phase-a/cases.json` with `conformance.Record` against
this server over a backend built from `internal/synth` (the synthetic library run 2
used). Unless an item says otherwise it concerns the `server` and `library` packages,
not a backend's choices. The evidence wins in every case.

Status after the `enginedb` work (2026-10-25): items marked **fixed** are covered by
tests in `server/run2_test.go`, `library/run2_test.go` and the run-2 conformance
tests of `enginedb` (`enginedb/conformance_test.go`, `enginedb/writes_test.go`:
432 read-only and 56 write cases, zero differences apart from the documented
allowlist). `enginedb` reproduces the query semantics of items 11–14 exactly
because it runs Engine DJ's SQL; the remaining notes about them concern the
in-memory model (`library.Select`/`Search`/`Options`) used by other backends.

**Identifiers and request validation**

1. **Fixed.** `library_id` is compared exactly (an upper-case UUID is a
   `Database connection error` / `Unable to read tracks`).
2. **Fixed.** `PutEvents` validates `library_id` per event: `ABORTED "Database
   connection error"`, nothing written.
3. **Fixed.** `GetTrack` and `PutEvents` use `library.FindTrackID`: Engine DJ's
   pattern as a *search* (`"-1 <uuid>"`, `"x1 <uuid>"`, `"1 <uuid>x"` name track 1),
   the UUID kept as written and compared exactly by backends that keep stored case
   (`enginedb`; `library.TrackID.Database` is now documented as "as stored").
   Numbers ≥ 2³², which crash Engine DJ, answer `ABORTED "Could not locate track"`.
   `library.ParseTrackID` (anchored, lower-cased) is unchanged for other uses.
4. **Fixed.** `playlist_id` follows Engine DJ: `PLAY` ids through `std::stoll`
   (`" 1"`, `"+1"`, `"01"`, `"1abc"`, `"1.5"`, a smartlist UUID → a playlist by its
   leading number; no digits or out of `int64` range → `ABORTED "Unable to read
   tracks"`), reduced to 32 bits (`"4294967297"` → 1), 0 = collection, negative →
   `ABORTED`; `UNSPECIFIED` takes whole numbers as playlists and anything else as a
   smartlist id. `TestGetTracksPagingAndLists` now asserts the live answer.
5. **Fixed.** `ORDER_PLAYLIST` on the collection and in `SearchTracks` →
   `ABORTED "Unable to read tracks"`.
6. **Fixed.** `GetSearchFilters` with `SEARCH_QUERY_FIELD_BPM` and a non-empty query
   → `ABORTED "Database connection error"` (unless `Compat.AllowBPMSearch`).

**Rendering**

7. **Fixed.** `TrackMetadata.bpm` is omitted when the rounded tempo is negative.
8. **Fixed.** `GetTrack` sends the track's tempo in `performance_data.bpm` also
   when the backend has no performance data.
9. **Fixed.** `library.PerformanceData.HasInitialImportSource` sends an explicit
   `UNSPECIFIED`.
10. **Fixed.** Loops with non-finite points are left out.

**Query semantics** (`library/query.go`)

11. Open for the in-memory model: it still has no NULL distinct from `""` and 0
    (filter `""` also matches empty strings, NULL and `""` sort equal, one empty
    filter entry instead of two, …). Exact in `enginedb`.
12. **Fixed** for keys: `library.UnnamedKey` is a stored −1 (sent as `""`, matched
    by the KEY filter `"-1"`, not by `""`, sorted with NULL); NULL stays `NoKey`
    (`"8B"`); keys outside 0–23 sort by Engine DJ's rank formula and each forms its
    own `""` filter entry.
13. **Fixed.** BPM filter values are compared numerically (`"120.0"` matches 120).
14. **Fixed** for the unsorted order: ties break by `(originDatabaseUuid,
    originTrackId)`. Engine DJ's other tie orders come from SQLite's query plans
    (e.g. reversed rows for some descending sorts); only `enginedb` reproduces them.

**Write-back**

15. **Fixed.** A quick-cue slot ≥ 8 in `PutEvents` → `UNIMPLEMENTED ""`, nothing of
    that event applied.
16. `PutEvents` without `main_cue` stores main cue 0 / not set; Engine DJ stores
    uninitialised memory. Deliberate (allowlisted in the `enginedb` write test).

**HTTP** (`server/http.go`)

17. **Fixed.** Every `HEAD` answer carries `Accept-Ranges: bytes`.
18. **Fixed.** `Content-Range` echoes the requested end (`bytes 0-999999999/<size>`).
19. **Fixed.** Malformed, reversed and non-`bytes` ranges → 416 with the
    `Error Status:416\0` page; a start beyond the end → 416, empty body,
    `Content-Range: bytes <start>-<size-1>/<size>`.
20. **Fixed.** Several ranges → `multipart/byteranges` with cpp-httplib's layout
    and a random `--cpp-httplib-multipart-data-…` boundary (so body bytes differ
    per request, as in Engine DJ); `HEAD` with `Range` → 206 with `Content-Range`.
21. **Fixed** for backends implementing `library.MediaStater` (`enginedb`): an
    empty file passes `GetTrack` without `file_size`, only the download 404s.
    Backends without it (e.g. `memory`) still answer `Could not locate track`.
22. Download validation is the backend's: `library/memory` accepts only the exact
    announced path. `enginedb` implements Engine DJ's validator (relative to the
    library folder, case-sensitive above it, `UPPER()` match on `Track.path`, `..`
    not resolved, `\` accepted) and matches every run-2 HTTP case.

**Transport and lifecycle**

23. grpc-go cannot reproduce Engine DJ's HTTP/2 SETTINGS exactly: it does not
    advertise `MAX_CONCURRENT_STREAMS = 2147483647`, `MAX_FRAME_SIZE = 4194304` or
    `0xFE03`; fixing the window sizes disables grpc-go's BDP estimation; response
    headers such as `grpc-accept-encoding` may differ (INFERRED). None of this
    matters to the SC LIVE 4.
24. The server binds `0.0.0.0` for gRPC and HTTP; Engine DJ binds each interface
    address. Functionally equivalent.
25. Shutdown refuses new event streams with `ABORTED "Server shutting down"` (Engine
    DJ: `UNIMPLEMENTED`); there is no `"Server is unavailable"` for list streams and
    no `"Server restarting"` (the server does not restart on network changes).

**Documentation in code**

26. **Fixed.** The `Compat.FixPlayerFilters` comment now says Engine DJ lists no
    empty BPM entry and the removal only matters for `library.FilterProvider`s.
27. **Fixed.** `docs/ARCHITECTURE.md` and the `PlaylistTracks` comment say Engine DJ
    lists a list's own entries.
28. **Fixed.** The `Compat.BlankUnknownKey` comment distinguishes NULL keys (`"8B"`)
    from stored keys outside 0–23 (always empty).

**Also found by the run-2 conformance tests (fixed)**

29. A quick-cue or loop blob without exactly eight slots (or unparsable) makes
    `GetTrack` answer `UNIMPLEMENTED ""` (Engine DJ: run 2 `risky/` track 47). For a
    truncated loops blob Engine DJ sends invalid protobuf (track 48); this server
    answers `UNIMPLEMENTED ""` too.
30. GetTracks via `library.TrackQuerier` is paged in the backend's order without
    re-sorting, so a backend can reproduce Engine DJ's tie orders.
31. The active-on-load mask written by `PutEvents` is Engine DJ's 32-bit
    `1 << (key & 31)` over every loop entry, keys ≥ 8 included (key 40 sets bit 8;
    bit 31 makes the stored value negative); it used to ignore keys ≥ 63.

---

## 20. Open questions

| question | status | how to settle it |
|---|---|---|
| Does `track_metadata_changed` update a deck's title or key on the player? | INFERRED yes for loaded tracks, never for browse rows | push an event for a loaded track on a real player |
| Does `track_performance_data_changed` update a loaded deck's cues and waveforms but not its grid? | INFERRED | same |
| Does the player keep its local copies of streamed tracks after unload or reboot? | UNKNOWN | push events for a track loaded earlier |
| How does a host-provided analysis (grid, waveforms) affect the player's write-back? | UNKNOWN | serve analysed tracks and watch `PutEvents` |
| Engine DJ's multi-database behaviour with real drives (union, BPM search, read-only drives) | INFERRED from code and replay | Engine DJ with an Engine-formatted drive attached |
| Content-event ids and order for nested playlist edits in Engine DJ | INFERRED from code | two event streams against Engine DJ while editing |
| How Engine DJ renders a NULL key | INFERRED `"8B"` | a track with NULL key in a live run |
| Whether the player handles ids mixing several origin UUIDs and the same file under two ids | INFERRED yes | serve such tracks to a real player |
| The meaning of the RGB overview bytes | UNKNOWN | compare with Engine DJ's rendering |
| `ed25519_pk` / `wireguard_port`: a future real key exchange? | UNKNOWN; Engine DJ 5.1.0 ignores both | — |

---

## 21. Source index

| topic | evidence | code and tests | static report |
|---|---|---|---|
| schema | `proto/testdata/*-descriptors.binpb` | `proto/*.proto`, `proto/descriptor_test.go` | — |
| discovery | `captures/sclive4-passive-01.pcapng`, run 1 | `discovery/`, `discovery/discovery_test.go` | [01](../re/findings/01-discovery.md) |
| trust | run 1, probe sessions | `server/trust.go`, `TestCreateTrust` | [02](../re/findings/02-trust.md) |
| gRPC transport | `captures/*.pcapng` | `server/server.go`, `TestToleratesFrequentPings` | [03](../re/findings/03-grpc-server.md) |
| browse, ids, paging | run 2 `phase-a/`, run 1 | `server/library_service.go`, `TestGetTracksPagingAndLists`, `TestGetLibraryTree`, `TestListSelection`, `enginedb/conformance_test.go` | [04](../re/findings/04-library-browse.md), [18](../re/findings/18-multi-database-semantics.md) |
| search, filters | run 2 `phase-a/`, run 1 `search2-*` | `library/query.go`, `library/conformance_test.go`, `TestSearchAndFilters`, `TestFixPlayerFilters` | [06](../re/findings/06-search.md), [15](../re/findings/15-client-search-and-category-requests.md) |
| GetTrack, HTTP | run 2 `phase-a/` (`http/*`, `track/*`), `risky/`, run 1 `dl-*` | `server/http.go`, `client/client.go`, `TestGetTrack`, `TestHTTPFileServer`, `TestDownloadPathMatchesEngineOS` | [05](../re/findings/05-track-and-http.md), [17](../re/findings/17-track-path-url-and-validator.md) |
| performance data, artwork | `golden/`, `perfdata/testdata/`, run 2 | `perfdata/`, `server/convert.go` | [05](../re/findings/05-track-and-http.md), [13](../re/findings/13-putevents-perfdata-roundtrip.md), [14](../re/findings/14-external-blob-stores.md) |
| smartlists | run 2 `tracks/playlist/smart/*` | `store/smartlist.go`, `enginedb/smartlist.go` (Engine DJ's compiler) | [16](../re/findings/16-smartlist-rules-compiler.md) |
| events, write-back | run 2 `writes/`, run 1 `events-a`, `echo-*`, `resync-experiments-01.json` | `server/events.go`, `TestEventStreamLifecycle`, `TestPutEventsWriteBack`, `TestPutEventsEchoAndKeys` | [07](../re/findings/07-events-sync.md), [12](../re/findings/12-event-emission-catalogue.md), [13](../re/findings/13-putevents-perfdata-roundtrip.md) |
| player behaviour | report 10, `probe-session-*.jsonl`, `eaasd-live-02.log`, `playground-01.log`, `sclive4-eaasd-live-02.pcapng` | `client/` | [08](../re/findings/08-client.md), [15](../re/findings/15-client-search-and-category-requests.md), [19](../re/findings/19-firmware-engineos-5.0.4.md) |

Evidence paths are relative to `re/evidence/`; run 1 is `live/enginedj-5.1.0-run1/`,
run 2 is `live/enginedj-5.1.0-run2/`. The synthetic library behind run 2 is
`internal/synth/spec.go`; its case list is `internal/synth/cases.go`.

### Resolved conflicts between sources

| topic | earlier claim | resolution |
|---|---|---|
| `GetTracks` with a non-numeric `PLAY` id | `UNIMPLEMENTED ""` (report 04, this repo's test) | `ABORTED "Unable to read tracks"`; lenient prefixes select a playlist (run 2) |
| `PutEvents.library_id` | ignored (report 07) | validated (report 18, confirmed by run 2) |
| empty `key` in `PutEvents` metadata | `std::stoi` throws, nothing saved (report 12) | the key is left unchanged and the tempo still applies (run 2) |
| GetTrack for an empty file | "Could not locate track" for missing/empty (report 17, this repo's contract) | OK with `file_size` 0; only the download fails (run 2) |
| folders list descendants' tracks | report 04, `ARCHITECTURE.md` | Engine DJ lists the list's own entries; descendants appear only through inherited entries Engine DJ writes (run 2 + code, [8.3](#83-gettracks)) |
| tie order | none defined (reports 04, 16) | still undefined; run 2 shows the patterns in [9.1](#91-sort) |
| which `GetTrack` id crashes Engine DJ | `18446744073709551616` (project notes) | any number ≥ 2³²: run 2 crashed on `9223372036854775807` |
| discovery reply of Engine DJ | predicted bytes (report 01) | confirmed byte for byte by run 1 (report 11) |
| events after a metadata write | "re-broadcast plus a database notification" (report 11) | Engine DJ's track save notifies everyone, then the handler notifies the others (report 12, confirmed by run 2) |

