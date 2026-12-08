package library

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// These tests replay requests that were sent to a live Engine DJ 5.1.0 and
// require Select/Search/Options to give the same answers on the same data.
// The data is the operator's own library, so the fixtures live outside
// version control (re/evidence/fixtures, re/evidence/live) and the tests
// skip when they are absent. See re/findings/11-live-enginedj.md.

const (
	fixtureFile = "../re/evidence/fixtures/throwaway-5.1.0.json"
	liveDir     = "../re/evidence/live/enginedj-5.1.0-run1"
)

type fixtureTrack struct {
	ID          int64    `json:"originTrackId"`
	Database    string   `json:"originDatabaseUuid"`
	Title       *string  `json:"title"`
	Artist      *string  `json:"artist"`
	Album       *string  `json:"album"`
	Genre       *string  `json:"genre"`
	Comment     *string  `json:"comment"`
	Label       *string  `json:"label"`
	Filename    *string  `json:"filename"`
	Key         *int     `json:"key"`
	Rating      *int     `json:"rating"`
	Year        *int     `json:"year"`
	Length      *int     `json:"length"`
	BPM         *float64 `json:"bpm"`
	BPMAnalyzed *float64 `json:"bpmAnalyzed"`
	DateAdded   *int64   `json:"dateAdded"`
}

