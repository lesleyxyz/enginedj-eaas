package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"enginedj-eaas/library"
)

// Builders for the small, tagged audio files the tests import.

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
func u16be(v uint16) []byte      { return binary.BigEndian.AppendUint16(nil, v) }
func u32be(v uint32) []byte      { return binary.BigEndian.AppendUint32(nil, v) }
func u64be(v uint64) []byte      { return binary.BigEndian.AppendUint64(nil, v) }
func u16le(v uint16) []byte      { return binary.LittleEndian.AppendUint16(nil, v) }
func u32le(v uint32) []byte      { return binary.LittleEndian.AppendUint32(nil, v) }
func zeros(n int) []byte         { return make([]byte, n) }

func synchsafe(n int) []byte {
	return []byte{byte(n >> 21 & 0x7F), byte(n >> 14 & 0x7F), byte(n >> 7 & 0x7F), byte(n & 0x7F)}
}

// ---------------------------------------------------------------- ID3

// id3Frame is one ID3v2 frame.
type id3Frame struct {
	id   string
	body []byte
}

// ID3 text encodings.
const (
	encLatin1  = 0
	encUTF16   = 1 // with byte order mark
	encUTF8    = 3
	terminator = "\x00"
)

func encodeText(enc byte, s string) []byte {
	switch enc {
	case encLatin1:
		var out []byte
		for _, r := range s {
			out = append(out, byte(r)) // the tests only use runes below 256 here
		}
		return out
	case encUTF16:
		out := []byte{0xFF, 0xFE}
		for _, u := range utf16.Encode([]rune(s)) {
			out = binary.LittleEndian.AppendUint16(out, u)
		}
		return out
	}
	return []byte(s)
}

func textTerminator(enc byte) []byte {
	if enc == encUTF16 {
		return []byte{0, 0}
	}
	return []byte{0}
}

func id3Text(id string, enc byte, s string) id3Frame {
	return id3Frame{id, cat([]byte{enc}, encodeText(enc, s))}
}

func id3CommentFrame(id string, enc byte, desc, text string) id3Frame {
	return id3Frame{id, cat([]byte{enc}, []byte("eng"), encodeText(enc, desc), textTerminator(enc), encodeText(enc, text))}
}

// id3Picture is an APIC frame (v2.3/v2.4) of the given picture type
// (3 = front cover).
func id3Picture(mime string, picType byte, data []byte) id3Frame {
	return id3Frame{"APIC", cat([]byte{encLatin1}, []byte(mime+terminator), []byte{picType}, []byte(terminator), data)}
}

// id3v22Picture is a PIC frame (v2.2).
func id3v22Picture(format string, data []byte) id3Frame {
	return id3Frame{"PIC", cat([]byte{encLatin1}, []byte(format), []byte{3}, []byte(terminator), data)}
}

// id3v2 builds a tag of the given major version (2, 3 or 4) with padding.
func id3v2(version byte, frames ...id3Frame) []byte {
	var body []byte
	for _, f := range frames {
		body = append(body, f.id...)
		switch version {
		case 2:
			n := len(f.body)
			body = append(body, byte(n>>16), byte(n>>8), byte(n))
		case 3:
			body = append(body, u32be(uint32(len(f.body)))...)
			body = append(body, 0, 0)
		default:
			body = append(body, synchsafe(len(f.body))...)
			body = append(body, 0, 0)
		}
		body = append(body, f.body...)
	}
	body = append(body, zeros(32)...)
	return cat([]byte("ID3"), []byte{version, 0, 0}, synchsafe(len(body)), body)
}

// id3v1 is a 128-byte ID3v1 tag.
func id3v1(title, artist, album, year string) []byte {
	field := func(s string, n int) []byte { return append([]byte(s), zeros(n-len(s))...) }
	return cat([]byte("TAG"), field(title, 30), field(artist, 30), field(album, 30), field(year, 4), zeros(30), []byte{255})
}

// ---------------------------------------------------------------- MP3

// mp3Audio is MPEG-1 layer III at 128 kbit/s, 44.1 kHz stereo: a Xing
// frame announcing frameCount frames (1152 samples each) and two more.
func mp3Audio(frameCount uint32) []byte {
	header := []byte{0xFF, 0xFB, 0x90, 0x00}
	frame := func(tail []byte) []byte {
		f := cat(header, zeros(417-4))
		copy(f[4+32:], tail)
		return f
	}
	xing := cat([]byte("Xing"), u32be(1), u32be(frameCount))
	return cat(frame(xing), frame(nil), frame(nil))
}

