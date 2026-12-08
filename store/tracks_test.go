package store

import (
	"context"
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"enginedj-eaas/library"

	"github.com/google/go-cmp/cmp"
)

func TestUpdateTrackEditsMetadataOnly(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "Old"), id3Text("TBPM", encUTF8, "120"),
		id3Picture("image/jpeg", 3, testJPEG(t, 40, 40))), mp3Audio(framesFor(30))))
	before := *importFile(t, s, path)

	err := s.UpdateTrack(ctx, before.ID, func(tr *library.Track) {
		tr.Title, tr.Artist, tr.Album, tr.Genre = "New", "Artist", "Album", "Genre"
		tr.Comment, tr.Label, tr.Composer, tr.Remixer = "Comment", "Label", "Composer", "Remixer"
		tr.Key, tr.Rating, tr.Year, tr.BPM = 5, 80, 1999, ptr(126.5)
		// Not editable: what the file and the import decide.
		tr.ID = library.TrackID{Number: 99, Database: tr.ID.Database}
		tr.Filename, tr.Length, tr.ArtworkID = "x.mp3", 999, "999"
		tr.Media = library.Media{Path: "C:/elsewhere.mp3", Size: 1}
		tr.DateAdded = time.Unix(1, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := before
	want.Title, want.Artist, want.Album, want.Genre = "New", "Artist", "Album", "Genre"
	want.Comment, want.Label, want.Composer, want.Remixer = "Comment", "Label", "Composer", "Remixer"
	want.Key, want.Rating, want.Year, want.BPM = 5, 80, 1999, ptr(126.5)
	got, err := s.Track(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("after the edit (-want +got):\n%s", diff)
	}
	if _, err := s.Track(ctx, library.TrackID{Number: 99, Database: before.ID.Database}); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("the edit created track 99: %v", err)
	}
}

// A new tempo replaces the analysed one (so that it shows); clearing it
// clears both.
func TestUpdateTrackTempo(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.mp3", cat(id3v2(4, id3Text("TBPM", encUTF8, "120")), mp3Audio(100)))
	id := importFile(t, s, path).ID
	s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: ptr(121.7)})

	if err := s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.BPM = ptr(130.0) }); err != nil {
		t.Fatal(err)
	}
	tr, _ := s.Track(ctx, id)
	p, _ := s.PerformanceData(ctx, id)
	if bpmOf(tr) != 130 || p == nil || *p.BPM != 130 {
		t.Errorf("after setting 130: track %v, performance data %+v", bpmOf(tr), p)
	}
	if err := s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.BPM = nil }); err != nil {
		t.Fatal(err)
	}
	tr, _ = s.Track(ctx, id)
	if p, err := s.PerformanceData(ctx, id); tr.BPM != nil || p != nil || err != nil {
		t.Errorf("after clearing: track %v, performance data %+v, %v", tr.BPM, p, err)
	}
	// A player's analysis applies again afterwards.
	s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: ptr(122.0)})
	if tr, _ := s.Track(ctx, id); bpmOf(tr) != 122 {
		t.Errorf("analysis after clearing: %v", bpmOf(tr))
	}
}

func TestUpdateTrackValidates(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	id := importFile(t, s, writeFile(t, t.TempDir(), "a.wav", wavFile(10))).ID
	for name, edit := range map[string]func(*library.Track){
		"rating -1":   func(tr *library.Track) { tr.Rating = -1 },
		"rating 101":  func(tr *library.Track) { tr.Rating = 101 },
		"year -1":     func(tr *library.Track) { tr.Year = -1 },
		"year 10000":  func(tr *library.Track) { tr.Year = 10000 },
		"key 24":      func(tr *library.Track) { tr.Key = 24 },
		"key -2":      func(tr *library.Track) { tr.Key = -2 },
		"bpm 0":       func(tr *library.Track) { tr.BPM = ptr(0.0) },
		"bpm -120":    func(tr *library.Track) { tr.BPM = ptr(-120.0) },
		"bpm 1000":    func(tr *library.Track) { tr.BPM = ptr(1000.0) },
		"bpm NaN":     func(tr *library.Track) { tr.BPM = ptr(math.NaN()) },
		"bpm +Inf":    func(tr *library.Track) { tr.BPM = ptr(math.Inf(1)) },
		"with a good": func(tr *library.Track) { tr.Title, tr.Rating = "Fine", 120 },
	} {
		if err := s.UpdateTrack(ctx, id, edit); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if tr, _ := s.Track(ctx, id); tr.Title != "a" || tr.Rating != 0 || tr.Key != library.NoKey || tr.BPM != nil {
		t.Errorf("refused edits changed the track: %+v", *tr)
	}

	// Values a player wrote back are not judged when they stay as they are.
	odd := library.Key(30)
	s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{Key: &odd})
	if err := s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.Title = "Kept key" }); err != nil {
		t.Errorf("edit beside an out-of-range key: %v", err)
	}
	if tr, _ := s.Track(ctx, id); tr.Title != "Kept key" || tr.Key != 30 {
		t.Errorf("track = %+v", *tr)
	}
	// Setting the boundaries works.
	err := s.UpdateTrack(ctx, id, func(tr *library.Track) { tr.Rating, tr.Year, tr.Key, tr.BPM = 100, 9999, 23, ptr(999.9) })
	if err != nil {
		t.Errorf("boundary values: %v", err)
	}
}

