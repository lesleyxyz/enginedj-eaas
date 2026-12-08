// Package library defines the data an EAAS server publishes and the
// interfaces storage backends implement.
//
// A backend only supplies data — the playlist tree, tracks, performance data,
// artwork and media. Engine DJ's query semantics (sorting, filters, search,
// paging) live in this package (see Query, Search) so that every backend
// answers exactly like Engine DJ 5.1.0 does.
package library

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TrackID identifies a track the way Engine DJ does: the track's number in
// its origin database plus that database's UUID, written "<n> <uuid>".
type TrackID struct {
	Number   int64
	Database string // UUID as the origin database stores it (normally lower case; compared exactly)
}

func (id TrackID) String() string { return fmt.Sprintf("%d %s", id.Number, id.Database) }

var trackIDPattern = regexp.MustCompile(`^([0-9]+) ([a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12})$`)

// ParseTrackID parses "<n> <uuid>" with the pattern Engine DJ's GetTrack
// uses; anything else is a "Track id error".
func ParseTrackID(s string) (TrackID, error) {
	m := trackIDPattern.FindStringSubmatch(s)
	if m == nil {
		return TrackID{}, fmt.Errorf("library: malformed track id %q", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return TrackID{}, fmt.Errorf("library: malformed track id %q", s)
	}
	return TrackID{Number: n, Database: strings.ToLower(m[2])}, nil
}

var trackIDSearch = regexp.MustCompile(`([0-9]+) ([a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12})`)

// ErrTrackNumberRange reports a track id whose number does not fit Engine
// DJ's 32-bit parser. Engine DJ 5.1.0 crashes on such ids (std::stoul throws
// out_of_range outside any handler); servers answer "Could not locate track".
var ErrTrackNumberRange = errors.New("library: track number out of range")

// FindTrackID extracts a track id the way Engine DJ 5.1.0's GetTrack and
// PutEvents do (live run 2): the first "<n> <uuid>" anywhere in s (a regex
// search, so "-1 <uuid>" names track 1 and text around the id is ignored),
// leading zeros allowed, the uuid kept exactly as written (lookups are
// case-sensitive). Numbers beyond 2^32-1 give ErrTrackNumberRange; text
// without such an id is malformed.
func FindTrackID(s string) (TrackID, error) {
	m := trackIDSearch.FindStringSubmatch(s)
	if m == nil {
		return TrackID{}, fmt.Errorf("library: malformed track id %q", s)
	}
	n, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil {
		return TrackID{}, ErrTrackNumberRange
	}
	return TrackID{Number: int64(n), Database: m[2]}, nil
}

// Key is Engine's musical key index (0 = C major/8B, 1 = A minor/8A, …,
// 23 = D minor/7A, following the Camelot wheel), or NoKey.
type Key int

// NoKey marks an unknown key (NULL in the database).
const NoKey Key = -1

// UnnamedKey is a key that is set but names no key: the -1 Engine DJ stores
// when a player writes key "-1". Unlike NoKey (NULL, sent as "8B") it is
// sent as "", like every other value outside 0..23.
const UnnamedKey Key = -2

var camelot = [24]string{"8B", "8A", "9B", "9A", "10B", "10A", "11B", "11A", "12B", "12A", "1B", "1A",
	"2B", "2A", "3B", "3A", "4B", "4A", "5B", "5A", "6B", "6A", "7B", "7A"}

// Camelot returns the Camelot name Engine DJ sends in TrackMetadata.key:
// NoKey renders as "8B" (Engine DJ maps NULL to index 0), out-of-range as "".
func (k Key) Camelot() string {
	switch {
	case k == NoKey:
		return camelot[0]
	case k < 0 || int(k) >= len(camelot):
		return ""
	default:
		return camelot[k]
	}
}

// KeyFromCamelot parses a Camelot name ("8A", case-insensitive).
func KeyFromCamelot(s string) (Key, bool) {
	for i, name := range camelot {
		if strings.EqualFold(name, s) {
			return Key(i), true
		}
	}
	return NoKey, false
}

// CamelotOrder is the sort rank Engine DJ uses for keys (1A, 1B, 2A … 12B):
// CASE key WHEN -1 THEN NULL ELSE (key + 15 - 2 *(key % 2)) % 24 END. It
// is -1 for NoKey and UnnamedKey (NULL, sorted first); stored values outside
// 0..23 get the formula's rank like Engine DJ's SQL (24 ranks with 8B).
func (k Key) CamelotOrder() int {
	r, ok := k.camelotRank()
	if !ok {
		return -1
	}
	return r
}

func (k Key) camelotRank() (int, bool) {
	if k == NoKey || k == UnnamedKey {
		return 0, false
	}
	return (int(k) + 15 - 2*(int(k)%2)) % 24, true
}

// stored is the key number a database holds (UnnamedKey is -1).
func (k Key) stored() int {
	if k == UnnamedKey {
		return -1
	}
	return int(k)
}

// Track is one entry of the collection with its metadata. Empty strings
// stand for NULL database values.
type Track struct {
	ID       TrackID
	Title    string
	Artist   string
	Album    string
	Genre    string
	Comment  string
	Label    string
	Composer string
	Remixer  string
	Filename string // file name only, searchable via SEARCH_QUERY_FIELD_FILENAME
	Key      Key
	Rating   int // 0-100, 20 per star
	Year     int
	Length   int // seconds
	// BPM is the analysed tempo (Engine: COALESCE(bpmAnalyzed, bpm)); nil when unknown.
	BPM       *float64
	DateAdded time.Time // zero when unknown
	// ArtworkID is an opaque handle for Library.Artwork; empty when there is none.
	ArtworkID string
	// Artwork optionally carries the list preview artwork inline (a small
	// JPEG or PNG, ideally at most 256 px). When set, the server sends it
	// instead of calling Library.Artwork for every listed track.
	Artwork []byte
	// Media locates the audio file; see Media.
	Media Media
}

// RoundedBPM is the integer tempo Engine DJ shows, sorts and filters by:
// CAST(bpm + 0.5 AS int).
func (t *Track) RoundedBPM() (int, bool) {
	if t.BPM == nil {
		return 0, false
	}
	return int(*t.BPM + 0.5), true
}

// Media locates a track's audio for GetTrack and the HTTP file server.
type Media struct {
	// Path is the absolute path announced in TrackBlobUrl ("<" + Path + ">")
	// and requested back by players under /download/. Engine DJ uses forward
	// slashes ("C:/Users/…/track.mp3").
	Path string
	// Size is the file size in bytes (TrackBlobUrl.file_size, a uint32).
	Size int64
}

// ListType distinguishes plain playlists from smartlists.
type ListType int

const (
	PlayList  ListType = 1
	SmartList ListType = 2
)

// Playlist is a node of the playlist tree.
type Playlist struct {
	// ID is a decimal playlist number for plain playlists or the smartlist UUID.
	ID       string
	Title    string
	Type     ListType
	Children []*Playlist
}

// PerformanceData is a track's analysis and DJ annotations, kept in
// Engine's database blob formats (see package perfdata).
type PerformanceData struct {
	BeatGrid            []byte // qCompress beat data
	OverviewWaveform    []byte // qCompress overview waveform
	OverviewWaveformRGB []byte // optional
	QuickCues           []byte // qCompress quick cues (8 slots + main cue)
	Loops               []byte // raw loops blob (8 slots)
	ActiveOnLoadLoops   int64  // bit mask of loops active on load (Engine column activeOnLoadLoops)
	BPM                 *float64
	InitialImportSource int // enginelibrary.v1.InitialImportSource
	// HasInitialImportSource sends InitialImportSource even when it is 0
	// (UNSPECIFIED): Engine DJ sends the field whenever the column
	// thirdPartySourceId is set, also for values it cannot name.
	HasInitialImportSource bool
}
