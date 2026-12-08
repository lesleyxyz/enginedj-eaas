package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"enginedj-eaas/library"
)

// recorder collects what a Watch delivers.
type recorder struct {
	t  *testing.T
	ch <-chan library.Change
}

func watch(t *testing.T, s *Store) *recorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &recorder{t: t, ch: s.Watch(ctx)}
}

// take returns the changes delivered until the stream is quiet, rendered
// as "Kind[ids]" with sorted ids.
func (r *recorder) take() string {
	r.t.Helper()
	var out []string
	wait := 500 * time.Millisecond // for the first change
	for {
		select {
		case c, ok := <-r.ch:
			if !ok {
				return strings.Join(append(out, "closed"), " ")
			}
			out = append(out, render(c))
			wait = 50 * time.Millisecond
		case <-time.After(wait):
			return strings.Join(out, " ")
		}
	}
}

func render(c library.Change) string {
	var ids []string
	ids = append(ids, c.PlaylistIDs...)
	for _, id := range c.TrackIDs {
		ids = append(ids, fmt.Sprint(id.Number))
	}
	slices.Sort(ids)
	kind := map[library.ChangeKind]string{library.HierarchyChanged: "Hierarchy", library.ContentChanged: "Content",
		library.TracksChanged: "Tracks", library.PerformanceDataChanged: "Performance"}[c.Kind]
	return kind + "[" + strings.Join(ids, ",") + "]"
}

func TestWatchReportsEveryMutation(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	smart, _ := s.CreateSmartlist(ctx, "", "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "a"}}})
	path := writeFile(t, dir, "a.wav", wavFile(10))
	rec := watch(t, s)
	S := smart // smartlists change with every track change

	step := func(name, want string, mutate func() error) {
		t.Helper()
		if err := mutate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want = strings.ReplaceAll(want, "S", S)
		if got := rec.take(); got != want {
			t.Errorf("%s: changes %q, want %q", name, got, want)
		}
	}
	var id library.TrackID
	step("import", "Content[0,S]", func() error { _, err := s.Import(ctx, path); return err })
	tracks, _ := s.Tracks(ctx)
	id = tracks[0].ID
	// Reading an unchanged file again changes nothing players see.
	step("re-import unchanged", "", func() error { _, err := s.Import(ctx, path); return err })
	writeFile(t, dir, "a.wav", wavFile(10, infoList("INAM", "a new title")))
	step("re-import changed", "Content[S] Tracks[1]", func() error { _, err := s.Import(ctx, path); return err })
	step("edit", "Content[S] Tracks[1]", func() error {
		return s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.Genre = "House" })
	})
	step("no-op edit", "", func() error { return s.UpdateTrack(ctx, id, func(*library.Track) {}) })

	var parent, child string
	step("create", "Hierarchy[]", func() (err error) { parent, err = s.CreatePlaylist(ctx, "", "Parent"); return err })
	step("create child", "Hierarchy[]", func() (err error) { child, err = s.CreatePlaylist(ctx, parent, "Child"); return err })
	pc := "Content[" + strings.Join(sorted(parent, child), ",") + "]"
	step("rename", "Hierarchy[]", func() error { return s.RenamePlaylist(ctx, child, "Kid") })
	step("add", pc, func() error { return s.AddToPlaylist(ctx, child, id) })
	step("add again", "", func() error { return s.AddToPlaylist(ctx, child, id) })
	step("set", pc, func() error { return s.SetPlaylistTracks(ctx, child, []library.TrackID{id}) })
	step("remove", pc, func() error { return s.RemoveFromPlaylist(ctx, child, id) })
	step("remove absent", "", func() error { return s.RemoveFromPlaylist(ctx, child, id) })
	s.AddToPlaylist(ctx, child, id)
	rec.take()
	step("move out", "Hierarchy[] Content["+parent+"]", func() error { return s.MovePlaylist(ctx, child, "", "") })
	step("move back", "Hierarchy[] Content["+parent+"]", func() error { return s.MovePlaylist(ctx, child, parent, "") })
	step("reorder", "Hierarchy[]", func() error { return s.MovePlaylist(ctx, child, parent, "") })
	step("delete child", "Hierarchy[] Content["+parent+"]", func() error { return s.DeletePlaylist(ctx, child) })
	var smart2 string
	step("create smartlist", "Hierarchy[]", func() (err error) {
		smart2, err = s.CreateSmartlist(ctx, parent, "S2", Rules{Rules: []Rule{{Field: FieldGenre, Op: OpIs, Value: "house"}}})
		return err
	})
	step("update smartlist", "Content["+smart2+"]", func() error {
		return s.UpdateSmartlist(ctx, smart2, Rules{Rules: []Rule{{Field: FieldGenre, Op: OpIs, Value: "techno"}}})
	})
	step("delete smartlist", "Hierarchy[]", func() error { return s.DeletePlaylist(ctx, smart2) })

	// Writer updates are broadcast by the server itself; settings are not
	// library data.
	step("writer", "", func() error {
		if err := s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: ptr(128.0)}); err != nil {
			return err
		}
		return s.UpdatePerformanceData(ctx, id, library.PerformanceUpdate{QuickCues: []byte{1}})
	})
	step("setting", "", func() error { return s.SetSetting(ctx, "x", "y") })

	// Rescan: a file rewritten with the same metadata (the genre edited
	// above included), a changed one (now lasting 2 s), a missing one,
	// nothing to do, a file that is back.
	tags := infoList("INAM", "a new title", "IGNR", "House")
	writeFile(t, dir, "a.wav", wavFile(20, tags))
	step("rescan rewritten", "", func() error { _, err := s.Rescan(ctx); return err })
	writeFile(t, dir, "a.wav", wavFile(2000, tags))
	step("rescan changed", "Content[S] Tracks[1]", func() error { _, err := s.Rescan(ctx); return err })
	os.Remove(path)
	step("rescan missing", "Content[S] Tracks[1]", func() error { _, err := s.Rescan(ctx); return err })
	step("rescan unchanged", "", func() error { _, err := s.Rescan(ctx); return err })
	writeFile(t, dir, "a.wav", wavFile(2000, tags))
	step("rescan back", "Content[S] Tracks[1]", func() error { _, err := s.Rescan(ctx); return err })

	s.AddToPlaylist(ctx, parent, id)
	rec.take()
	step("remove track", "Content[0,"+strings.Join(sorted(parent, S), ",")+"]", func() error { return s.RemoveTrack(ctx, id) })
}

