package store

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"enginedj-eaas/library"

	"github.com/google/go-cmp/cmp"
)

// want is the metadata a test expects from an import.
type want struct {
	title, artist, album, genre, comment, composer, label, remixer string
	year, length                                                   int
	bpm                                                            float64
	key                                                            library.Key
	artwork                                                        bool
}

func checkTrack(t *testing.T, name string, got *library.Track, w want) {
	t.Helper()
	if got.Title != w.title || got.Artist != w.artist || got.Album != w.album || got.Genre != w.genre ||
		got.Comment != w.comment || got.Composer != w.composer || got.Label != w.label || got.Remixer != w.remixer ||
		got.Year != w.year || got.Length != w.length || bpmOf(got) != w.bpm || got.Key != w.key || (got.ArtworkID != "") != w.artwork {
		t.Errorf("%s:\n got %+v (bpm %v)\nwant %+v", name, *got, bpmOf(got), w)
	}
}

func TestImportID3v24(t *testing.T) {
	s := openStore(t, Options{})
	tag := id3v2(4,
		id3Text("TIT2", encUTF8, "Señorita"), id3Text("TPE1", encUTF8, "Artist"), id3Text("TALB", encUTF8, "Album"),
		id3Text("TCON", encUTF8, "House"), id3CommentFrame("COMM", encUTF8, "", "Nice one"), id3Text("TCOM", encUTF8, "Writer"),
		id3Text("TDRC", encUTF8, "2019-05-01"), id3Text("TBPM", encUTF8, "128.5"), id3Text("TKEY", encUTF8, "Am"),
		id3Text("TPUB", encUTF8, "Label X"), id3Text("TPE4", encUTF8, "Remixer Y"),
		id3Picture("image/jpeg", 3, testJPEG(t, 64, 64)))
	path := writeFile(t, t.TempDir(), "v24.mp3", cat(tag, mp3Audio(framesFor(183))))
	got := importFile(t, s, path)
	checkTrack(t, "ID3v2.4", got, want{title: "Señorita", artist: "Artist", album: "Album", genre: "House", comment: "Nice one",
		composer: "Writer", label: "Label X", remixer: "Remixer Y", year: 2019, length: 183, bpm: 128.5, key: 1, artwork: true})
	if got.Filename != "v24.mp3" {
		t.Errorf("filename = %q", got.Filename)
	}
}

func TestImportID3v23UTF16(t *testing.T) {
	s := openStore(t, Options{})
	tag := id3v2(3,
		id3Text("TIT2", encUTF16, "Ünïcödé ♫"), id3Text("TPE1", encLatin1, "Café"), id3Text("TYER", encLatin1, "2001"),
		id3Text("TCON", encLatin1, "(13)"), id3Text("TBPM", encLatin1, "125"), id3Text("TKEY", encLatin1, "F#m"),
		id3CommentFrame("COMM", encLatin1, "iTunNORM", " 000001 000002"), id3CommentFrame("COMM", encUTF16, "", "Real comment"),
		id3Picture("image/png", 4, testPNG(t, 20, 20)), id3Picture("image/jpeg", 3, testJPEG(t, 30, 30)))
	path := writeFile(t, t.TempDir(), "v23.mp3", cat(tag, mp3Audio(framesFor(61))))
	got := importFile(t, s, path)
	checkTrack(t, "ID3v2.3", got, want{title: "Ünïcödé ♫", artist: "Café", genre: "Pop", comment: "Real comment",
		year: 2001, length: 61, bpm: 125, key: 7, artwork: true})
	// The front cover wins over the back cover listed first.
	art, _ := s.Artwork(context.Background(), got.ArtworkID)
	front, _ := thumbnail(testJPEG(t, 30, 30))
	if string(art) != string(front) {
		t.Error("artwork is not the front cover")
	}
}

