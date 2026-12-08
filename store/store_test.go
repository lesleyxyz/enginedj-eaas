package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"enginedj-eaas/library"
	"enginedj-eaas/perfdata"

	"github.com/google/go-cmp/cmp"
)

func TestOpenCreatesLibrary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(filepath.Join(dir, DatabaseFile)); err != nil {
		t.Fatalf("database file: %v", err)
	}
	if abs, _ := filepath.Abs(dir); s.Dir() != abs {
		t.Errorf("Dir() = %q, want %q", s.Dir(), abs)
	}
	info, _ := s.Info(context.Background())
	if !uuidPattern.MatchString(info.ID) || info.ID != strings.ToLower(info.ID) {
		t.Errorf("library id %q is not a lowercase UUID", info.ID)
	}
	if host, _ := os.Hostname(); host != "" && info.Name != host {
		t.Errorf("default name = %q, want the host name %q", info.Name, host)
	}
	var mode string
	var version int
	s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	s.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if mode != "wal" || version != len(migrations) {
		t.Errorf("journal mode %q, schema version %d; want wal, %d", mode, version, len(migrations))
	}
	var fk bool
	s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	if !fk {
		t.Error("foreign keys are off")
	}
}

func TestOpenIdentity(t *testing.T) {
	dir := t.TempDir()
	const id = "6D2A9B1E-0EAA-4C0B-9E5A-50BE0000EAA5"
	s, err := Open(dir, Options{ID: id, Name: "First"})
	if err != nil {
		t.Fatal(err)
	}
	info, _ := s.Info(context.Background())
	if info.ID != strings.ToLower(id) || info.Name != "First" {
		t.Errorf("info = %+v", info)
	}
	s.Close()

	// Reopened without options: same identity.
	s, err = Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Info(context.Background()); got != info {
		t.Errorf("reopened info = %+v, want %+v", got, info)
	}
	s.Close()

	// A new name renames; the id must match.
	s, err = Open(dir, Options{ID: strings.ToLower(id), Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Info(context.Background()); got.Name != "Second" {
		t.Errorf("renamed info = %+v", got)
	}
	s.Close()
	if _, err := Open(dir, Options{ID: "11111111-2222-4333-8444-555555555555"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("other id: err = %v, want ErrInvalid", err)
	}
	if _, err := Open(t.TempDir(), Options{ID: "not-a-uuid"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("malformed id: err = %v, want ErrInvalid", err)
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)+1))
	s.Close()
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("err = %v, want a schema version error", err)
	}
}

// Processes (here: two pools) creating the same library at once agree on
// one identity.
func TestConcurrentCreate(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	ids := make([]string, 4)
	errs := make([]error, 4)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(dir, Options{})
			if err != nil {
				errs[i] = err
				return
			}
			info, _ := s.Info(context.Background())
			ids[i] = info.ID
			s.Close()
		}()
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("open %d: id %q err %v (first id %q)", i, ids[i], errs[i], ids[0])
		}
	}
}

