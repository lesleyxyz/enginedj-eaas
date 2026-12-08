package library

import (
	"context"
	"errors"
	"io"
	"time"
)

// Errors backends return; the server maps them to Engine DJ's statuses.
var (
	ErrNotFound  = errors.New("library: not found")
	ErrForbidden = errors.New("library: forbidden")
)

// Info identifies a library.
type Info struct {
	// ID is the database UUID (Engine: Information.uuid, lowercase). It is the
	// second half of every TrackID and the only non-empty library_id a server
	// accepts.
	ID string
	// Name is a display name; announcements use the host name instead.
	Name string
}

// Library is the read side every backend implements. Methods must be safe
// for concurrent use; results must reflect current data (players re-query
// after events instead of caching).
type Library interface {
	Info(ctx context.Context) (Info, error)

	// Playlists returns the playlist tree in display order: plain playlists
	// and smartlists interleaved as the user arranged them.
	Playlists(ctx context.Context) ([]*Playlist, error)

	// Tracks returns every track of the collection (no artwork bytes).
	Tracks(ctx context.Context) ([]*Track, error)

	// PlaylistTracks returns the tracks of a plain playlist in playlist
	// order, followed by the tracks of its child playlists. Engine DJ itself
	// lists a list's own entries (live run 2); a folder shows its
	// descendants' tracks there only because Engine DJ's editor also stores
	// them as entries of the ancestors, so including descendants is a sound
	// choice for other hosts. Unknown ids return an empty slice: Engine DJ
	// answers them with an empty, successful stream.
	PlaylistTracks(ctx context.Context, playlistID string) ([]TrackID, error)

	// SmartlistTracks returns the tracks matching a smartlist's rules, or
	// ErrNotFound for an unknown smartlist.
	SmartlistTracks(ctx context.Context, smartlistID string) ([]TrackID, error)

	// Track returns one track or ErrNotFound.
	Track(ctx context.Context, id TrackID) (*Track, error)

	// PerformanceData returns a track's analysis/annotations; nil, nil when
	// the track has none.
	PerformanceData(ctx context.Context, id TrackID) (*PerformanceData, error)

	// Artwork returns preview artwork bytes (PNG or JPEG) for Track.ArtworkID.
	Artwork(ctx context.Context, artworkID string) ([]byte, error)

	// OpenMedia opens the audio file announced as Media.Path. Paths that are
	// not media of this library must fail with ErrForbidden (HTTP 403),
	// missing or empty files with ErrNotFound (HTTP 404).
	OpenMedia(ctx context.Context, path string) (MediaFile, error)
}

// MediaFile is an opened audio file served over HTTP.
type MediaFile interface {
	io.ReadSeekCloser
	Size() int64
	ModTime() time.Time
}

// Writer is implemented by backends that persist what players send back
// with PutEvents (analysis results, cues, loops).
type Writer interface {
	// UpdateTrackAnalysis stores an analysed tempo and/or key. Engine DJ
	// applies only these two TrackMetadata fields.
	UpdateTrackAnalysis(ctx context.Context, id TrackID, update AnalysisUpdate) error

	// UpdatePerformanceData stores performance data with Engine DJ's
	// replacement rules (see PerformanceUpdate).
	UpdatePerformanceData(ctx context.Context, id TrackID, update PerformanceUpdate) error
}

// AnalysisUpdate carries the TrackMetadata fields PutEvents applies.
type AnalysisUpdate struct {
	BPM *float64 // applied when > 0
	Key *Key     // applied when present
}

// PerformanceUpdate carries a TrackPerformanceData event in blob form.
// Engine DJ replaces the beat grid and overview only when both are present,
// the RGB overview when present, and always rewrites quick cues (with the
// main cue), loops and the active-on-load mask.
type PerformanceUpdate struct {
	BeatGrid            []byte
	OverviewWaveform    []byte
	OverviewWaveformRGB []byte
	QuickCues           []byte
	Loops               []byte
	ActiveOnLoadLoops   int64
}

// ChangeKind classifies backend changes.
type ChangeKind int

const (
	// HierarchyChanged: playlists were added, removed, renamed or moved.
	HierarchyChanged ChangeKind = iota + 1
	// ContentChanged: the members of PlaylistIDs changed (empty = all lists).
	ContentChanged
	// TracksChanged: metadata of TrackIDs changed.
	TracksChanged
	// PerformanceDataChanged: performance data of TrackIDs changed.
	PerformanceDataChanged
)

// Change describes a modification a server should push to players.
type Change struct {
	Kind        ChangeKind
	PlaylistIDs []string
	TrackIDs    []TrackID
	// Origin is the device id whose PutEvents caused the change ("" for
	// local edits); players are not sent their own track changes back.
	Origin string
}

// Watcher is implemented by backends that report their own changes.
type Watcher interface {
	// Watch delivers changes until ctx ends; the channel is then closed.
	Watch(ctx context.Context) <-chan Change
}