func TestImportID3v22(t *testing.T) {
	s := openStore(t, Options{})
	tag := id3v2(2, id3Text("TT2", encLatin1, "Old"), id3Text("TP1", encLatin1, "Tagger"), id3Text("TBP", encLatin1, "100"),
		id3Text("TKE", encLatin1, "C"), id3Text("TPB", encLatin1, "Pub"), id3Text("TP4", encLatin1, "Mixer"),
		id3Text("TYE", encLatin1, "1999"), id3v22Picture("PNG", testPNG(t, 10, 10)))
	path := writeFile(t, t.TempDir(), "v22.mp3", cat(tag, mp3Audio(framesFor(10))))
	checkTrack(t, "ID3v2.2", importFile(t, s, path), want{title: "Old", artist: "Tagger", label: "Pub", remixer: "Mixer",
		year: 1999, length: 10, bpm: 100, key: 0, artwork: true})
}

func TestImportID3v1AndDamagedID3v2(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	v1 := writeFile(t, dir, "v1.mp3", cat(mp3Audio(framesFor(5)), id3v1("Title1", "Artist1", "Album1", "1987")))
	checkTrack(t, "ID3v1", importFile(t, s, v1), want{title: "Title1", artist: "Artist1", album: "Album1", year: 1987, length: 5, key: library.NoKey})

	// An ID3v2 header announcing frames that are not there: the ID3v1 tag
	// at the end is used instead.
	broken := cat([]byte("ID3\x03\x00\x00"), synchsafe(400), []byte("TIT2"), u32be(5000), zeros(10))
	damaged := writeFile(t, dir, "damaged.mp3", cat(broken, zeros(400), mp3Audio(framesFor(5)), id3v1("Fallback", "", "", "")))
	if got := importFile(t, s, damaged); got.Title != "Fallback" {
		t.Errorf("damaged ID3v2: title %q", got.Title)
	}
}

func TestImportFLAC(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	comments := vorbisComments("TITLE=Flac Title", "ARTIST=Flac Artist", "ALBUM=LP", "GENRE=Techno", "COMMENT=c1",
		"COMPOSER=Comp", "DATE=2018-03-04", "BPM=174", "INITIALKEY=10A", "LABEL=Lbl", "REMIXER=Rmx")
	path := writeFile(t, dir, "a.flac", flacFile(42, comments, flacPictureBody("image/jpeg", testJPEG(t, 40, 40))))
	checkTrack(t, "FLAC", importFile(t, s, path), want{title: "Flac Title", artist: "Flac Artist", album: "LP", genre: "Techno",
		comment: "c1", composer: "Comp", label: "Lbl", remixer: "Rmx", year: 2018, length: 42, bpm: 174, key: 5, artwork: true})

	// KEY and ORGANIZATION are the fallbacks; the artist is not a composer.
	other := writeFile(t, dir, "b.flac", flacFile(3, vorbisComments("title=lower case keys", "artist=A", "KEY=Dm", "ORGANIZATION=Org", "YEAR=2003"), nil))
	checkTrack(t, "FLAC fallbacks", importFile(t, s, other), want{title: "lower case keys", artist: "A", label: "Org", year: 2003, length: 3, key: 23})
}

func TestImportOggVorbis(t *testing.T) {
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.ogg", oggVorbisFile(vorbisComments("TITLE=Ogg", "ARTIST=Vorbis", "BPM=90", "INITIALKEY=Ebm")))
	// Ogg has no length reader: the length stays unknown (0).
	checkTrack(t, "Ogg", importFile(t, s, path), want{title: "Ogg", artist: "Vorbis", bpm: 90, key: 13})
}