// Processes (here: two pools) editing the same library at once wait for
// each other instead of failing with "database is locked".
func TestConcurrentWritersInTwoStores(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "lib")
	var stores []*Store
	for range 2 {
		s, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stores = append(stores, s)
	}
	media := t.TempDir()
	for i := range 5 {
		writeFile(t, media, fmt.Sprintf("t%d.wav", i), wavFile(10))
	}
	if _, err := stores[0].Import(ctx, media); err != nil {
		t.Fatal(err)
	}
	tracks, _ := stores[1].Tracks(ctx)
	if len(tracks) != 5 {
		t.Fatalf("the second store sees %d tracks", len(tracks))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 240)
	for _, s := range stores {
		for w := range 3 {
			wg.Go(func() {
				for i := range 20 {
					// Each edit reads the track before writing it.
					edit := func(tr *library.Track) { tr.Comment = fmt.Sprint(w, i) }
					if err := s.UpdateTrack(ctx, tracks[(w+i)%len(tracks)].ID, edit); err != nil {
						errs <- err
					}
					if _, err := s.CreatePlaylist(ctx, "", "P"); err != nil {
						errs <- err
					}
				}
			})
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if st, _ := stores[1].Stats(ctx); st.Playlists != 2*3*20 {
		t.Errorf("%d playlists, want %d", st.Playlists, 2*3*20)
	}
}

func TestSettings(t *testing.T) {
	s := openStore(t, Options{})
	ctx := context.Background()
	if v, err := s.Setting(ctx, "eaasd.source-id"); v != "" || err != nil {
		t.Fatalf("unset: %q, %v", v, err)
	}
	for _, v := range []string{"a", "b"} {
		if err := s.SetSetting(ctx, "eaasd.source-id", v); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Setting(ctx, "eaasd.source-id"); got != v {
			t.Errorf("got %q, want %q", got, v)
		}
	}
	s.SetSetting(ctx, "eaasd.source-id", "")
	if got, _ := s.Setting(ctx, "eaasd.source-id"); got != "" {
		t.Errorf("after delete: %q", got)
	}
	// Settings do not touch the identity.
	s.SetSetting(ctx, "uuid", "x")
	if info, _ := s.Info(ctx); info.ID == "x" {
		t.Error("a setting replaced the library id")
	}
}

// Everything a library holds survives Close and Open.
func TestDataSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "store")
	media := t.TempDir()
	s, err := Open(dir, Options{FolderPlaylists: true})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, media, "House/a.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "A"), id3Text("TKEY", encUTF8, "Am"),
		id3Picture("image/jpeg", 3, testJPEG(t, 300, 300))), mp3Audio(framesFor(61))))
	writeFile(t, media, "House/Deep/b.flac", flacFile(3, vorbisComments("TITLE=B", "BPM=122"), nil))
	if _, err := s.Import(ctx, media); err != nil {
		t.Fatal(err)
	}
	tracks, _ := s.Tracks(ctx)
	smart, err := s.CreateSmartlist(ctx, "", "Smart", Rules{Rules: []Rule{{Field: FieldBPM, Op: OpGreater, Value: "100"}}})
	if err != nil {
		t.Fatal(err)
	}
	q := perfdata.EmptyQuickCues(8)
	q.Cues[1] = perfdata.Cue{Name: "Drop", Position: 1000, Color: perfdata.ARGB{A: 255, R: 1}}
	update := library.PerformanceUpdate{BeatGrid: []byte{1}, OverviewWaveform: []byte{2}, OverviewWaveformRGB: []byte{3},
		QuickCues: q.Encode(), Loops: perfdata.EncodeLoops(perfdata.EmptyLoops(8)), ActiveOnLoadLoops: 5}
	if err := s.UpdatePerformanceData(ctx, tracks[0].ID, update); err != nil {
		t.Fatal(err)
	}
	s.UpdateTrack(ctx, tracks[1].ID, func(tr *library.Track) { tr.Rating = 60 })
	s.SetSetting(ctx, "k", "v")
	before := snapshot(t, s)
	s.Close()

	s, err = Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if diff := cmp.Diff(before, snapshot(t, s)); diff != "" {
		t.Errorf("after reopen (-before +after):\n%s", diff)
	}
	if ids, err := s.SmartlistTracks(ctx, smart); err != nil || len(ids) != 1 {
		t.Errorf("smartlist after reopen: %v, %v", ids, err)
	}
	// Numbers keep increasing after a reopen, even past deleted tracks.
	s.RemoveTrack(ctx, tracks[1].ID)
	writeFile(t, media, "c.wav", wavFile(100))
	if _, err := s.Import(ctx, filepath.Join(media, "c.wav")); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.Tracks(ctx); all[len(all)-1].ID.Number != 3 {
		t.Errorf("new track number = %d, want 3", all[len(all)-1].ID.Number)
	}
}

// librarySnapshot is everything Library methods return.
type librarySnapshot struct {
	Info      library.Info
	Tracks    []*library.Track
	Playlists []*library.Playlist
	Members   map[string][]library.TrackID
	Perf      map[string]*library.PerformanceData
	Artwork   map[string][]byte
	Setting   string
}

