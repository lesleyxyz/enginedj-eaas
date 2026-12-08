package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"enginedj-eaas/library"
)

func TestRuleEvaluation(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.Local)
	track := &library.Track{
		Title: "Deep House Groove", Artist: "DJ Ñandú", Album: "Night", Genre: "Deep House", Comment: "", Label: "Label",
		BPM: ptr(124.6), Key: 1, Year: 2019, Rating: 60, DateAdded: time.Date(2026, 10, 20, 15, 0, 0, 0, time.Local),
	}
	unknown := &library.Track{Title: "Bare", Key: library.NoKey}

	for _, tc := range []struct {
		rule               Rule
		onTrack, onUnknown bool
	}{
		{Rule{FieldTitle, OpContains, "HOUSE", ""}, true, false},
		{Rule{FieldTitle, OpIs, "deep house groove", ""}, true, false},
		{Rule{FieldTitle, OpIsNot, "Bare", ""}, true, false},
		{Rule{FieldArtist, OpContains, "ñandú", ""}, true, false},
		{Rule{FieldAlbum, OpIs, "night", ""}, true, false},
		{Rule{FieldGenre, OpContains, "deep", ""}, true, false},
		{Rule{FieldComment, OpIs, "", ""}, true, true},
		{Rule{FieldLabel, OpIsNot, "", ""}, true, false},

		// bpm is the rounded tempo players show (124.6 -> 125).
		{Rule{FieldBPM, OpIs, "125", ""}, true, false},
		{Rule{FieldBPM, OpIsNot, "125", ""}, false, true},
		{Rule{FieldBPM, OpLess, "125", ""}, false, false},
		{Rule{FieldBPM, OpGreater, "124", ""}, true, false},
		{Rule{FieldBPM, OpBetween, "120", "125"}, true, false},
		{Rule{FieldYear, OpBetween, "2010", "2019"}, true, false},
		{Rule{FieldYear, OpLess, "2000", ""}, false, false}, // an unknown year matches nothing but is_not
		{Rule{FieldYear, OpIsNot, "2019", ""}, false, true},
		{Rule{FieldRating, OpGreater, "40", ""}, true, false},
		{Rule{FieldRating, OpIs, "0", ""}, false, true},

		{Rule{FieldKey, OpIs, "8A", ""}, true, false},
		{Rule{FieldKey, OpIs, "Am", ""}, true, false},
		{Rule{FieldKey, OpIsNot, "1m", ""}, false, true},
		{Rule{FieldKey, OpIs, "", ""}, false, true}, // "" = unknown key

		{Rule{FieldDateAdded, OpInLastDays, "7", ""}, true, false},
		{Rule{FieldDateAdded, OpInLastDays, "3", ""}, false, false},
		{Rule{FieldDateAdded, OpIs, "2026-10-20", ""}, true, false},
		{Rule{FieldDateAdded, OpIsNot, "2026-10-20", ""}, false, true},
		{Rule{FieldDateAdded, OpLess, "2026-10-21", ""}, true, false},
		{Rule{FieldDateAdded, OpGreater, "2026-10-19", ""}, true, false},
		{Rule{FieldDateAdded, OpGreater, "2026-10-20", ""}, false, false},
		{Rule{FieldDateAdded, OpBetween, "2026-10-01", "2026-10-20"}, true, false},
	} {
		match, err := Rules{Rules: []Rule{tc.rule}}.compile(now)
		if err != nil {
			t.Errorf("%+v: %v", tc.rule, err)
			continue
		}
		if got := match(track); got != tc.onTrack {
			t.Errorf("%+v on the track = %v, want %v", tc.rule, got, tc.onTrack)
		}
		if got := match(unknown); got != tc.onUnknown {
			t.Errorf("%+v on a bare track = %v, want %v", tc.rule, got, tc.onUnknown)
		}
	}
}

