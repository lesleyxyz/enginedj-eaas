package store

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"enginedj-eaas/library"
)

func TestOpenMedia(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	data := wavFile(250)
	path := writeFile(t, dir, "Music/Track A.wav", data)
	writeFile(t, dir, "Music/not imported.wav", wavFile(10))
	tr := importFile(t, s, path)

	f, err := s.OpenMedia(ctx, tr.Media.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	if f.Size() != int64(len(data)) || string(got) != string(data) || f.ModTime().IsZero() {
		t.Errorf("opened %d bytes (Size %d), want %d", len(got), f.Size(), len(data))
	}
	if _, err := f.Seek(4, io.SeekStart); err != nil {
		t.Errorf("Seek: %v", err)
	}
	f.Close()

	// Only the exact announced path is served.
	forbidden := []string{
		"",
		strings.ToUpper(tr.Media.Path),
		tr.Media.Path + " ",
		strings.TrimSuffix(tr.Media.Path, "A.wav") + "not imported.wav",
		strings.Replace(tr.Media.Path, "/Music/", "/Music/x/../", 1),
		strings.Replace(tr.Media.Path, "/Music/", "/Music//", 1),
		"Music/Track A.wav",
		filepath.ToSlash(s.Dir()) + "/" + DatabaseFile,
	}
	if runtime.GOOS == "windows" {
		forbidden = append(forbidden, filepath.FromSlash(tr.Media.Path)) // backslashes
	}
	for _, p := range forbidden {
		if f, err := s.OpenMedia(ctx, p); !errors.Is(err, library.ErrForbidden) {
			if f != nil {
				f.Close()
			}
			t.Errorf("OpenMedia(%q): %v, want ErrForbidden", p, err)
		}
	}

	// A library file that is empty or gone is not found.
	os.WriteFile(path, nil, 0o644)
	if _, err := s.OpenMedia(ctx, tr.Media.Path); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("empty file: %v, want ErrNotFound", err)
	}
	os.Remove(path)
	if _, err := s.OpenMedia(ctx, tr.Media.Path); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("missing file: %v, want ErrNotFound", err)
	}
	// A folder in its place is not a file either.
	os.Mkdir(path, 0o755)
	if _, err := s.OpenMedia(ctx, tr.Media.Path); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("folder: %v, want ErrNotFound", err)
	}
}

// Track reports the file's current size; Tracks the size seen by the last
// import or rescan.
func TestMediaSize(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.wav", wavFile(100))
	tr := importFile(t, s, path)
	if tr.Media.Size != int64(len(wavFile(100))) {
		t.Fatalf("size = %d", tr.Media.Size)
	}
	os.WriteFile(path, wavFile(300), 0o644)
	if got, _ := s.Track(ctx, tr.ID); got.Media.Size != int64(len(wavFile(300))) {
		t.Errorf("Track size = %d, want the current %d", got.Media.Size, len(wavFile(300)))
	}
	s.Rescan(ctx)
	if all, _ := s.Tracks(ctx); all[0].Media.Size != int64(len(wavFile(300))) {
		t.Errorf("Tracks size after rescan = %d", all[0].Media.Size)
	}
}

func TestRescan(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	mp3 := func(title string, seconds float64) []byte {
		return cat(id3v2(4, id3Text("TIT2", encUTF8, title), id3Text("TKEY", encUTF8, "Am")), mp3Audio(framesFor(seconds)))
	}
	changed := writeFile(t, dir, "changed.mp3", mp3("Before", 10))
	gone := writeFile(t, dir, "gone.mp3", mp3("Gone", 10))
	same := writeFile(t, dir, "same.mp3", mp3("Same", 10))
	for _, p := range []string{changed, gone, same} {
		importFile(t, s, p)
	}
	goneTrack := trackAt(t, s, gone)
	s.UpdateTrack(ctx, trackAt(t, s, changed).ID, func(tr *library.Track) { tr.Rating = 40 })

	// Nothing changed: nothing read.
	if res, err := s.Rescan(ctx); err != nil || res.Checked != 3 || res.Updated != 0 || res.Missing != 0 || len(res.Failed) != 0 {
		t.Fatalf("idle rescan = %+v, %v", res, err)
	}

	writeFile(t, dir, "changed.mp3", mp3("After", 20))
	os.Remove(gone)
	res, err := s.Rescan(ctx)
	if err != nil || res.Checked != 3 || res.Updated != 1 || res.Missing != 1 || res.Recovered != 0 {
		t.Fatalf("rescan = %+v, %v", res, err)
	}
	if got := trackAt(t, s, changed); got.Title != "After" || got.Length != 20 || got.Rating != 40 {
		t.Errorf("changed file: %+v", *got)
	}
	// The missing track is still listed (and loads fail) like in Engine DJ.
	if got, err := s.Track(ctx, goneTrack.ID); err != nil || got.Title != "Gone" {
		t.Errorf("missing track: %v, %v", got, err)
	}
	if _, err := s.OpenMedia(ctx, goneTrack.Media.Path); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("OpenMedia of a missing track: %v", err)
	}
	if files, _ := s.TrackFiles(ctx); !files[1].Missing || files[0].Missing || files[2].Missing {
		t.Errorf("missing flags: %v %v %v", files[0].Missing, files[1].Missing, files[2].Missing)
	}
	// Still gone: counted, not reported again.
	if res, _ := s.Rescan(ctx); res.Missing != 1 || res.Updated != 0 {
		t.Errorf("second rescan = %+v", res)
	}

	// Back (with the same bytes): read again and no longer missing.
	writeFile(t, dir, "gone.mp3", mp3("Gone Again", 10))
	if res, _ := s.Rescan(ctx); res.Updated != 1 || res.Recovered != 1 || res.Missing != 0 {
		t.Errorf("recovery rescan = %+v", res)
	}
	if got := trackAt(t, s, gone); got.Title != "Gone Again" {
		t.Errorf("recovered track: %+v", *got)
	}
	if st, _ := s.Stats(ctx); st.Missing != 0 {
		t.Errorf("stats after recovery: %+v", st)
	}

	// An emptied file counts as missing.
	os.WriteFile(same, nil, 0o644)
	if res, _ := s.Rescan(ctx); res.Missing != 1 {
		t.Errorf("empty file rescan = %+v", res)
	}
}

func TestRescanStopsWithContext(t *testing.T) {
	s := openStore(t, Options{})
	importFile(t, s, writeFile(t, t.TempDir(), "a.wav", wavFile(10)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := s.Rescan(ctx); !errors.Is(err, context.Canceled) || res.Checked != 0 {
		t.Errorf("cancelled rescan = %+v, %v", res, err)
	}
}

// A file whose modification time changed but not its size is read again.
func TestRescanSeesModificationTime(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "One")), mp3Audio(100)))
	importFile(t, s, path)
	writeFile(t, filepath.Dir(path), "a.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "Two")), mp3Audio(100)))
	later := time.Now().Add(time.Hour)
	os.Chtimes(path, later, later)
	if res, _ := s.Rescan(ctx); res.Updated != 1 {
		t.Errorf("rescan = %+v", res)
	}
	if got := trackAt(t, s, path); got.Title != "Two" {
		t.Errorf("title %q", got.Title)
	}
}