func TestImportM4A(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	items := [][]byte{
		ilstItem("\xa9nam", 1, []byte("M4A Title")), ilstItem("\xa9ART", 1, []byte("M4A Artist")), ilstItem("\xa9alb", 1, []byte("Album")),
		ilstItem("\xa9gen", 1, []byte("Disco")), ilstItem("\xa9cmt", 1, []byte("Comment")), ilstItem("\xa9wrt", 1, []byte("Writer")),
		ilstItem("\xa9day", 1, []byte("2020-01-01T00:00:00Z")), ilstItem("tmpo", 21, u16be(126)),
		mp4Freeform("initialkey", "Ebm"), mp4Freeform("LABEL", "M4A Label"), mp4Freeform("REMIXER", "M4A Remixer"),
	}
	full := want{title: "M4A Title", artist: "M4A Artist", album: "Album", genre: "Disco", comment: "Comment", composer: "Writer",
		label: "M4A Label", remixer: "M4A Remixer", year: 2020, length: 95, bpm: 126, key: 13, artwork: true}

	path := writeFile(t, dir, "a.m4a", m4aFile(95, false, append(items, ilstItem("covr", 13, testJPEG(t, 32, 32)))...))
	checkTrack(t, "M4A", importFile(t, s, path), full)

	// Implicitly typed cover art makes dhowden/tag fail; a 64-bit mdat
	// before moov hides the atoms from it. The direct reader covers both.
	implicit := writeFile(t, dir, "implicit.m4a", m4aFile(95, false, append(items, ilstItem("covr", 0, testJPEG(t, 33, 33)))...))
	checkTrack(t, "M4A implicit cover", importFile(t, s, implicit), full)
	large := writeFile(t, dir, "large.m4a", m4aFile(95, true, append(items, ilstItem("covr", 14, testPNG(t, 34, 34)))...))
	checkTrack(t, "M4A 64-bit mdat", importFile(t, s, large), full)

	// A freeform BPM is used when there is no tmpo.
	bpmOnly := writeFile(t, dir, "bpm.m4a", m4aFile(1, false, mp4Freeform("BPM", "99.5")))
	if got := importFile(t, s, bpmOnly); bpmOf(got) != 99.5 || got.Title != "bpm" {
		t.Errorf("freeform BPM: bpm %v title %q", bpmOf(got), got.Title)
	}
}

func TestImportWAVAndAIFF(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	tag := id3v2(3, id3Text("TIT2", encLatin1, "Tagged WAV"), id3Text("TKEY", encLatin1, "5A"), id3Text("TBPM", encLatin1, "128"))
	// The ID3 chunk wins over INFO fields it also has; INFO fills the rest.
	path := writeFile(t, dir, "a.wav", wavFile(2900, infoList("INAM", "Info title", "IART", "Info artist", "ICRD", "2005"), riffChunk("id3 ", tag)))
	checkTrack(t, "WAV", importFile(t, s, path), want{title: "Tagged WAV", artist: "Info artist", year: 2005, length: 2, bpm: 128, key: 19})

	infoOnly := writeFile(t, dir, "b.wav", wavFile(1000, infoList("INAM", "Only Info", "IGNR", "Ambient", "ICMT", "note")))
	checkTrack(t, "WAV INFO", importFile(t, s, infoOnly), want{title: "Only Info", genre: "Ambient", comment: "note", length: 1, key: library.NoKey})

	aiff := writeFile(t, dir, "c.aiff", aiffFile(8000*3, id3v2(4, id3Text("TIT2", encUTF8, "AIFF Title"), id3Text("TKEY", encUTF8, "1d"))))
	checkTrack(t, "AIFF", importFile(t, s, aiff), want{title: "AIFF Title", length: 3, key: 0})
}

func TestImportTitleFallsBackToFileName(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	for name, data := range map[string][]byte{
		"No Tags Here.mp3":  mp3Audio(framesFor(7)),
		"Empty Title.flac":  flacFile(1, vorbisComments("TITLE=", "ARTIST=X"), nil),
		"garbage.m4a":       []byte("not really an mp4 file at all"),
		"dots.in.name.aiff": aiffFile(8000, []byte("not id3")),
	} {
		path := writeFile(t, dir, name, data)
		got := importFile(t, s, path)
		if want := strings.TrimSuffix(name, filepath.Ext(name)); got.Title != want || got.Key != library.NoKey {
			t.Errorf("%s: title %q key %d, want %q and no key", name, got.Title, got.Key, want)
		}
	}
}

