package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"enginedj-eaas/library"
)

// withTracks opens a store holding tracks titled after names (WAV files
// without tags) and returns their ids in order.
func withTracks(t *testing.T, names ...string) (*Store, []library.TrackID) {
	t.Helper()
	s := openStore(t, Options{})
	dir := t.TempDir()
	var ids []library.TrackID
	for _, name := range names {
		ids = append(ids, importFile(t, s, writeFile(t, dir, name+".wav", wavFile(10))).ID)
	}
	return s, ids
}

func mustCreate(t *testing.T, s *Store, parent, title string) string {
	t.Helper()
	id, err := s.CreatePlaylist(context.Background(), parent, title)
	if err != nil {
		t.Fatalf("CreatePlaylist(%q, %q): %v", parent, title, err)
	}
	return id
}

func TestCreateAndNestPlaylists(t *testing.T) {
	ctx := context.Background()
	s, _ := withTracks(t)
	a := mustCreate(t, s, "", "A")
	b := mustCreate(t, s, "", "B")
	a1 := mustCreate(t, s, a, "A1")
	mustCreate(t, s, a1, "A1x")
	mustCreate(t, s, a, "A2")
	smart, err := s.CreateSmartlist(ctx, a, "Smart", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, "", "C")
	if got := tree(t, s); got != "A[A1[A1x[]] A2[] Smart*] B[] C[]" {
		t.Errorf("tree = %q", got)
	}
	if n, err := strconv.Atoi(b); err != nil || n <= 0 {
		t.Errorf("playlist id %q is not a positive number", b)
	}
	if !uuidPattern.MatchString(smart) {
		t.Errorf("smartlist id %q is not a UUID", smart)
	}
	lists, _ := s.Playlists(ctx)
	if lists[0].Type != library.PlayList || lists[0].Children[2].Type != library.SmartList || lists[0].Children[2].ID != smart {
		t.Errorf("types/ids: %+v", lists[0].Children)
	}

	for _, tc := range []struct {
		parent, title string
		want          error
	}{
		{"", "", ErrInvalid},
		{"", "   ", ErrInvalid},
		{"999", "X", library.ErrNotFound},
		{"not-a-list", "X", library.ErrNotFound},
		{smart, "X", ErrInvalid}, // smartlists hold no lists
	} {
		if _, err := s.CreatePlaylist(ctx, tc.parent, tc.title); !errors.Is(err, tc.want) {
			t.Errorf("CreatePlaylist(%q, %q): %v, want %v", tc.parent, tc.title, err, tc.want)
		}
	}
	if _, err := s.CreateSmartlist(ctx, smart, "X", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "x"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("smartlist under a smartlist: %v", err)
	}
}

func TestRenamePlaylist(t *testing.T) {
	ctx := context.Background()
	s, _ := withTracks(t)
	p := mustCreate(t, s, "", "Old")
	smart, _ := s.CreateSmartlist(ctx, "", "Smart", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "x"}}})
	if err := s.RenamePlaylist(ctx, p, "  New  "); err != nil {
		t.Fatal(err)
	}
	if err := s.RenamePlaylist(ctx, smart, "Smarter"); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, s); got != "New[] Smarter*" {
		t.Errorf("tree = %q", got)
	}
	if err := s.RenamePlaylist(ctx, "999", "X"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if err := s.RenamePlaylist(ctx, p, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty title: %v", err)
	}
}

