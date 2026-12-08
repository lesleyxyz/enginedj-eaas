package store

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enginedj-eaas/library"

	"golang.org/x/image/draw"
)

func TestFitInsideMatchesQt(t *testing.T) {
	// QSize::scaled(256, 256, Qt::KeepAspectRatio) with integer division.
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{1000, 500, 256, 128},
		{500, 1000, 128, 256},
		{300, 299, 256, 256}, // 256*300/299 = 256.85 -> 256: square
		{299, 300, 255, 256},
		{257, 257, 256, 256},
		{1200, 1200, 256, 256},
		{1920, 1080, 256, 144},
		{100000, 257, 256, 1}, // rounds to 0: at least 1
	} {
		if w, h := fitInside(tc.w, tc.h, 256); w != tc.wantW || h != tc.wantH {
			t.Errorf("fitInside(%d, %d) = %dx%d, want %dx%d", tc.w, tc.h, w, h, tc.wantW, tc.wantH)
		}
	}
}

func decodeJPEG(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "jpeg" {
		t.Fatalf("not a JPEG (%s): %v", format, err)
	}
	return img
}

// thumbnail scales only when both sides exceed 256 and always re-encodes
// as JPEG quality 25 (CatmullRom when scaling).
func TestThumbnail(t *testing.T) {
	for _, tc := range []struct {
		name         string
		data         []byte
		wantW, wantH int
	}{
		{"large jpeg", testJPEG(t, 1000, 500), 256, 128},
		{"large png", testPNG(t, 400, 600), 170, 256},
		{"one side small", testJPEG(t, 1000, 200), 1000, 200},
		{"other side small", testPNG(t, 256, 900), 256, 900},
		{"small", testJPEG(t, 120, 90), 120, 90},
		{"exactly 256", testPNG(t, 256, 256), 256, 256},
	} {
		got, err := thumbnail(tc.data)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		img := decodeJPEG(t, got)
		if b := img.Bounds(); b.Dx() != tc.wantW || b.Dy() != tc.wantH {
			t.Errorf("%s: %dx%d, want %dx%d", tc.name, b.Dx(), b.Dy(), tc.wantW, tc.wantH)
		}
		// Same bytes as the reference pipeline: decode, maybe scale, JPEG q25.
		src, _, _ := image.Decode(bytes.NewReader(tc.data))
		ref := src
		if b := src.Bounds(); b.Dx() > 256 && b.Dy() > 256 {
			dst := image.NewRGBA(image.Rect(0, 0, tc.wantW, tc.wantH))
			draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
			ref = dst
		}
		var want bytes.Buffer
		jpeg.Encode(&want, ref, &jpeg.Options{Quality: 25})
		if !bytes.Equal(got, want.Bytes()) {
			t.Errorf("%s: thumbnail differs from a quality 25 encoding", tc.name)
		}
	}
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"garbage": {[]byte("definitely not a picture"), "unknown format"},
		"gif":     {[]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), "unknown format"},
		"empty":   {nil, "unknown format"},
		"huge":    {hugePNGHeader(100000, 100000), "unsupported size"}, // refused before decoding
	} {
		if _, err := thumbnail(tc.data); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// hugePNGHeader is a PNG signature and IHDR claiming w x h pixels.
func hugePNGHeader(w, h uint32) []byte {
	ihdr := cat(u32be(w), u32be(h), []byte{8, 2, 0, 0, 0})
	return cat([]byte("\x89PNG\r\n\x1a\n"), u32be(13), []byte("IHDR"), ihdr, u32be(crc32.ChecksumIEEE(cat([]byte("IHDR"), ihdr))))
}

func TestArtworkStorage(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	cover := testJPEG(t, 600, 600)
	other := testPNG(t, 64, 32)
	mp3 := func(name string, art []byte) string {
		var frames []id3Frame
		if art != nil {
			frames = append(frames, id3Picture("image/jpeg", 3, art))
		}
		return writeFile(t, dir, name, cat(id3v2(3, frames...), mp3Audio(100)))
	}
	a := importFile(t, s, mp3("a.mp3", cover))
	b := importFile(t, s, mp3("b.mp3", cover))
	c := importFile(t, s, mp3("c.mp3", other))
	none := importFile(t, s, mp3("d.mp3", nil))
	bad := importFile(t, s, mp3("e.mp3", []byte("\xFF\xD8 broken jpeg")))

	if a.ArtworkID == "" || a.ArtworkID != b.ArtworkID || c.ArtworkID == "" || c.ArtworkID == a.ArtworkID {
		t.Errorf("artwork ids a=%q b=%q c=%q: the same picture must share one", a.ArtworkID, b.ArtworkID, c.ArtworkID)
	}
	if none.ArtworkID != "" || bad.ArtworkID != "" {
		t.Errorf("no or undecodable art: ids %q, %q", none.ArtworkID, bad.ArtworkID)
	}
	// Stored as Engine DJ 5.1.0 does: hash = SHA-1 of the embedded bytes.
	var hash []byte
	s.db.QueryRow(`SELECT hash FROM artwork WHERE id = ?`, a.ArtworkID).Scan(&hash)
	if sum := sha1.Sum(cover); !bytes.Equal(hash, sum[:]) {
		t.Errorf("hash = %x, want SHA-1 %x", hash, sum)
	}
	got, err := s.Artwork(ctx, a.ArtworkID)
	if want, _ := thumbnail(cover); err != nil || !bytes.Equal(got, want) {
		t.Errorf("Artwork: %d bytes, %v", len(got), err)
	}
	if b := decodeJPEG(t, got).Bounds(); b.Dx() != 256 || b.Dy() != 256 {
		t.Errorf("600x600 cover stored at %dx%d", b.Dx(), b.Dy())
	}
	for _, id := range []string{"", "x", "999", "-1"} {
		if _, err := s.Artwork(ctx, id); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("Artwork(%q): %v, want ErrNotFound", id, err)
		}
	}

	// Pictures nobody uses any more are deleted: a re-import with other art,
	// then removing the tracks.
	mp3("c.mp3", cover)
	if got := importFile(t, s, filepath.Join(dir, "c.mp3")); got.ArtworkID != a.ArtworkID {
		t.Errorf("re-imported c has artwork %q, want %q", got.ArtworkID, a.ArtworkID)
	}
	if _, err := s.Artwork(ctx, c.ArtworkID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unused artwork still served: %v", err)
	}
	for _, tr := range []*library.Track{a, b, c} {
		s.RemoveTrack(ctx, tr.ID)
	}
	if st, _ := s.Stats(ctx); st.Artwork != 0 {
		t.Errorf("%d artwork rows after removing every track using them", st.Artwork)
	}
}

