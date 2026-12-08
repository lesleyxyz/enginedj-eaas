package library

import "context"

// Searcher is an optional capability of a Library: a backend that
// implements it answers the players' SearchTracks calls itself instead of the
// built-in Engine DJ search over Tracks. It receives exactly what the DJ
// typed (q.Text) plus the fields, filters and sort the player asked for, and
// may interpret it freely: a query language, an external catalogue, tracks
// created on the fly. Results are returned in display order (the server does
// not re-sort them) as full tracks, so no per-row lookups are needed (set
// Track.Artwork to skip Artwork calls too). A result the DJ loads is then
// fetched by id, so it must resolve through Track and OpenMedia.
type Searcher interface {
	SearchTracks(ctx context.Context, q SearchQuery) ([]*Track, error)
}

// TrackLister is an optional capability of a Library: list contents
// returned as full tracks in one call. With it the server neither loads
// Tracks for every GetTracks call nor resolves playlist ids one by one with
// Track, which suits backends that query their own storage per list.
type TrackLister interface {
	// ListTracks returns, in list order, the tracks of the collection
	// (listType PlayList with id "" or "0"), of a plain playlist (its own
	// tracks followed by its descendants', as PlaylistTracks) or of a
	// smartlist (listType SmartList). An unknown playlist is empty; an
	// unknown smartlist is ErrNotFound. Duplicates are dropped by the server.
	ListTracks(ctx context.Context, listType ListType, id string) ([]*Track, error)
}

// FilterProvider is an optional capability of a Library: it answers
// GetSearchFilters — the genre, artist, album, BPM and key lists players
// offer next to a search — instead of the built-in computation over Tracks.
// Pair it with Searcher so the lists agree with your search results.
type FilterProvider interface {
	SearchFilters(ctx context.Context, q SearchQuery) (FilterOptions, error)
}

// LoadObserver is an optional capability of a Library: TrackLoading is
// called after a player successfully asked for a track's audio (GetTrack),
// which players do when a track is loaded onto a deck. It runs in its own
// goroutine with a context that outlives the request; keep it quick.
type LoadObserver interface {
	TrackLoading(ctx context.Context, id TrackID)
}

// Caller describes the player request being served. The server attaches it
// to the context of every Library call it makes on a player's behalf.
type Caller struct {
	Peer   string // player address, "ip:port"
	Method string // gRPC method, e.g. "SearchTracks", or "HTTP" for downloads
}

type callerKey struct{}

// WithCaller returns ctx carrying c.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the player request a Library call is made for, if any.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// TrackQuerier is an optional capability of a Library: it answers GetTracks
// completely — which list, the filters and the sort order — and returns the
// tracks in display order. The server pages the result as it is (no
// re-sorting, no tie-breaker), so a backend that evaluates Engine DJ's own
// SQL against its database reproduces Engine DJ's order exactly, including
// the order of tracks whose sort keys are equal. An error ends the call with
// ABORTED "Unable to read tracks".
type TrackQuerier interface {
	QueryTracks(ctx context.Context, q ListQuery) ([]*Track, error)
}

// ListQuery is a GetTracks request after the server has interpreted the
// list id the way Engine DJ does.
type ListQuery struct {
	// Type is PlayList or SmartList. A PlayList with ID "" is the collection.
	Type ListType
	// ID is the playlist number in decimal (already reduced to Engine DJ's
	// 32-bit list id) or the smartlist id exactly as requested.
	ID      string
	Filters []Filter
	Sorts   []Sort
}

// MediaStater is an optional capability of a Library: GetTrack asks it
// whether a track's media exists and how large it is, instead of opening the
// file with OpenMedia. Engine DJ only checks that the path exists, so a track
// whose file is empty is loadable (file_size 0) while its download then fails
// with 404; with this capability a backend can reproduce that. ErrNotFound
// (or any error) answers "Could not locate track".
type MediaStater interface {
	StatMedia(ctx context.Context, path string) (size int64, err error)
}
