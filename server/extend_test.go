package server

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"

	"google.golang.org/grpc/codes"
)

// extended is a backend using the optional capabilities: it answers
// searches itself, observes loads and serves a virtual track that is not
// part of the collection.
type extended struct {
	*memory.Library
	mu      sync.Mutex
	queries []library.SearchQuery
	callers []library.Caller
	loaded  chan library.TrackID
	answer  []library.TrackID
}

var virtualID = library.TrackID{Number: 9_000_000_000_001, Database: dbID}

func (e *extended) Track(ctx context.Context, id library.TrackID) (*library.Track, error) {
	if id == virtualID {
		return &library.Track{ID: id, Title: "Virtual", Key: library.NoKey, Media: library.Media{Path: "C:/virtual.wav", Size: 4}}, nil
	}
	return e.Library.Track(ctx, id)
}

func (e *extended) PlaylistTracks(ctx context.Context, id string) ([]library.TrackID, error) {
	if id == "77" {
		return []library.TrackID{virtualID, e.answer[0]}, nil
	}
	return e.Library.PlaylistTracks(ctx, id)
}

func (e *extended) SearchTracks(ctx context.Context, q library.SearchQuery) ([]*library.Track, error) {
	e.mu.Lock()
	e.queries = append(e.queries, q)
	if c, ok := library.CallerFrom(ctx); ok {
		e.callers = append(e.callers, c)
	}
	e.mu.Unlock()
	var out []*library.Track
	for _, id := range append([]library.TrackID{virtualID}, e.answer...) {
		t, err := e.Track(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (e *extended) TrackLoading(_ context.Context, id library.TrackID) { e.loaded <- id }

func startExtended(t *testing.T) (*fixture, *extended) {
	var ext *extended
	f := start(t, func(c *Config) {
		ext = &extended{Library: c.Library.(*memory.Library), loaded: make(chan library.TrackID, 4)}
		c.Library = ext
	})
	ext.answer = []library.TrackID{f.ids[3], f.ids[1]}
	return f, ext
}

func searchTitles(t *testing.T, f *fixture, req *enginelibraryv1.SearchTracksRequest) []string {
	t.Helper()
	stream, err := enginelibraryv1.NewEngineLibraryServiceClient(f.c.Conn()).SearchTracks(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			return titles
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, lt := range resp.GetTracks() {
			titles = append(titles, lt.GetMetadata().GetTitle())
		}
	}
}

func TestSearcherAnswersSearchTracks(t *testing.T) {
	f, ext := startExtended(t)
	query := "bpm:120-128 whatever"
	titles := searchTitles(t, f, &enginelibraryv1.SearchTracksRequest{
		Query: &query, PageSize: 2,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_TITLE, enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM},
	})
	if want := []string{"Virtual", "delta", "beta"}; !equalStrings(titles, want) {
		t.Fatalf("titles %q, want %q (backend order, BPM field allowed)", titles, want)
	}
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if len(ext.queries) != 1 || ext.queries[0].Text != query || len(ext.queries[0].Fields) != 2 {
		t.Fatalf("backend saw %+v", ext.queries)
	}
	if len(ext.callers) != 1 || ext.callers[0].Method != "SearchTracks" || ext.callers[0].Peer == "" {
		t.Fatalf("caller %+v", ext.callers)
	}
}

func TestLoadObserverSeesGetTrack(t *testing.T) {
	f, ext := startExtended(t)
	if _, err := f.c.Track(context.Background(), "", f.ids[0].String()); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-ext.loaded:
		if id != f.ids[0] {
			t.Fatalf("loaded %v, want %v", id, f.ids[0])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TrackLoading not called")
	}
}

func TestPlaylistMembersOutsideCollection(t *testing.T) {
	f, _ := startExtended(t)
	got, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "77", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY,
		Sort: []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST, Direction: enginelibraryv1.SortDirection_SORT_DIRECTION_ASC}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !equalStrings(got[0], []string{"Virtual", "delta"}) {
		t.Fatalf("pages %q", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// listing answers lists and filter lists itself and counts the per-row
// calls the server would otherwise make.
type listing struct {
	*memory.Library
	mu                                sync.Mutex
	tracksCalls, trackCalls, artCalls int
}

func (l *listing) Tracks(ctx context.Context) ([]*library.Track, error) {
	l.mu.Lock()
	l.tracksCalls++
	l.mu.Unlock()
	return l.Library.Tracks(ctx)
}

func (l *listing) Track(ctx context.Context, id library.TrackID) (*library.Track, error) {
	l.mu.Lock()
	l.trackCalls++
	l.mu.Unlock()
	return l.Library.Track(ctx, id)
}

func (l *listing) Artwork(ctx context.Context, id string) ([]byte, error) {
	l.mu.Lock()
	l.artCalls++
	l.mu.Unlock()
	return l.Library.Artwork(ctx, id)
}

func (l *listing) ListTracks(_ context.Context, listType library.ListType, id string) ([]*library.Track, error) {
	mk := func(n int64, title string) *library.Track {
		return &library.Track{ID: library.TrackID{Number: n, Database: dbID}, Title: title, Key: library.NoKey, Artwork: []byte("inline-" + title)}
	}
	switch {
	case listType == library.SmartList && id == "smart-x":
		return []*library.Track{mk(700, "smart one")}, nil
	case listType == library.SmartList:
		return nil, library.ErrNotFound
	case id == "" || id == "0":
		return []*library.Track{mk(500, "collection b"), mk(501, "collection a")}, nil
	case id == "42":
		return []*library.Track{mk(602, "third"), mk(600, "first"), mk(602, "third"), mk(601, "second")}, nil
	}
	return nil, nil
}

func (l *listing) SearchFilters(_ context.Context, q library.SearchQuery) (library.FilterOptions, error) {
	return library.FilterOptions{Genres: []string{"from provider: " + q.Text}, Keys: []string{"8A"}}, nil
}

func TestTrackListerAndInlineArtwork(t *testing.T) {
	var l *listing
	f := start(t, func(c *Config) {
		l = &listing{Library: c.Library.(*memory.Library)}
		c.Library = l
	})
	asc := func(field enginelibraryv1.SortField) []*enginelibraryv1.Sort {
		return []*enginelibraryv1.Sort{{Field: field, Direction: enginelibraryv1.SortDirection_SORT_DIRECTION_ASC}}
	}
	for _, tc := range []struct {
		name string
		req  *enginelibraryv1.GetTracksRequest
		want []string
	}{
		{"collection", &enginelibraryv1.GetTracksRequest{PageSize: 25, Sort: asc(enginelibraryv1.SortField_SORT_FIELD_TITLE)}, []string{"collection a", "collection b"}},
		{"playlist order, duplicates dropped", &enginelibraryv1.GetTracksRequest{PlaylistId: "42", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY, Sort: asc(enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST)}, []string{"third", "first", "second"}},
		{"smartlist", &enginelibraryv1.GetTracksRequest{PlaylistId: "smart-x", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_SMART}, []string{"smart one"}},
	} {
		stream, err := f.c.Library.GetTracks(context.Background(), tc.req)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for {
			msg, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			for _, lt := range msg.Tracks {
				got = append(got, lt.Metadata.Title)
				if string(lt.PreviewArtwork) != "inline-"+lt.Metadata.Title {
					t.Errorf("%s: artwork %q", tc.name, lt.PreviewArtwork)
				}
			}
		}
		if !equalStrings(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	_, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "nope", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_SMART})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tracksCalls+l.trackCalls+l.artCalls != 0 {
		t.Errorf("per-row calls: Tracks %d, Track %d, Artwork %d; want none", l.tracksCalls, l.trackCalls, l.artCalls)
	}
}

func TestFilterProvider(t *testing.T) {
	f := start(t, func(c *Config) { c.Library = &listing{Library: c.Library.(*memory.Library)} })
	q := "house"
	resp, err := f.c.Library.GetSearchFilters(context.Background(), &enginelibraryv1.GetSearchFiltersRequest{Query: &q})
	if err != nil {
		t.Fatal(err)
	}
	if g := resp.GetSearchFilters().GetGenres(); len(g) != 1 || g[0].GetValue() != "from provider: house" {
		t.Fatalf("genres %v", g)
	}
}

func TestFixPlayerFilters(t *testing.T) {
	keyFilter := []*enginelibraryv1.SearchFilter{{Field: enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_KEY, Value: []string{"8A"}}}
	req := &enginelibraryv1.GetTracksRequest{PageSize: 25, Filters: keyFilter}
	// Faithful default: Camelot names do not match (Engine DJ compares numbers).
	f := start(t, nil)
	pages, err := collect(t, f, req)
	if err != nil || len(pages) != 0 {
		t.Fatalf("faithful: %q %v", pages, err)
	}
	f = start(t, func(c *Config) { c.Compat.FixPlayerFilters = true })
	pages, err = collect(t, f, req)
	if err != nil || len(pages) != 1 || !equalStrings(pages[0], []string{"Alpha"}) { // key 1 = 8A
		t.Fatalf("fixed: %q %v", pages, err)
	}
	resp, err := f.c.Library.GetSearchFilters(context.Background(), &enginelibraryv1.GetSearchFiltersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range resp.GetSearchFilters().GetBpms() {
		if v.GetValue() == "" {
			t.Fatal("empty BPM entry still listed")
		}
	}
}