func TestMovePlaylist(t *testing.T) {
	ctx := context.Background()
	s, _ := withTracks(t)
	a := mustCreate(t, s, "", "A")
	b := mustCreate(t, s, "", "B")
	c := mustCreate(t, s, "", "C")
	a1 := mustCreate(t, s, a, "A1")
	a2 := mustCreate(t, s, a, "A2")
	smart, _ := s.CreateSmartlist(ctx, "", "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "x"}}})

	steps := []struct {
		id, parent, before string
		want               string
	}{
		{c, "", a, "C[] A[A1[] A2[]] B[] S*"},     // to the front
		{a2, a, a1, "C[] A[A2[] A1[]] B[] S*"},    // reorder children
		{b, a, "", "C[] A[A2[] A1[] B[]] S*"},     // into another list, at the end
		{smart, a, a1, "C[] A[A2[] S* A1[] B[]]"}, // smartlists move too
		{a1, "", "", "C[] A[A2[] S* B[]] A1[]"},   // back to the root
		{a2, a, a2, "C[] A[A2[] S* B[]] A1[]"},    // before itself: stays
		{b, a, smart, "C[] A[A2[] B[] S*] A1[]"},  // before a sibling
		{a, a1, "", "C[] A1[A[A2[] B[] S*]]"},     // a whole subtree
	}
	for _, step := range steps {
		if err := s.MovePlaylist(ctx, step.id, step.parent, step.before); err != nil {
			t.Fatalf("move %s under %q before %q: %v", step.id, step.parent, step.before, err)
		}
		if got := tree(t, s); got != step.want {
			t.Fatalf("after moving %s: %q, want %q", step.id, got, step.want)
		}
	}
	for _, tc := range []struct {
		id, parent, before string
		want               error
	}{
		{a1, a, "", ErrInvalid},    // into its own descendant
		{a1, a1, "", ErrInvalid},   // into itself
		{c, "", a, ErrInvalid},     // before a list that is not a child of the target
		{c, a1, c, ErrInvalid},     // before itself under another parent
		{c, smart, "", ErrInvalid}, // under a smartlist
		{"999", "", "", library.ErrNotFound},
		{c, "999", "", library.ErrNotFound},
		{c, "", "999", library.ErrNotFound},
	} {
		if err := s.MovePlaylist(ctx, tc.id, tc.parent, tc.before); !errors.Is(err, tc.want) {
			t.Errorf("move %s under %q before %q: %v, want %v", tc.id, tc.parent, tc.before, err, tc.want)
		}
	}
	if got := tree(t, s); got != "C[] A1[A[A2[] B[] S*]]" {
		t.Errorf("failed moves changed the tree: %q", got)
	}
}

func TestDeletePlaylistIsRecursive(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2")
	a := mustCreate(t, s, "", "A")
	b := mustCreate(t, s, a, "B")
	c := mustCreate(t, s, b, "C")
	smart, _ := s.CreateSmartlist(ctx, c, "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "t1"}}})
	keep := mustCreate(t, s, "", "Keep")
	s.SetPlaylistTracks(ctx, c, ids)
	s.SetPlaylistTracks(ctx, keep, ids[:1])

	if err := s.DeletePlaylist(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, s); got != "A[] Keep[]" {
		t.Errorf("tree = %q", got)
	}
	for _, id := range []string{b, c} {
		if got, err := s.PlaylistTracks(ctx, id); len(got) != 0 || err != nil {
			t.Errorf("deleted %s still lists %v (%v)", id, got, err)
		}
	}
	if _, err := s.SmartlistTracks(ctx, smart); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("deleted smartlist: %v", err)
	}
	var entries int
	s.db.QueryRow(`SELECT COUNT(*) FROM list_track`).Scan(&entries)
	if entries != 1 {
		t.Errorf("%d playlist entries left, want 1 (Keep)", entries)
	}
	// Tracks stay; ids are never reused.
	if tracks, _ := s.Tracks(ctx); len(tracks) != 2 {
		t.Errorf("%d tracks after deleting playlists", len(tracks))
	}
	if next := mustCreate(t, s, "", "Next"); atoi(t, next) <= atoi(t, keep) {
		t.Errorf("new playlist id %s reuses an old one (last %s)", next, keep)
	}
	if err := s.DeletePlaylist(ctx, b); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("deleting again: %v", err)
	}
	if err := s.DeletePlaylist(ctx, smart); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("deleting a removed smartlist: %v", err)
	}
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlaylistMembers(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2", "t3", "t4")
	p := mustCreate(t, s, "", "P")
	smart, _ := s.CreateSmartlist(ctx, "", "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "t1"}}})

	// Order kept, repeats collapse to the first position.
	if err := s.SetPlaylistTracks(ctx, p, []library.TrackID{ids[2], ids[0], ids[2], ids[1]}); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, p); got != "t3,t1,t2" {
		t.Errorf("after set: %s", got)
	}
	// Added tracks go to the end; members stay where they are.
	if err := s.AddToPlaylist(ctx, p, ids[3], ids[0], ids[3]); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, p); got != "t3,t1,t2,t4" {
		t.Errorf("after add: %s", got)
	}
	if err := s.RemoveFromPlaylist(ctx, p, ids[0], ids[0], library.TrackID{Number: 99, Database: ids[0].Database}); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, p); got != "t3,t2,t4" {
		t.Errorf("after remove: %s", got)
	}
	if err := s.AddToPlaylist(ctx, p, ids[0]); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, p); got != "t3,t2,t4,t1" {
		t.Errorf("re-added at the end: %s", got)
	}
	// Removing a track from the library removes it from its playlists.
	if err := s.RemoveTrack(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, p); got != "t3,t4,t1" {
		t.Errorf("after RemoveTrack: %s", got)
	}

	// Unknown or foreign tracks are refused and change nothing.
	foreign := library.TrackID{Number: ids[0].Number, Database: "00000000-0000-4000-8000-000000000000"}
	for _, bad := range [][]library.TrackID{{ids[0], {Number: 999, Database: ids[0].Database}}, {foreign}, {ids[1]}} {
		if err := s.SetPlaylistTracks(ctx, p, bad); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("SetPlaylistTracks(%v): %v", bad, err)
		}
		if err := s.AddToPlaylist(ctx, p, bad...); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("AddToPlaylist(%v): %v", bad, err)
		}
	}
	if got := titles(t, s, p); got != "t3,t4,t1" {
		t.Errorf("after refused edits: %s", got)
	}
	// Smartlists and unknown playlists have no members to edit.
	for _, tc := range []struct {
		id   string
		want error
	}{{smart, ErrInvalid}, {"999", library.ErrNotFound}, {"x", library.ErrNotFound}} {
		if err := s.SetPlaylistTracks(ctx, tc.id, ids[:1]); !errors.Is(err, tc.want) {
			t.Errorf("SetPlaylistTracks(%s): %v, want %v", tc.id, err, tc.want)
		}
		if err := s.AddToPlaylist(ctx, tc.id, ids[0]); !errors.Is(err, tc.want) {
			t.Errorf("AddToPlaylist(%s): %v, want %v", tc.id, err, tc.want)
		}
		if err := s.RemoveFromPlaylist(ctx, tc.id, ids[0]); !errors.Is(err, tc.want) {
			t.Errorf("RemoveFromPlaylist(%s): %v, want %v", tc.id, err, tc.want)
		}
	}
	// An empty set clears the playlist.
	if err := s.SetPlaylistTracks(ctx, p, nil); err != nil || titles(t, s, p) != "" {
		t.Errorf("clearing: %v, %q", err, titles(t, s, p))
	}
}