// framesFor returns the Xing frame count of an MP3 lasting seconds.
func framesFor(seconds float64) uint32 { return uint32(seconds*44100/1152) + 1 }

// ---------------------------------------------------------------- WAV, AIFF

func riffChunk(id string, body []byte) []byte {
	c := cat([]byte(id), u32le(uint32(len(body))), body)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

// wavFile is 16-bit stereo PCM at 1 kHz lasting ms milliseconds, followed by
// extra chunks.
func wavFile(ms int, extra ...[]byte) []byte {
	format := cat(u16le(1), u16le(2), u32le(1000), u32le(4000), u16le(4), u16le(16))
	body := cat([]byte("WAVE"), riffChunk("fmt ", format), riffChunk("data", zeros(ms*4)), cat(extra...))
	return cat([]byte("RIFF"), u32le(uint32(len(body))), body)
}

// infoList is a LIST/INFO chunk.
func infoList(fields ...string) []byte {
	body := []byte("INFO")
	for i := 0; i+1 < len(fields); i += 2 {
		body = append(body, riffChunk(fields[i], []byte(fields[i+1]+terminator))...)
	}
	return riffChunk("LIST", body)
}

func aiffChunk(id string, body []byte) []byte {
	c := cat([]byte(id), u32be(uint32(len(body))), body)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

// aiffFile is mono 16-bit at 8 kHz lasting frames/8000 s with an ID3 chunk.
func aiffFile(frames uint32, id3 []byte) []byte {
	rate8000 := []byte{0x40, 0x0B, 0xFA, 0, 0, 0, 0, 0, 0, 0} // 80-bit extended 8000
	comm := cat(u16be(1), u32be(frames), u16be(16), rate8000)
	body := cat([]byte("AIFF"), aiffChunk("COMM", comm), aiffChunk("SSND", cat(zeros(8), zeros(int(frames)*2))), aiffChunk("ID3 ", id3))
	return cat([]byte("FORM"), u32be(uint32(len(body))), body)
}

// ---------------------------------------------------------------- FLAC, Vorbis comments

// vorbisComments is a Vorbis comment structure ("KEY=value" entries).
func vorbisComments(entries ...string) []byte {
	out := cat(u32le(6), []byte("tester"), u32le(uint32(len(entries))))
	for _, e := range entries {
		out = append(out, u32le(uint32(len(e)))...)
		out = append(out, e...)
	}
	return out
}

// flacPictureBody is a PICTURE block body (front cover).
func flacPictureBody(mime string, data []byte) []byte {
	return cat(u32be(3), u32be(uint32(len(mime))), []byte(mime), u32be(0), u32be(1), u32be(1), u32be(24), u32be(0),
		u32be(uint32(len(data))), data)
}

func flacBlock(typ byte, last bool, body []byte) []byte {
	if last {
		typ |= 0x80
	}
	n := len(body)
	return cat([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n)}, body)
}

// flacFile is a FLAC stream of seconds at 44.1 kHz stereo with comments and
// an optional picture.
func flacFile(seconds int, comments []byte, picture []byte) []byte {
	packed := uint64(44100)<<44 | uint64(1)<<41 | uint64(15)<<36 | uint64(seconds*44100)
	streamInfo := cat(u16be(4096), u16be(4096), zeros(6), u64be(packed), zeros(16))
	blocks := cat([]byte("fLaC"), flacBlock(0, false, streamInfo), flacBlock(4, picture == nil, comments))
	if picture != nil {
		blocks = append(blocks, flacBlock(6, true, picture)...)
	}
	return cat(blocks, []byte{0xFF, 0xF8, 0x69, 0x08}, zeros(64))
}

// ---------------------------------------------------------------- Ogg

var oggCRCTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

// oggPage wraps one complete packet (lacing included) in a page.
func oggPage(seq uint32, flags byte, packet []byte) []byte {
	var lacing []byte
	n := len(packet)
	for ; n >= 255; n -= 255 {
		lacing = append(lacing, 255)
	}
	lacing = append(lacing, byte(n))
	page := cat([]byte("OggS"), []byte{0, flags}, zeros(8), u32le(1), u32le(seq), u32le(0), []byte{byte(len(lacing))}, lacing, packet)
	var crc uint32
	for _, b := range page {
		crc = crc<<8 ^ oggCRCTable[byte(crc>>24)^b]
	}
	binary.LittleEndian.PutUint32(page[22:], crc)
	return page
}

// oggVorbisFile is the identification and comment headers of a Vorbis
// stream.
func oggVorbisFile(comments []byte) []byte {
	ident := cat([]byte("\x01vorbis"), u32le(0), []byte{2}, u32le(44100), u32le(0), u32le(128000), u32le(0), []byte{0xB8, 1})
	comment := cat([]byte("\x03vorbis"), comments, []byte{1})
	return cat(oggPage(0, 2, ident), oggPage(1, 0, comment), oggPage(2, 0, []byte("\x05vorbis")))
}

// ---------------------------------------------------------------- MP4

func box(typ string, payload ...[]byte) []byte {
	body := cat(payload...)
	return cat(u32be(uint32(8+len(body))), []byte(typ), body)
}

// ilstItem is an ilst entry with a data atom of the given class
// (1 text, 13 JPEG, 14 PNG, 21 integer, 0 implicit).
func ilstItem(typ string, class uint32, value []byte) []byte {
	return box(typ, box("data", u32be(class), u32be(0), value))
}

// mp4Freeform is a "----" item (mean com.apple.iTunes).
func mp4Freeform(name, value string) []byte {
	return box("----", box("mean", zeros(4), []byte("com.apple.iTunes")), box("name", zeros(4), []byte(name)),
		box("data", u32be(1), u32be(0), []byte(value)))
}

// m4aFile is an AAC track lasting seconds at 44.1 kHz stereo with iTunes
// metadata items; large puts a 64-bit mdat before the moov box.
func m4aFile(seconds int, large bool, items ...[]byte) []byte {
	entry := box("mp4a", zeros(6), u16be(1), zeros(8), u16be(2), u16be(16), zeros(4), u32be(44100<<16))
	trak := box("trak", box("mdia",
		box("mdhd", zeros(12), u32be(44100), u32be(uint32(seconds*44100)), zeros(4)),
		box("hdlr", zeros(8), []byte("soun"), zeros(13)),
		box("minf", box("stbl", box("stsd", zeros(4), u32be(1), entry)))))
	meta := box("meta", zeros(4), box("hdlr", zeros(8), []byte("mdir"), zeros(13)), box("ilst", items...))
	moov := box("moov", box("mvhd", zeros(12), u32be(1000), u32be(uint32(seconds*1000)), zeros(80)), trak, box("udta", meta))
	ftyp := box("ftyp", []byte("M4A "), u32be(0), []byte("M4A mp42isom"))
	if large {
		mdat := cat(u32be(1), []byte("mdat"), u64be(16+64), zeros(64))
		return cat(ftyp, mdat, moov)
	}
	return cat(ftyp, moov, box("mdat", zeros(64)))
}

// ---------------------------------------------------------------- pictures

func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((x + y) % 256), 255})
		}
	}
	return img
}

func testJPEG(t testing.TB, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, testImage(w, h), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func testPNG(t testing.TB, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, testImage(w, h)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// ---------------------------------------------------------------- fixtures

// writeFile creates dir/name (and its folders) with data and returns its
// path.
func writeFile(t testing.TB, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// openStore opens a new store in a temporary directory, closed at cleanup.
func openStore(t testing.TB, opts Options) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "store"), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// importFile imports one file and returns its track.
func importFile(t testing.TB, s *Store, path string) *library.Track {
	t.Helper()
	res, err := s.Import(context.Background(), path)
	if err != nil || res.Added+res.Updated != 1 {
		t.Fatalf("import %s: %+v, %v", path, res, err)
	}
	return trackAt(t, s, path)
}

// trackAt returns the track holding path.
func trackAt(t testing.TB, s *Store, path string) *library.Track {
	t.Helper()
	files, err := s.TrackFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := absPath(path)
	for _, f := range files {
		if strings.EqualFold(f.Path, abs) {
			return &f.Track
		}
	}
	t.Fatalf("no track for %s", path)
	return nil
}

func bpmOf(t *library.Track) float64 {
	if t.BPM == nil {
		return 0
	}
	return *t.BPM
}