// A picture stored at preparation time but collected before the track is
// written is rendered again inside the transaction.
func TestArtworkCollectedMeanwhile(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	cover := testJPEG(t, 50, 50)
	path := writeFile(t, dir, "a.mp3", cat(id3v2(3, id3Picture("image/jpeg", 3, cover)), mp3Audio(100)))
	first := importFile(t, s, path)
	m, err := s.readFile(ctx, path) // the hash exists: no thumbnail rendered
	if err != nil || m.picture == nil || m.picture.jpeg != nil {
		t.Fatalf("prepared picture = %+v, %v", m.picture, err)
	}
	s.RemoveTrack(ctx, first.ID) // collects the artwork
	os.Remove(path)
	var id int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		id, _, err = s.upsertTrack(ctx, tx, m)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := s.Track(ctx, s.trackID(id))
	if art, err := s.Artwork(ctx, tr.ArtworkID); err != nil || len(art) == 0 {
		t.Errorf("artwork after collection: %v", err)
	}
}

// A re-read file whose picture changed drops its old picture in the same
// transaction: a crash (or a Close) before the end of an import or rescan
// must not leave pictures nobody uses. A picture another track still uses
// stays.
func TestReplacedArtworkIsCollectedWithTheUpdate(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	mp3 := func(name string, art []byte) string {
		return writeFile(t, dir, name, cat(id3v2(3, id3Picture("image/jpeg", 3, art)), mp3Audio(100)))
	}
	shared, own, replacement := testJPEG(t, 20, 20), testJPEG(t, 30, 30), testJPEG(t, 40, 40)
	a := importFile(t, s, mp3("a.mp3", shared))
	importFile(t, s, mp3("b.mp3", shared))
	c := importFile(t, s, mp3("c.mp3", own))
	update := func(path string) {
		t.Helper()
		m, err := s.readFile(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		// Only the per-file transaction, as if the process stopped before
		// the import's last flush.
		if err := s.write(ctx, func(tx *sql.Tx) error { _, _, err := s.upsertTrack(ctx, tx, m); return err }); err != nil {
			t.Fatal(err)
		}
	}
	update(mp3("a.mp3", replacement))
	if _, err := s.Artwork(ctx, a.ArtworkID); err != nil {
		t.Errorf("picture still used by b was dropped: %v", err)
	}
	update(mp3("c.mp3", replacement))
	if _, err := s.Artwork(ctx, c.ArtworkID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("replaced picture of c is still stored: %v", err)
	}
	if st, _ := s.Stats(ctx); st.Artwork != 2 {
		t.Errorf("%d pictures stored, want 2 (shared, replacement)", st.Artwork)
	}
}