type fixture struct {
	Database string         `json:"database"`
	Tracks   []fixtureTrack `json:"tracks"`
	Entities []struct {
		ID      int64  `json:"id"`
		ListID  int64  `json:"listId"`
		TrackID int64  `json:"trackId"`
		NextID  *int64 `json:"nextEntityId"`
	} `json:"entities"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func num(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// state names the database state at capture time: S0 before any PutEvents,
// S1 after track 3 was re-analysed, S2 after track 5 too.
type state int

const (
	s0 state = iota
	s1
	s2
)

func loadTracks(t *testing.T, st state) ([]*Track, *fixture) {
	t.Helper()
	raw, err := os.ReadFile(fixtureFile)
	if err != nil {
		t.Skipf("fixture not present (%v); see re/tools/export_fixture.py", err)
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	// The fixture is the final (S2) state; undo the session's PutEvents.
	undo := map[int64]struct {
		bpm float64
		key int
	}{}
	if st < s1 {
		undo[3] = struct {
			bpm float64
			key int
		}{127.0, 13}
	}
	if st < s2 {
		undo[5] = struct {
			bpm float64
			key int
		}{124.00000000000001, 7}
	}
	var tracks []*Track
	for _, ft := range fx.Tracks {
		tr := &Track{
			ID:    TrackID{Number: ft.ID, Database: ft.Database},
			Title: str(ft.Title), Artist: str(ft.Artist), Album: str(ft.Album), Genre: str(ft.Genre),
			Comment: str(ft.Comment), Label: str(ft.Label), Filename: str(ft.Filename),
			Key: NoKey, Rating: num(ft.Rating), Year: num(ft.Year), Length: num(ft.Length),
		}
		if ft.Key != nil {
			tr.Key = Key(*ft.Key)
		}
		switch {
		case ft.BPMAnalyzed != nil:
			tr.BPM = ft.BPMAnalyzed
		case ft.BPM != nil:
			tr.BPM = ft.BPM
		}
		if ft.DateAdded != nil {
			tr.DateAdded = time.Unix(*ft.DateAdded, 0)
		}
		if u, ok := undo[ft.ID]; ok {
			b := u.bpm
			tr.BPM, tr.Key = &b, Key(u.key)
		}
		tracks = append(tracks, tr)
	}
	return tracks, &fx
}

// liveIDs reads a streamed answer printed by `eaas call` (one JSON object
// per message) and returns the track ids in order.
func liveIDs(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(liveDir, name))
	if err != nil {
		t.Skipf("live capture missing: %v", err)
	}
	var ids []string
	dec := json.NewDecoder(bytesReader(raw))
	for dec.More() {
		var msg struct {
			Tracks []struct {
				Metadata struct{ ID string } `json:"metadata"`
			} `json:"tracks"`
		}
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, tr := range msg.Tracks {
			ids = append(ids, tr.Metadata.ID)
		}
	}
	return ids
}

func idsOf(tracks []*Track) []string {
	out := make([]string, len(tracks))
	for i, t := range tracks {
		out[i] = t.ID.String()
	}
	return out
}

func requireSame(t *testing.T, what string, want, got []string) {
	t.Helper()
	if !slices.Equal(want, got) {
		t.Errorf("%s: Engine DJ returned %d ids, we return %d\n engine dj: %v\n ours:      %v", what, len(want), len(got), want, got)
	}
}

func TestConformanceGetTracks(t *testing.T) {
	tracks, fx := loadTracks(t, s0)
	requireSame(t, "collection by date added",
		liveIDs(t, "tracks-collection.out"),
		idsOf(Select(tracks, Selection{Sorts: []Sort{{Column: ColumnDateAdded}}})))

	final, _ := loadTracks(t, s2)
	requireSame(t, "collection filtered to House|Techno sorted by title",
		liveIDs(t, "collection-filter.out"),
		idsOf(Select(final, Selection{
			Filters: []Filter{{Column: ColumnGenre, Values: []string{"House", "Techno"}}},
			Sorts:   []Sort{{Column: ColumnTitle}},
		})))

	// Playlist 129 in playlist order: members follow the nextEntityId chain.
	byID := map[int64]*Track{}
	for _, tr := range final {
		byID[tr.ID.Number] = tr
	}
	next := map[int64]int64{}
	pointed := map[int64]bool{}
	entityTrack := map[int64]int64{}
	var entityIDs []int64
	for _, e := range fx.Entities {
		if e.ListID != 129 {
			continue
		}
		entityIDs = append(entityIDs, e.ID)
		entityTrack[e.ID] = e.TrackID
		if e.NextID != nil && *e.NextID != 0 {
			next[e.ID] = *e.NextID
			pointed[*e.NextID] = true
		}
	}
	order := map[TrackID]int{}
	var members []*Track
	for _, id := range entityIDs {
		if pointed[id] {
			continue
		}
		for pos, cur := 0, id; cur != 0; pos, cur = pos+1, next[cur] {
			tr := byID[entityTrack[cur]]
			order[tr.ID] = pos
			members = append(members, tr)
		}
	}
	requireSame(t, "playlist 129 in playlist order",
		liveIDs(t, "playlist-129.out"),
		idsOf(Select(members, Selection{Sorts: []Sort{{Column: ColumnPlaylistOrder}}, Order: order})))
}

func TestConformanceSearch(t *testing.T) {
	tracks, _ := loadTracks(t, s1)
	for _, tc := range []struct {
		capture string
		query   SearchQuery
	}{
		{"search2-title-weeknd.out", SearchQuery{Text: "weeknd", Fields: []Column{ColumnTitle}}},
		{"search2-artist-weeknd.out", SearchQuery{Text: "weeknd", Fields: []Column{ColumnArtist}}},
		{"search2-case.out", SearchQuery{Text: "WEEKND", Fields: []Column{ColumnArtist}}},
		{"search2-accent.out", SearchQuery{Text: "cafe", Fields: []Column{ColumnTitle}}},
		{"search2-multi-two-words.out", SearchQuery{Text: "house work", Fields: []Column{ColumnTitle, ColumnArtist}}},
		{"search2-key-field.out", SearchQuery{Text: "8A", Fields: []Column{ColumnKey}}},
		{"search2-year-field.out", SearchQuery{Text: "2019", Fields: []Column{ColumnYear}}},
		{"search2-filter-genre.out", SearchQuery{Fields: []Column{ColumnTitle}, Filters: []Filter{{Column: ColumnGenre, Values: []string{"House"}}}}},
		{"search2-empty-query.out", SearchQuery{Fields: []Column{ColumnTitle}}},
		{"search2-sort-bpm-desc.out", SearchQuery{Text: "a", Fields: []Column{ColumnTitle}, Sorts: []Sort{{Column: ColumnBPM, Descending: true}}}},
	} {
		requireSame(t, tc.capture, liveIDs(t, tc.capture), idsOf(Search(tracks, tc.query)))
	}
}

func TestConformanceSearchFilters(t *testing.T) {
	for _, tc := range []struct {
		capture string
		st      state
		query   SearchQuery
	}{
		{"filters.out", s0, SearchQuery{}},
		{"filters2.out", s1, SearchQuery{}},
	} {
		tracks, _ := loadTracks(t, tc.st)
		raw, err := os.ReadFile(filepath.Join(liveDir, tc.capture))
		if err != nil {
			t.Skip(err)
		}
		var live struct {
			SearchFilters map[string][]struct {
				Value string `json:"value"`
			} `json:"searchFilters"`
		}
		if err := json.Unmarshal(raw, &live); err != nil {
			t.Fatal(err)
		}
		values := func(name string) []string {
			out := []string{}
			for _, v := range live.SearchFilters[name] {
				out = append(out, v.Value)
			}
			return out
		}
		got := Options(tracks, tc.query)
		requireSame(t, tc.capture+" genres", values("genres"), got.Genres)
		requireSame(t, tc.capture+" artists", values("artists"), got.Artists)
		requireSame(t, tc.capture+" albums", values("albums"), got.Albums)
		requireSame(t, tc.capture+" bpms", values("bpms"), got.BPMs)
		requireSame(t, tc.capture+" keys", values("keys"), got.Keys)
	}
}
