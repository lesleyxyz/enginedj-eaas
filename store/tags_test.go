package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"testing"

	"enginedj-eaas/library"
)

// readTagsOf runs readTags over data, failing the test on a panic.
func readTagsOf(t *testing.T, data []byte) (fileTags, error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("readTags panicked: %v", p)
		}
	}()
	return readTags(bytes.NewReader(data), int64(len(data)))
}

// dhowden/tag recurses once per container atom header: a file made of
// nested headers must not exhaust the stack (a fatal error, which no
// recover catches). The stack limit is lowered so that the unguarded
// recursion over this 8 MB file would overflow it.
func TestDeeplyNestedMP4AtomsAreRefused(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	moov := box("moov")
	nested := bytes.Repeat(moov, 1<<20)
	data := cat(box("ftyp", []byte("M4A "), u32be(0)), nested)
	if tags, _ := readTagsOf(t, data); tags.title != "" || tags.picture != nil {
		t.Errorf("tags %+v from nested atoms", tags)
	}
	// The guard only stops reads after many container names: a normal file
	// still reads (and the guard passes its data through untouched).
	normal := m4aFile(3, false, ilstItem("\xa9nam", 1, []byte("Fine")), ilstItem("\xa9ART", 1, []byte("Artist")))
	if tags, err := readTagsOf(t, normal); err != nil || tags.title != "Fine" || tags.artist != "Artist" {
		t.Errorf("normal file: %+v, %v", tags, err)
	}
	g := &mp4Guard{ReadSeeker: bytes.NewReader(nested)}
	if got, err := io.ReadAll(g); !errors.Is(err, errMP4TooDeep) || len(got) >= len(nested) {
		t.Errorf("guard read %d of %d bytes, %v", len(got), len(nested), err)
	}
}

// hugePicture is a FLAC picture structure whose data length claims 4 GiB.
func hugePicture() []byte {
	b := flacPictureBody("image/jpeg", []byte("tiny"))
	copy(b[len(b)-4-4:], u32be(0xFFFFFFF0))
	return b
}

func TestDamagedPictureLengthsAreRefused(t *testing.T) {
	pictureComment := func(pic []byte) string { return "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(pic) }
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"FLAC picture block", flacFile(1, vorbisComments("TITLE=x"), hugePicture())},
		{"FLAC comment picture", flacFile(1, vorbisComments("TITLE=x", pictureComment(hugePicture())), nil)},
		{"FLAC comment count", flacFile(1, cat(u32le(6), []byte("tester"), u32le(0xFFFFFFFF), u32le(3), []byte("A=b")), nil)},
		{"FLAC block past the end", cat([]byte("fLaC"), flacBlock(6, true, flacPictureBody("image/png", testPNG(t, 4, 4)))[:40])},
		{"Ogg comment picture", oggVorbisFile(vorbisComments("TITLE=x", pictureComment(hugePicture())))},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		tags, err := readTagsOf(t, tc.data)
		runtime.ReadMemStats(&after)
		if err == nil || tags.title != "" {
			t.Errorf("%s: %+v, %v; want refused tags", tc.name, tags, err)
		}
		if n := after.TotalAlloc - before.TotalAlloc; n > 32<<20 {
			t.Errorf("%s: reading tags allocated %d bytes", tc.name, n)
		}
	}
}

func TestPicturesInVorbisComments(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	pic := flacPictureBody("image/png", testPNG(t, 12, 12))
	path := writeFile(t, t.TempDir(), "pic.ogg", oggVorbisFile(vorbisComments("TITLE=With Art",
		"METADATA_BLOCK_PICTURE="+base64.StdEncoding.EncodeToString(pic))))
	got := importFile(t, s, path)
	if got.Title != "With Art" || got.ArtworkID == "" {
		t.Fatalf("track = %+v", *got)
	}
	art, _ := s.Artwork(ctx, got.ArtworkID)
	if want, _ := thumbnail(testPNG(t, 12, 12)); !bytes.Equal(art, want) {
		t.Error("artwork is not the embedded picture")
	}
}

// Ogg comment packets spanning several pages are reassembled.
func TestOggPictureCheckSpansPages(t *testing.T) {
	comments := vorbisComments("TITLE=Long", "PAD="+string(bytes.Repeat([]byte("x"), 70000)))
	packet := cat([]byte("\x03vorbis"), comments, []byte{1})
	// Split the packet over two pages: 255-byte segments, continued flag.
	first, rest := packet[:255*255], packet[255*255:]
	page1 := oggPage(1, 0, first)
	// oggPage laces a complete packet; make the first page end without a
	// terminating segment and the second continue it.
	page1 = cat(page1[:26], []byte{255}, bytes.Repeat([]byte{255}, 255), first)
	page1 = fixCRC(page1)
	page2 := fixCRC(setFlags(oggPage(2, 1, rest), 1))
	ident := oggPage(0, 2, cat([]byte("\x01vorbis"), u32le(0), []byte{2}, u32le(44100), zeros(12), []byte{0xB8, 1}))
	data := cat(ident, page1, page2)
	if !oggPicturesOK(bytes.NewReader(data), int64(len(data))) {
		t.Error("a valid multi-page comment packet was refused")
	}
	tags, err := readTagsOf(t, data)
	if err != nil || tags.title != "Long" {
		t.Errorf("tags = %+v, %v", tags, err)
	}
}

func setFlags(page []byte, flags byte) []byte {
	page[5] = flags
	return page
}