func TestImportFolder(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	dir := t.TempDir()
	writeFile(t, dir, "a.MP3", mp3Audio(framesFor(3)))
	writeFile(t, dir, "Sub/b.wav", wavFile(1000))
	writeFile(t, dir, "Sub/Deeper/c.flac", flacFile(2, vorbisComments(), nil))
	writeFile(t, dir, "Sub/cover.jpg", testJPEG(t, 8, 8))
	writeFile(t, dir, "notes.txt", []byte("hello"))
	writeFile(t, dir, "empty.mp3", nil)
	writeFile(t, dir, "._a.MP3", []byte("resource fork"))
	writeFile(t, dir, ".hidden/d.mp3", mp3Audio(10))
	writeFile(t, dir, "$RECYCLE.BIN/e.mp3", mp3Audio(10))
	res, err := s.Import(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 3 || res.Updated != 0 || res.PlaylistsCreated != 0 || len(res.Failed) != 0 {
		t.Errorf("result = %+v", res)
	}
	reasons := map[string]string{}
	for _, issue := range res.Skipped {
		reasons[filepath.Base(issue.Path)] = issue.Reason
	}
	if reasons["notes.txt"] != "not an audio file" || reasons["cover.jpg"] != "not an audio file" ||
		reasons["empty.mp3"] != "empty file" || reasons["._a.MP3"] != "macOS resource fork" || len(reasons) != 4 {
		t.Errorf("skipped = %v", res.Skipped)
	}
	if lists, _ := s.Playlists(ctx); len(lists) != 0 {
		t.Errorf("playlists without FolderPlaylists: %v", lists)
	}
	tracks, _ := s.Tracks(ctx)
	var names []string
	for _, tr := range tracks {
		names = append(names, tr.Filename)
	}
	// Tree order, each folder's entries by name: "Sub" sorts before
	// "a.MP3", "Deeper" before "b.wav".
	if strings.Join(names, ",") != "c.flac,b.wav,a.MP3" {
		t.Errorf("collection order = %v", names)
	}

	// Again: every file is updated, nothing duplicated.
	res, err = s.Import(ctx, dir)
	if err != nil || res.Added != 0 || res.Updated != 3 {
		t.Errorf("re-import = %+v, %v", res, err)
	}
	if again, _ := s.Tracks(ctx); len(again) != 3 {
		t.Errorf("%d tracks after re-import", len(again))
	}

	// A single non-audio file is skipped; a missing path is an error.
	if res, err := s.Import(ctx, filepath.Join(dir, "notes.txt")); err != nil || len(res.Skipped) != 1 || res.Added != 0 {
		t.Errorf("non-audio file: %+v, %v", res, err)
	}
	if _, err := s.Import(ctx, filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing path: err = %v", err)
	}
}

func TestImportFolderPlaylists(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{FolderPlaylists: true})
	dir := t.TempDir()
	writeFile(t, dir, "root.wav", wavFile(100))
	writeFile(t, dir, "B/b1.wav", wavFile(100))
	writeFile(t, dir, "B/b2.wav", wavFile(100))
	writeFile(t, dir, "A/a1.wav", wavFile(100))
	writeFile(t, dir, "A/Inner/i1.wav", wavFile(100))
	writeFile(t, dir, "A/Inner/Deepest/x.wav", wavFile(100))
	writeFile(t, dir, "Empty/readme.txt", []byte("x"))
	res, err := s.Import(ctx, dir)
	if err != nil || res.Added != 6 || res.PlaylistsCreated != 4 {
		t.Fatalf("import = %+v, %v", res, err)
	}
	if got := tree(t, s); got != "A[Inner[Deepest[]]] B[]" {
		t.Errorf("tree = %q", got)
	}
	lists, _ := s.Playlists(ctx)
	if got := titles(t, s, lists[0].ID); got != "a1,i1,x" { // A: own track, then its descendants'
		t.Errorf("A lists %s", got)
	}
	if got := titles(t, s, lists[1].ID); got != "b1,b2" {
		t.Errorf("B lists %s", got)
	}

	// Re-importing reuses the playlists and does not duplicate members.
	res, err = s.Import(ctx, dir)
	if err != nil || res.PlaylistsCreated != 0 || res.Updated != 6 {
		t.Errorf("re-import = %+v, %v", res, err)
	}
	if got := titles(t, s, lists[1].ID); got != "b1,b2" {
		t.Errorf("B after re-import lists %s", got)
	}
	// Importing a sub-folder on its own mirrors what is below it, at the
	// root: a new "Inner" holding a new "Deepest".
	if res, _ := s.Import(ctx, filepath.Join(dir, "A")); res.PlaylistsCreated != 2 {
		t.Errorf("sub-folder import = %+v", res)
	}
	if got := tree(t, s); got != "A[Inner[Deepest[]]] B[] Inner[Deepest[]]" {
		t.Errorf("tree after sub-folder import = %q", got)
	}
}

