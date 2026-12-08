package library

import (
	"slices"
	"testing"
)

// Behaviour live run 2 established (re/findings/20, PROTOCOL.md §19).

func TestFindTrackID(t *testing.T) {
	const u = "f8dcd4b1-fcc9-48f3-9428-8bd9a5aaafbd"
	for in, want := range map[string]string{
		"1 " + u: "1 " + u, "-1 " + u: "1 " + u, " 1 " + u: "1 " + u, "1 " + u + " ": "1 " + u,
		"x1 " + u: "1 " + u, "1 " + u + "x": "1 " + u, "01 " + u: "1 " + u,
		"28 AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE": "28 AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", // case kept
	} {
		id, err := FindTrackID(in)
		if err != nil || id.String() != want {
			t.Errorf("FindTrackID(%q) = %v, %v; want %s", in, id, err, want)
		}
	}
	for _, bad := range []string{"", "abc", "1", "1  " + u, "1 {" + u + "}"} {
		if _, err := FindTrackID(bad); err == nil {
			t.Errorf("FindTrackID(%q) accepted", bad)
		}
	}
	if _, err := FindTrackID("4294967296 " + u); err != ErrTrackNumberRange {
		t.Errorf("2^32: %v, want ErrTrackNumberRange", err)
	}
}

func TestKeysLikeEngineDJ(t *testing.T) {
	if UnnamedKey.Camelot() != "" || NoKey.Camelot() != "8B" || Key(24).Camelot() != "" {
		t.Error("rendering: NULL is 8B, -1 and 24 are empty")
	}
	mk := func(n int64, k Key) *Track { return &Track{ID: TrackID{Number: n, Database: "u"}, Key: k} }
	tracks := []*Track{mk(1, 0), mk(2, UnnamedKey), mk(3, 24), mk(4, NoKey), mk(5, 3), mk(6, 99)}
	// "-1" matches the stored -1, "" only NULL, "24" and "99" their values.
	if got := idsOf(Select(tracks, Selection{Filters: []Filter{{Column: ColumnKey, Values: []string{"-1"}}}})); !slices.Equal(got, []string{"2 u"}) {
		t.Errorf(`key "-1": %v`, got)
	}
	if got := idsOf(Select(tracks, Selection{Filters: []Filter{{Column: ColumnKey, Values: []string{""}}}})); !slices.Equal(got, []string{"4 u"}) {
		t.Errorf(`key "": %v`, got)
	}
	// Sort: NULL and -1 first, then the rank formula (24 ranks with 8B, 99 with 9A).
	got := idsOf(Select(tracks, Selection{Sorts: []Sort{{Column: ColumnKey}}}))
	if !slices.Equal(got, []string{"2 u", "4 u", "1 u", "3 u", "5 u", "6 u"}) {
		t.Errorf("key order %v", got)
	}
	if keys := Options(tracks, SearchQuery{}).Keys; !slices.Equal(keys, []string{"", "", "8B", "", "9A", ""}) {
		t.Errorf("filter keys %q", keys)
	}
}

func TestBPMFilterNumericText(t *testing.T) {
	b := 120.2
	tracks := []*Track{{ID: TrackID{Number: 1, Database: "u"}, BPM: &b}}
	for v, want := range map[string]int{"120": 1, "120.0": 1, "120.5": 0, "abc": 0} {
		if got := len(Select(tracks, Selection{Filters: []Filter{{Column: ColumnBPM, Values: []string{v}}}})); got != want {
			t.Errorf("BPM %q matched %d", v, got)
		}
	}
}

func TestTieBreakUUIDThenNumber(t *testing.T) {
	tracks := []*Track{
		{ID: TrackID{Number: 1, Database: "f8"}}, {ID: TrackID{Number: 900, Database: "11"}}, {ID: TrackID{Number: 28, Database: "AA"}},
	}
	if got := idsOf(Select(tracks, Selection{})); !slices.Equal(got, []string{"900 11", "28 AA", "1 f8"}) {
		t.Errorf("unsorted order %v", got)
	}
}