func sorted(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

func TestWatchFolderImport(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{FolderPlaylists: true})
	dir := t.TempDir()
	writeFile(t, dir, "A/B/x.wav", wavFile(10))
	rec := watch(t, s)
	if _, err := s.Import(ctx, dir); err != nil {
		t.Fatal(err)
	}
	lists, _ := s.Playlists(ctx)
	a, b := lists[0].ID, lists[0].Children[0].ID
	if got, want := rec.take(), "Hierarchy[] Content["+strings.Join(sorted("0", a, b), ",")+"]"; got != want {
		t.Errorf("changes %q, want %q", got, want)
	}
}

func TestWatchFanOutAndEnd(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "s"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	first, second := s.Watch(cctx), s.Watch(ctx)
	s.CreatePlaylist(ctx, "", "P")
	for _, ch := range []<-chan library.Change{first, second} {
		select {
		case c := <-ch:
			if c.Kind != library.HierarchyChanged {
				t.Errorf("got %+v", c)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a watcher missed the change")
		}
	}
	cancel()
	if !closedWithin(first, 2*time.Second) {
		t.Error("watch channel still open after its context ended")
	}
	s.Close()
	if !closedWithin(second, 2*time.Second) {
		t.Error("watch channel still open after Close")
	}
	if !closedWithin(s.Watch(ctx), 2*time.Second) {
		t.Error("Watch after Close returned an open channel")
	}
}

func closedWithin(ch <-chan library.Change, d time.Duration) bool {
	timeout := time.After(d)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

// A watcher that never reads must not slow writers down; what it missed
// collapses into a full refresh.
func TestStalledWatcherDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	stalled := s.Watch(ctx)
	start := time.Now()
	for i := range 1000 {
		if _, err := s.CreatePlaylist(ctx, "", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("1000 edits took %v with a stalled watcher", d)
	}
	got := drain(stalled)
	if len(got) == 0 || len(got) > maxPending+3 {
		t.Fatalf("stalled watcher received %d changes", len(got))
	}
	full := slices.ContainsFunc(got, func(c library.Change) bool { return c.Kind == library.ContentChanged && len(c.PlaylistIDs) == 0 })
	if !full {
		t.Errorf("no full refresh among %d changes", len(got))
	}
}

// drain returns what ch delivers until it is quiet for 200 ms.
func drain(ch <-chan library.Change) []library.Change {
	var got []library.Change
	for {
		select {
		case c := <-ch:
			got = append(got, c)
		case <-time.After(200 * time.Millisecond):
			return got
		}
	}
}

// A watcher that fell behind still learns which tracks changed: the full
// refresh replacing its queue keeps their ids.
func TestOverflowKeepsTrackChanges(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2", "t3")
	stalled := s.Watch(ctx)
	edit := func(id library.TrackID, n int) {
		t.Helper()
		if err := s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.Comment = fmt.Sprint(n) }); err != nil {
			t.Fatal(err)
		}
	}
	// t1 and t2 are queued first (the first may be in flight); then t3's
	// edits overflow the queue.
	edit(ids[0], 0)
	edit(ids[1], 0)
	for n := range maxPending + 10 {
		edit(ids[2], n)
	}
	got := drain(stalled)
	if len(got) > maxPending+3 {
		t.Fatalf("stalled watcher received %d changes", len(got))
	}
	changed := map[library.TrackID]bool{}
	full := false
	for _, c := range got {
		switch c.Kind {
		case library.TracksChanged:
			for _, id := range c.TrackIDs {
				changed[id] = true
			}
		case library.ContentChanged:
			full = full || len(c.PlaylistIDs) == 0
		}
	}
	if !full {
		t.Error("no full refresh after the overflow")
	}
	for _, id := range ids {
		if !changed[id] {
			t.Errorf("the changes do not mention track %v", id)
		}
	}
}