// tree renders the playlist tree as "Title[children] …".
func tree(t *testing.T, s *Store) string {
	t.Helper()
	lists, err := s.Playlists(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var render func([]*library.Playlist) string
	render = func(ls []*library.Playlist) string {
		var parts []string
		for _, l := range ls {
			if l.Type == library.SmartList {
				parts = append(parts, l.Title+"*")
				continue
			}
			parts = append(parts, l.Title+"["+render(l.Children)+"]")
		}
		return strings.Join(parts, " ")
	}
	return render(lists)
}

// titles lists the titles of a plain playlist's tracks.
func titles(t *testing.T, s *Store, id string) string {
	t.Helper()
	ids, err := s.PlaylistTracks(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return titlesOf(t, s, ids)
}

func titlesOf(t *testing.T, s *Store, ids []library.TrackID) string {
	t.Helper()
	var out []string
	for _, id := range ids {
		tr, err := s.Track(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tr.Title)
	}
	return strings.Join(out, ",")
}

func TestReimportUpdatesInPlace(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	s.now = func() time.Time { return time.Unix(1700000000, 0) }
	dir := t.TempDir()
	path := writeFile(t, dir, "song.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "First"), id3Text("TKEY", encUTF8, "Am"),
		id3Text("TBPM", encUTF8, "120")), mp3Audio(framesFor(30))))
	first := importFile(t, s, path)
	if !first.DateAdded.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("date added = %v", first.DateAdded)
	}
	s.UpdateTrack(ctx, first.ID, func(tr *library.Track) { tr.Rating = 80 })
	s.UpdateTrackAnalysis(ctx, first.ID, library.AnalysisUpdate{BPM: ptr(121.5)})
	p, _ := s.CreatePlaylist(ctx, "", "P")
	s.AddToPlaylist(ctx, p, first.ID)

	// New tags without a key; later import time.
	s.now = func() time.Time { return time.Unix(1800000000, 0) }
	writeFile(t, dir, "song.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "Second"), id3Text("TBPM", encUTF8, "122")), mp3Audio(framesFor(40))))
	res, err := s.Import(ctx, path)
	if err != nil || res.Updated != 1 || res.Added != 0 {
		t.Fatalf("re-import = %+v, %v", res, err)
	}
	got, _ := s.Track(ctx, first.ID)
	// Tags and length are replaced; rating, date added, the analysed tempo,
	// the key (no tag replaces it) and playlist membership stay.
	if got.Title != "Second" || got.Length != 40 || got.Rating != 80 || !got.DateAdded.Equal(first.DateAdded) ||
		bpmOf(got) != 121.5 || got.Key != 1 || titles(t, s, p) != "Second" {
		t.Errorf("after re-import: %+v (bpm %v)", *got, bpmOf(got))
	}
}

func TestImportFolderLink(t *testing.T) {
	s := openStore(t, Options{})
	target := t.TempDir()
	writeFile(t, target, "a.wav", wavFile(10))
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("cannot create symbolic links here:", err)
	}
	if res, err := s.Import(context.Background(), link); err != nil || res.Added != 1 {
		t.Errorf("import through a link = %+v, %v", res, err)
	}
}