func snapshot(t *testing.T, s *Store) librarySnapshot {
	t.Helper()
	ctx := context.Background()
	snap := librarySnapshot{Members: map[string][]library.TrackID{}, Perf: map[string]*library.PerformanceData{}, Artwork: map[string][]byte{}}
	snap.Info, _ = s.Info(ctx)
	var err error
	if snap.Tracks, err = s.Tracks(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tr := range snap.Tracks {
		snap.Perf[tr.ID.String()], _ = s.PerformanceData(ctx, tr.ID)
		if tr.ArtworkID != "" {
			snap.Artwork[tr.ArtworkID], _ = s.Artwork(ctx, tr.ArtworkID)
		}
	}
	if snap.Playlists, err = s.Playlists(ctx); err != nil {
		t.Fatal(err)
	}
	var walk func([]*library.Playlist)
	walk = func(lists []*library.Playlist) {
		for _, p := range lists {
			if p.Type == library.PlayList {
				snap.Members[p.ID], _ = s.PlaylistTracks(ctx, p.ID)
			} else {
				snap.Members[p.ID], _ = s.SmartlistTracks(ctx, p.ID)
			}
			walk(p.Children)
		}
	}
	walk(snap.Playlists)
	snap.Setting, _ = s.Setting(ctx, "k")
	return snap
}

func TestStats(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	media := t.TempDir()
	art := testJPEG(t, 50, 50)
	for i, name := range []string{"a.mp3", "b.mp3", "c.mp3"} {
		frames := []id3Frame{id3Text("TIT2", encUTF8, name)}
		if i < 2 {
			frames = append(frames, id3Picture("image/jpeg", 3, art))
		}
		writeFile(t, media, name, cat(id3v2(4, frames...), mp3Audio(100)))
	}
	s.Import(ctx, media)
	p, _ := s.CreatePlaylist(ctx, "", "P")
	s.CreatePlaylist(ctx, p, "Q")
	s.CreateSmartlist(ctx, "", "S", Rules{Rules: []Rule{{Field: FieldTitle, Op: OpContains, Value: "a"}}})
	os.Remove(filepath.Join(media, "c.mp3"))
	s.Rescan(ctx)
	st, err := s.Stats(ctx)
	if want := (Stats{Tracks: 3, Missing: 1, Playlists: 2, Smartlists: 1, Artwork: 1}); err != nil || st != want {
		t.Errorf("stats = %+v (%v), want %+v", st, err, want)
	}
}

// Readers and writers run concurrently without errors (run with -race).
func TestConcurrentUse(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{FolderPlaylists: true})
	media := t.TempDir()
	for i := range 20 {
		writeFile(t, media, fmt.Sprintf("F%d/t%02d.wav", i%4, i), wavFile(50+i))
	}
	watch := s.Watch(ctx)
	go func() {
		for range watch {
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				errs <- err
			}
		}()
	}
	run(func() error { _, err := s.Import(ctx, media); return err })
	run(func() error { _, err := s.Import(ctx, filepath.Join(media, "F1")); return err })
	run(func() error {
		for range 20 {
			if _, err := s.CreatePlaylist(ctx, "", "X"); err != nil {
				return err
			}
		}
		return nil
	})
	for range 4 {
		run(func() error {
			deadline := time.Now().Add(300 * time.Millisecond)
			for time.Now().Before(deadline) {
				tracks, err := s.Tracks(ctx)
				if err != nil {
					return err
				}
				lists, err := s.Playlists(ctx)
				if err != nil {
					return err
				}
				for _, l := range lists {
					if _, err := s.PlaylistTracks(ctx, l.ID); err != nil {
						return err
					}
				}
				for _, tr := range tracks {
					if _, err := s.Track(ctx, tr.ID); err != nil {
						return err
					}
					if err := s.UpdateTrackAnalysis(ctx, tr.ID, library.AnalysisUpdate{BPM: ptr(120.0)}); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if tracks, _ := s.Tracks(ctx); len(tracks) != 20 {
		t.Errorf("%d tracks after concurrent imports, want 20 (no duplicates)", len(tracks))
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := s.Tracks(context.Background()); err == nil || !errors.Is(err, sql.ErrConnDone) && !strings.Contains(err.Error(), "closed") {
		t.Errorf("Tracks after Close: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// Import and Rescan stop as soon as the store is closed instead of reading
// every remaining file only to list it as failed.
func TestImportAndRescanStopOnceClosed(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"a.wav", "b.wav", "c.wav"} {
		writeFile(t, dir, name, wavFile(10))
	}
	s.Close()
	res, err := s.Import(ctx, dir)
	if !errors.Is(err, ErrClosed) || len(res.Failed)+res.Added != 0 {
		t.Errorf("Import after Close: %+v, %v; want ErrClosed and nothing done", res, err)
	}
	if _, err := s.Rescan(ctx); !errors.Is(err, ErrClosed) {
		t.Errorf("Rescan after Close: %v, want ErrClosed", err)
	}
}