// PlaylistTracks follows the library.Library contract: a playlist's own
// tracks, then its child playlists' (depth first, display order);
// unknown ids give an empty list.
func TestPlaylistTracksIncludesDescendants(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2", "t3", "t4", "t5")
	root := mustCreate(t, s, "", "Root")
	first := mustCreate(t, s, root, "First")
	deep := mustCreate(t, s, first, "Deep")
	s.CreateSmartlist(ctx, root, "Smart", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpIs, Value: "t5"}}})
	second := mustCreate(t, s, root, "Second")
	s.SetPlaylistTracks(ctx, root, []library.TrackID{ids[4]})
	s.SetPlaylistTracks(ctx, first, []library.TrackID{ids[1], ids[0]})
	s.SetPlaylistTracks(ctx, deep, []library.TrackID{ids[3]})
	s.SetPlaylistTracks(ctx, second, []library.TrackID{ids[2], ids[0]})

	for id, want := range map[string]string{
		root:   "t5,t2,t1,t4,t3,t1", // repeats are kept (the server lists each track once)
		first:  "t2,t1,t4",
		deep:   "t4",
		second: "t3,t1",
	} {
		if got := titles(t, s, id); got != want {
			t.Errorf("PlaylistTracks(%s) = %s, want %s", id, got, want)
		}
	}
	lists, _ := s.Playlists(ctx)
	smart := lists[0].Children[1].ID
	for _, id := range []string{"999", "", "0", "-1", "abc", smart} {
		if got, err := s.PlaylistTracks(ctx, id); len(got) != 0 || err != nil {
			t.Errorf("PlaylistTracks(%q) = %v, %v; want empty", id, got, err)
		}
	}
}