// fixCRC recomputes an Ogg page checksum.
func fixCRC(page []byte) []byte {
	copy(page[22:26], zeros(4))
	var crc uint32
	for _, b := range page {
		crc = crc<<8 ^ oggCRCTable[byte(crc>>24)^b]
	}
	copy(page[22:26], u32le(crc))
	return page
}

// taggedSamples are files with tags of every kind readTags handles.
func taggedSamples(t *testing.T) map[string][]byte {
	art := testJPEG(t, 16, 16)
	return map[string][]byte{
		"id3v2.4": cat(id3v2(4, id3Text("TIT2", encUTF8, "T"), id3Text("TKEY", encUTF8, "Am"), id3CommentFrame("COMM", encUTF8, "", "c"),
			id3Picture("image/jpeg", 3, art)), mp3Audio(50)),
		"id3v2.3": cat(id3v2(3, id3Text("TIT2", encUTF16, "Ü"), id3Text("TBPM", encLatin1, "120")), mp3Audio(50)),
		"id3v2.2": cat(id3v2(2, id3Text("TT2", encLatin1, "T"), id3v22Picture("JPG", art)), mp3Audio(50)),
		"flac":    flacFile(1, vorbisComments("TITLE=T", "BPM=120"), flacPictureBody("image/jpeg", art)),
		"ogg":     oggVorbisFile(vorbisComments("TITLE=T", "METADATA_BLOCK_PICTURE="+base64.StdEncoding.EncodeToString(flacPictureBody("image/jpeg", art)))),
		"m4a": m4aFile(1, false, ilstItem("\xa9nam", 1, []byte("T")), ilstItem("tmpo", 21, u16be(120)),
			mp4Freeform("initialkey", "Am"), ilstItem("covr", 13, art)),
		"wav":  wavFile(10, infoList("INAM", "T"), riffChunk("id3 ", id3v2(3, id3Text("TIT2", encLatin1, "T")))),
		"aiff": aiffFile(100, id3v2(4, id3Text("TIT2", encUTF8, "T"))),
	}
}

func TestTruncatedTagsNeverPanic(t *testing.T) {
	for name, data := range taggedSamples(t) {
		if tags, err := readTagsOf(t, data); err != nil || tags.title == "" {
			t.Errorf("%s: %+v, %v", name, tags, err)
		}
		for n := range len(data) {
			readTagsOf(t, data[:n])
		}
	}
}

func TestCorruptTagsNeverPanic(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	extremes := [][]byte{u32be(0), u32be(0xFFFFFFFF), u32be(0x7FFFFFFF), u32le(0xFFFFFFF0), {0x7F, 0x7F, 0x7F, 0x7F}}
	for name, data := range taggedSamples(t) {
		for i := 0; i < 400; i++ {
			mutated := bytes.Clone(data)
			for k := 1 + rng.IntN(3); k > 0; k-- {
				at := rng.IntN(len(mutated))
				if rng.IntN(2) == 0 {
					mutated[at] = byte(rng.Uint32())
				} else if at+4 <= len(mutated) {
					copy(mutated[at:], extremes[rng.IntN(len(extremes))])
				}
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			tags, _ := readTagsOf(t, mutated)
			runtime.ReadMemStats(&after)
			if n := after.TotalAlloc - before.TotalAlloc; n > 64<<20 {
				t.Fatalf("%s mutation %d: reading tags allocated %d bytes", name, i, n)
			}
			if tags.key != library.NoKey && (tags.key < 0 || tags.key > 23) {
				t.Fatalf("%s mutation %d: key %d", name, i, tags.key)
			}
		}
	}
}

func TestParseBPMAndYear(t *testing.T) {
	for in, want := range map[string]float64{"128": 128, "127.98": 127.98, "127,5": 127.5, " 90 BPM": 90, "0": 0, "-5": 0, "1000": 0, "fast": 0, "": 0} {
		got, ok := parseBPM(in)
		if ok != (want != 0) || got != want {
			t.Errorf("parseBPM(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for in, want := range map[string]int{"2019": 2019, "2019-05-01": 2019, "2019-05": 2019, "19": 0, "abcd": 0, "": 0, " 1999 ": 1999} {
		if got := leadingYear(in); got != want {
			t.Errorf("leadingYear(%q) = %d, want %d", in, got, want)
		}
	}
}

// An RF64 (or BW64) file announces its data chunk with the size 0xFFFFFFFF
// and keeps the real size in its ds64 chunk: the chunks after the audio
// (tags written after recording) must still be found.
func TestRF64TagsAfterUnsizedDataChunk(t *testing.T) {
	format := cat(u16le(1), u16le(2), u32le(1000), u32le(4000), u16le(4), u16le(16))
	ds64 := riffChunk("ds64", cat(u32le(0), u32le(0), u32le(4001), u32le(0), u32le(0), u32le(0), u32le(0)))
	data := cat([]byte("data"), u32le(0xFFFFFFFF), zeros(4001), []byte{0}) // odd size: padded
	for _, magic := range []string{"RF64", "BW64"} {
		body := cat([]byte("WAVE"), ds64, riffChunk("fmt ", format), data,
			infoList("IART", "Field Recorder"), riffChunk("id3 ", id3v2(4, id3Text("TIT2", encUTF8, "Take 1"))))
		file := cat([]byte(magic), u32le(0xFFFFFFFF), body)
		tags, err := readTagsOf(t, file)
		if err != nil || tags.title != "Take 1" || tags.artist != "Field Recorder" {
			t.Errorf("%s: %+v, %v", magic, tags, err)
		}
	}
}