func TestRuleCombination(t *testing.T) {
	house := Rule{FieldGenre, OpIs, "house", ""}
	fast := Rule{FieldBPM, OpGreater, "130", ""}
	tracks := map[string]*library.Track{
		"slow house": {Genre: "House", BPM: ptr(122.0)},
		"fast house": {Genre: "House", BPM: ptr(132.0)},
		"fast other": {Genre: "Techno", BPM: ptr(135.0)},
		"neither":    {Genre: "Ambient"},
	}
	for _, tc := range []struct {
		match Match
		want  map[string]bool
	}{
		{"", map[string]bool{"fast house": true}},
		{MatchAll, map[string]bool{"fast house": true}},
		{MatchAny, map[string]bool{"slow house": true, "fast house": true, "fast other": true}},
	} {
		fn, err := Rules{Match: tc.match, Rules: []Rule{house, fast}}.compile(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for name, tr := range tracks {
			if got := fn(tr); got != tc.want[name] {
				t.Errorf("match %q on %s = %v", tc.match, name, got)
			}
		}
	}
}

func TestRuleValidation(t *testing.T) {
	for _, r := range []Rules{
		{},
		{Match: "some", Rules: []Rule{{FieldTitle, OpIs, "x", ""}}},
		{Rules: []Rule{{"mood", OpIs, "x", ""}}},
		{Rules: []Rule{{FieldTitle, OpLess, "x", ""}}},
		{Rules: []Rule{{FieldBPM, OpContains, "1", ""}}},
		{Rules: []Rule{{FieldBPM, OpIs, "fast", ""}}},
		{Rules: []Rule{{FieldBPM, OpBetween, "120", ""}}},
		{Rules: []Rule{{FieldKey, OpIs, "H minor", ""}}},
		{Rules: []Rule{{FieldKey, OpLess, "8A", ""}}},
		{Rules: []Rule{{FieldDateAdded, OpInLastDays, "-1", ""}}},
		{Rules: []Rule{{FieldDateAdded, OpIs, "20/10/2026", ""}}},
		{Rules: []Rule{{FieldDateAdded, OpBetween, "2026-10-01", "soon"}}},
		{Rules: []Rule{{FieldDateAdded, OpContains, "2026", ""}}},
	} {
		if err := r.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", r, err)
		}
	}
}

func TestRulesJSON(t *testing.T) {
	var r Rules
	err := json.Unmarshal([]byte(`{"match": "any", "rules": [
		{"field": "bpm", "op": "between", "value": 120, "to": 126.5},
		{"field": "genre", "op": "contains", "value": "house"},
		{"field": "date_added", "op": "in_last_days", "value": "30"}]}`), &r)
	if err != nil {
		t.Fatal(err)
	}
	want := Rules{Match: MatchAny, Rules: []Rule{
		{FieldBPM, OpBetween, "120", "126.5"}, {FieldGenre, OpContains, "house", ""}, {FieldDateAdded, OpInLastDays, "30", ""}}}
	if len(r.Rules) != 3 || r.Match != want.Match || r.Rules[0] != want.Rules[0] || r.Rules[1] != want.Rules[1] || r.Rules[2] != want.Rules[2] {
		t.Errorf("decoded %+v", r)
	}
	if err := r.Validate(); err != nil {
		t.Error(err)
	}
	if err := json.Unmarshal([]byte(`{"rules": [{"field": "bpm", "op": "is", "value": [1]}]}`), &r); err == nil {
		t.Error("an array value was accepted")
	}
	// The stored form round-trips.
	encoded, err := encodeRules(Rules{Rules: want.Rules})
	if err != nil {
		t.Fatal(err)
	}
	var back Rules
	if err := json.Unmarshal([]byte(encoded), &back); err != nil || back.Match != MatchAll || len(back.Rules) != 3 || back.Rules[0] != want.Rules[0] {
		t.Errorf("round trip: %s -> %+v, %v", encoded, back, err)
	}
}

// A very large in_last_days ("since forever") matches every dated track:
// going back that far must not overflow into the future.
func TestRuleInLastDaysHugeValue(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.Local)
	old := &library.Track{DateAdded: time.Date(1999, 1, 1, 0, 0, 0, 0, time.Local)}
	for _, days := range []string{"1000000", "1000000000000000", "999999999999999999", "9223372036854775807"} {
		match, err := Rules{Rules: []Rule{{FieldDateAdded, OpInLastDays, Value(days), ""}}}.compile(now)
		if err != nil {
			t.Errorf("%s days: %v", days, err)
			continue
		}
		if !match(old) {
			t.Errorf("in the last %s days does not match a track added in 1999", days)
		}
	}
}