func TestSmartlistCRUD(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "House One", "Techno Two", "House Three")
	houses := Rules{Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "house"}}}
	id, err := s.CreateSmartlist(ctx, "", "Houses", houses)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.SmartlistTracks(ctx, id)
	if err != nil || fmt.Sprint(got) != fmt.Sprint([]library.TrackID{ids[0], ids[2]}) {
		t.Errorf("members = %v, %v", got, err)
	}
	if rules, err := s.SmartlistRules(ctx, id); err != nil || rules.Match != MatchAll || len(rules.Rules) != 1 || rules.Rules[0] != houses.Rules[0] {
		t.Errorf("stored rules = %+v, %v", rules, err)
	}
	// Upper-case ids work too.
	if _, err := s.SmartlistTracks(ctx, toUpper(id)); err != nil {
		t.Errorf("upper-case id: %v", err)
	}

	techno := Rules{Match: MatchAny, Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "techno"}, {Field: FieldTitle, Op: OpIs, Value: "nothing"}}}
	if err := s.UpdateSmartlist(ctx, id, techno); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.SmartlistTracks(ctx, id); titlesOf(t, s, got) != "Techno Two" {
		t.Errorf("after update: %s", titlesOf(t, s, got))
	}
	// Members follow track edits.
	s.UpdateTrack(ctx, ids[0], func(tr *library.Track) { tr.Title = "Techno House" })
	if got, _ := s.SmartlistTracks(ctx, id); titlesOf(t, s, got) != "Techno House,Techno Two" {
		t.Errorf("after an edit: %s", titlesOf(t, s, got))
	}

	p := mustCreate(t, s, "", "Plain")
	for _, tc := range []struct {
		id    string
		rules Rules
		want  error
	}{
		{id, Rules{}, ErrInvalid},                                                     // no rules
		{id, Rules{Match: "most", Rules: houses.Rules}, ErrInvalid},                   // bad match
		{id, Rules{Rules: []Rule{{Field: "mood", Op: OpIs, Value: "x"}}}, ErrInvalid}, // bad field
		{p, houses, ErrInvalid},                                                       // a plain playlist
		{"00000000-0000-4000-8000-000000000000", houses, library.ErrNotFound},
	} {
		if err := s.UpdateSmartlist(ctx, tc.id, tc.rules); !errors.Is(err, tc.want) {
			t.Errorf("UpdateSmartlist(%s, %+v): %v, want %v", tc.id, tc.rules, err, tc.want)
		}
	}
	if _, err := s.CreateSmartlist(ctx, "", "Bad", Rules{Rules: []Rule{{Field: FieldBPM, Op: OpIs, Value: "fast"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("CreateSmartlist with bad rules: %v", err)
	}
	for _, unknown := range []string{"00000000-0000-4000-8000-000000000000", "nope", p} {
		if _, err := s.SmartlistTracks(ctx, unknown); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("SmartlistTracks(%q): %v, want ErrNotFound", unknown, err)
		}
	}
}

func toUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

// CreatePlaylist fills the new playlist in the same transaction: a track
// that is not in the library leaves no (empty) playlist behind, and
// watchers hear about the new playlist and its contents at once.
func TestCreatePlaylistWithTracksIsAtomic(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2", "t3")
	parent := mustCreate(t, s, "", "Parent")
	rec := watch(t, s)
	id, err := s.CreatePlaylist(ctx, parent, "Set", ids[2], ids[0], ids[2])
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(t, s, id); got != "t3,t1" {
		t.Errorf("new playlist holds %q, want %q", got, "t3,t1")
	}
	want := "Hierarchy[] Content[" + strings.Join(sorted(parent, id), ",") + "]"
	if got := rec.take(); got != want {
		t.Errorf("changes %q, want %q", got, want)
	}

	unknown := library.TrackID{Number: 99, Database: ids[0].Database}
	if _, err := s.CreatePlaylist(ctx, "", "Broken", ids[0], unknown); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unknown track: %v, want ErrNotFound", err)
	}
	if got := tree(t, s); got != "Parent[Set[]]" {
		t.Errorf("a failed creation left %q", got)
	}
	if got := rec.take(); got != "" {
		t.Errorf("a failed creation reported %q", got)
	}
	// Without tracks only the hierarchy changes.
	if _, err := s.CreatePlaylist(ctx, parent, "Empty"); err != nil {
		t.Fatal(err)
	}
	if got := rec.take(); got != "Hierarchy[]" {
		t.Errorf("empty playlist: changes %q", got)
	}
}