func TestUpdateAndRemoveUnknownTracks(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	id := importFile(t, s, writeFile(t, t.TempDir(), "a.wav", wavFile(10))).ID
	for _, bad := range []library.TrackID{
		{Number: 99, Database: id.Database},
		{Number: 0, Database: id.Database},
		{Number: -1, Database: id.Database},
		{Number: id.Number, Database: "00000000-0000-4000-8000-000000000000"},
		{Number: id.Number},
	} {
		called := false
		if err := s.UpdateTrack(ctx, bad, func(*library.Track) { called = true }); !errors.Is(err, library.ErrNotFound) || called {
			t.Errorf("UpdateTrack(%v): %v (edit called: %v), want ErrNotFound", bad, err, called)
		}
		if err := s.RemoveTrack(ctx, bad); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("RemoveTrack(%v): %v, want ErrNotFound", bad, err)
		}
		if _, err := s.Track(ctx, bad); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("Track(%v): %v, want ErrNotFound", bad, err)
		}
	}
	// Upper-case library ids are the same library.
	upper := library.TrackID{Number: id.Number, Database: toUpper(id.Database)}
	if _, err := s.Track(ctx, upper); err != nil {
		t.Errorf("Track(%v): %v", upper, err)
	}
}

func TestRemoveTrack(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.wav", wavFile(10))
	id := importFile(t, s, path).ID
	keep := importFile(t, s, writeFile(t, t.TempDir(), "b.wav", wavFile(10))).ID
	p, _ := s.CreatePlaylist(ctx, "", "P")
	s.AddToPlaylist(ctx, p, id, keep)
	s.UpdatePerformanceData(ctx, id, library.PerformanceUpdate{QuickCues: []byte{1}})

	if err := s.RemoveTrack(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Track(ctx, id); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("Track after removal: %v", err)
	}
	if _, err := s.PerformanceData(ctx, id); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("PerformanceData after removal: %v", err)
	}
	if ids, _ := s.PlaylistTracks(ctx, p); len(ids) != 1 || ids[0] != keep {
		t.Errorf("playlist after removal: %v", ids)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the file was touched: %v", err)
	}
	if err := s.RemoveTrack(ctx, id); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
	// Importing the file again makes a new track.
	if again := importFile(t, s, path); again.ID.Number <= keep.Number {
		t.Errorf("re-imported as %v, want a number above %d", again.ID, keep.Number)
	}
}

// A panicking edit (an admin handler's, say, recovered by net/http) leaves
// neither a change nor an open transaction holding the write lock.
func TestUpdateTrackPanicRollsBack(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	id := importFile(t, s, writeFile(t, t.TempDir(), "a.wav", wavFile(10))).ID
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the edit's panic did not reach the caller")
			}
		}()
		s.UpdateTrack(ctx, id, func(tr *library.Track) {
			tr.Title = "half done"
			panic("edit failed")
		})
	}()
	if inUse := s.db.Stats().InUse; inUse != 0 {
		t.Errorf("%d connections still in use after the panic", inUse)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := s.CreatePlaylist(writeCtx, "", "After"); err != nil {
		t.Errorf("write after the panic: %v", err)
	}
	if tr, _ := s.Track(ctx, id); tr.Title != "a" {
		t.Errorf("title %q after the panicking edit", tr.Title)
	}
}