func TestImportStopsWithContext(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	for _, name := range []string{"a.wav", "b.wav", "c.wav"} {
		writeFile(t, dir, name, wavFile(10))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := s.Import(ctx, dir)
	if !errors.Is(err, context.Canceled) || res.Added != 0 {
		t.Errorf("cancelled import = %+v, %v", res, err)
	}
}

func TestImportPathForm(t *testing.T) {
	s := openStore(t, Options{})
	dir := t.TempDir()
	path := writeFile(t, dir, "Sub Dir/Track é.wav", wavFile(10))
	// A relative path is made absolute.
	t.Chdir(dir)
	got := importFile(t, s, filepath.Join("Sub Dir", "Track é.wav"))
	abs, _ := absPath(path)
	if got.Media.Path != filepath.ToSlash(abs) || strings.Contains(got.Media.Path, `\`) || !filepath.IsAbs(filepath.FromSlash(got.Media.Path)) {
		t.Errorf("Media.Path = %q, want %q", got.Media.Path, filepath.ToSlash(abs))
	}
	if vol := filepath.VolumeName(abs); vol != "" && vol != strings.ToUpper(vol) {
		t.Errorf("drive letter not upper-cased: %q", got.Media.Path)
	}
	if runtime.GOOS == "windows" {
		if p, _ := absPath(`c:\Music\x.mp3`); p != `C:\Music\x.mp3` {
			t.Errorf(`absPath(c:\Music\x.mp3) = %q`, p)
		}
	}
	if got.Media.Size != int64(len(wavFile(10))) {
		t.Errorf("Media.Size = %d", got.Media.Size)
	}
	files, _ := s.TrackFiles(context.Background())
	if !slices.ContainsFunc(files, func(f TrackFile) bool { return f.Path == abs }) {
		t.Errorf("stored path is not %q: %+v", abs, files)
	}
}

// ReadTrack gives backends of their own what Import reads from a file.
func TestReadTrack(t *testing.T) {
	dir := t.TempDir()
	cover := testJPEG(t, 300, 200)
	data := cat(id3v2(4, id3Text("TIT2", encUTF8, "Song"), id3Text("TPE1", encUTF8, "Artist"), id3Text("TCON", encUTF8, "House"),
		id3Text("TBPM", encUTF8, "126"), id3Text("TKEY", encUTF8, "Am"), id3Text("TPUB", encUTF8, "Label"),
		id3Text("TDRC", encUTF8, "2021"), id3Picture("image/jpeg", 3, cover)), mp3Audio(framesFor(42)))
	path := writeFile(t, dir, "Sub/Song.mp3", data)
	got, picture, err := ReadTrack(path)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := absPath(path)
	want := library.Track{Title: "Song", Artist: "Artist", Genre: "House", Label: "Label", Filename: "Song.mp3", Key: 1,
		Year: 2021, Length: 42, BPM: ptr(126.0), Media: library.Media{Path: filepath.ToSlash(abs), Size: int64(len(data))}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ReadTrack (-want +got):\n%s", diff)
	}
	if !bytes.Equal(picture, cover) {
		t.Errorf("picture: %d bytes, want the embedded %d", len(picture), len(cover))
	}

	// Untagged: the file name, an unknown key, no picture.
	plain, picture, err := ReadTrack(writeFile(t, dir, "plain.wav", wavFile(1500)))
	if err != nil || plain.Title != "plain" || plain.Key != library.NoKey || plain.Length != 1 || plain.BPM != nil || picture != nil {
		t.Errorf("untagged file: %+v, %d picture bytes, %v", plain, len(picture), err)
	}
	if _, _, err := ReadTrack(filepath.Join(dir, "missing.mp3")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	for _, p := range []string{writeFile(t, dir, "empty.mp3", nil), filepath.Join(dir, "Sub")} {
		if _, _, err := ReadTrack(p); err == nil {
			t.Errorf("ReadTrack(%s) succeeded", p)
		}
	}
}