// A folder lists its own tracks followed by its sub-playlists' in display
// order, so reordering its sub-playlists changes the contents of the folder
// and of its ancestors. Smartlists are not part of those contents.
func TestWatchReorderChangesFolderContent(t *testing.T) {
	ctx := context.Background()
	s, ids := withTracks(t, "t1", "t2")
	outer := mustCreate(t, s, "", "Outer")
	folder := mustCreate(t, s, outer, "Folder")
	p1 := mustCreate(t, s, folder, "P1")
	p2 := mustCreate(t, s, folder, "P2")
	smart, _ := s.CreateSmartlist(ctx, folder, "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "t"}}})
	s.AddToPlaylist(ctx, p1, ids[0])
	s.AddToPlaylist(ctx, p2, ids[1])
	rec := watch(t, s)
	before, _ := s.PlaylistTracks(ctx, folder)

	if err := s.MovePlaylist(ctx, p2, folder, p1); err != nil {
		t.Fatal(err)
	}
	after, _ := s.PlaylistTracks(ctx, folder)
	if slices.Equal(before, after) {
		t.Fatalf("reordering did not change the folder's tracks: %v", after)
	}
	want := "Hierarchy[] Content[" + strings.Join(sorted(folder, outer), ",") + "]"
	if got := rec.take(); got != want {
		t.Errorf("reorder playlists: changes %q, want %q", got, want)
	}
	if err := s.MovePlaylist(ctx, smart, folder, p2); err != nil {
		t.Fatal(err)
	}
	if got := rec.take(); got != "Hierarchy[]" {
		t.Errorf("reorder a smartlist: changes %q, want %q", got, "Hierarchy[]")
	}
	if err := s.MovePlaylist(ctx, p1, folder, ""); err != nil { // already last among the playlists
		t.Fatal(err)
	}
	if got := rec.take(); got != "Hierarchy[]" {
		t.Errorf("move without reordering playlists: changes %q, want %q", got, "Hierarchy[]")
	}
}
