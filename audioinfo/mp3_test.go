package audioinfo

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Frame headers used below (sync 0xFF plus three bytes).
var (
	mpeg1L3Stereo128k = []byte{0xFF, 0xFB, 0x90, 0x00} // 44.1 kHz, 417-byte frames
	mpeg1L3CRC128k    = []byte{0xFF, 0xFA, 0x90, 0x00} // same with CRC
	mpeg2L3Mono64k    = []byte{0xFF, 0xF3, 0x80, 0xC0} // 22.05 kHz, 208-byte frames
	mpeg25L3Mono8k    = []byte{0xFF, 0xE3, 0x18, 0xC0} // 8 kHz, 72-byte frames
	mpeg1L2Stereo256k = []byte{0xFF, 0xFD, 0xC4, 0x00} // 48 kHz, 768-byte frames
	mpeg1L1Stereo128k = []byte{0xFF, 0xFF, 0x40, 0x00} // 44.1 kHz, 136-byte frames
)

// frame is a header followed by zeros up to length bytes; tail (a VBR
// header) is written at offset at.
func frame(header []byte, length, at int, tail []byte) []byte {
	f := cat(header, zeros(length-len(header)))
	copy(f[at:], tail)
	return f
}

func frames(header []byte, length, n int) []byte {
	return []byte(strings.Repeat(string(frame(header, length, 0, nil)), n))
}

func xing(tag string, frameCount uint32) []byte {
	return cat([]byte(tag), u32be(0x3), u32be(frameCount), u32be(123456))
}

func TestMPEGFrameHeaders(t *testing.T) {
	for _, tc := range []struct {
		header                         []byte
		mpeg1                          bool
		layer, bitrate, rate, channels int
		length, samples                int
	}{
		{mpeg1L3Stereo128k, true, 3, 128000, 44100, 2, 417, 1152},
		{[]byte{0xFF, 0xFB, 0x92, 0x00}, true, 3, 128000, 44100, 2, 418, 1152}, // padded
		{mpeg2L3Mono64k, false, 3, 64000, 22050, 1, 208, 576},
		{mpeg25L3Mono8k, false, 3, 8000, 8000, 1, 72, 576},
		{mpeg1L2Stereo256k, true, 2, 256000, 48000, 2, 768, 1152},
		{mpeg1L1Stereo128k, true, 1, 128000, 44100, 2, 136, 384},
	} {
		fr, ok := parseMPEGFrame(tc.header)
		if !ok || fr.mpeg1 != tc.mpeg1 || fr.layer != tc.layer || fr.bitrate != tc.bitrate || fr.rate != tc.rate ||
			fr.channels != tc.channels || fr.length != tc.length || fr.samples != tc.samples {
			t.Errorf("% x: got %+v (ok %v)", tc.header, fr, ok)
		}
	}
	for _, bad := range [][]byte{
		{0xFF, 0xEB, 0x90, 0x00}, // reserved version
		{0xFF, 0xF9, 0x90, 0x00}, // reserved layer (ADTS)
		{0xFF, 0xFB, 0x00, 0x00}, // free format
		{0xFF, 0xFB, 0xF0, 0x00}, // bad bit rate
		{0xFF, 0xFB, 0x9C, 0x00}, // reserved sample rate
		{0xFE, 0xFB, 0x90, 0x00}, // no sync
		{0xFF, 0xFB, 0x90},       // short
	} {
		if fr, ok := parseMPEGFrame(bad); ok {
			t.Errorf("% x accepted as %+v", bad, fr)
		}
	}
}

func TestMP3ConstantBitRate(t *testing.T) {
	// An ID3v2 tag before and ID3v1 + APEv2 tags after the audio are not
	// counted: 100 frames of 417 bytes at 128 kbit/s.
	ape := cat([]byte("APETAGEX"), u32le(2000), u32le(20+32), u32le(1), u32le(1<<31|1<<29), zeros(8))
	apeFooter := cat([]byte("APETAGEX"), u32le(2000), u32le(20+32), u32le(1), u32le(1<<31), zeros(8))
	id3v1 := cat([]byte("TAG"), zeros(125))
	data := cat(id3v2Tag(1000, false), frames(mpeg1L3Stereo128k, 417, 100), ape, zeros(20), apeFooter, id3v1)
	expect(t, read(t, data), MP3, seconds(100*417*8, 128000), 44100, 2)
}

func TestMP3XingAndInfo(t *testing.T) {
	for _, tag := range []string{"Xing", "Info"} {
		// MPEG-1 stereo: the tag follows 32 bytes of side information.
		data := cat(frame(mpeg1L3Stereo128k, 417, 4+32, xing(tag, 1000)), frames(mpeg1L3Stereo128k, 417, 3))
		expect(t, read(t, data), MP3, seconds(1000*1152, 44100), 44100, 2)
	}
	// With a CRC the tag moves two bytes further.
	data := cat(frame(mpeg1L3CRC128k, 417, 4+2+32, xing("Xing", 10)), frames(mpeg1L3CRC128k, 417, 1))
	expect(t, read(t, data), MP3, seconds(10*1152, 44100), 44100, 2)

	// MPEG-2 mono: 9 bytes of side information, 576 samples per frame.
	data = cat(id3v2Tag(64, true), frame(mpeg2L3Mono64k, 208, 4+9, xing("Xing", 500)), frames(mpeg2L3Mono64k, 208, 2))
	expect(t, read(t, data), MP3, seconds(500*576, 22050), 22050, 1)

	// A Xing header without the frame-count flag falls back to the bit rate.
	noCount := cat([]byte("Xing"), u32be(0x2), u32be(99999))
	data = cat(frame(mpeg1L3Stereo128k, 417, 36, noCount), frames(mpeg1L3Stereo128k, 417, 9))
	expect(t, read(t, data), MP3, seconds(10*417*8, 128000), 44100, 2)
}

func TestMP3VBRI(t *testing.T) {
	vbri := cat([]byte("VBRI"), u16be(1), u16be(576), u16be(75), u32be(2000*400), u32be(2000))
	data := cat(frame(mpeg1L3Stereo128k, 417, 36, vbri), frames(mpeg1L3Stereo128k, 417, 2))
	expect(t, read(t, data), MP3, seconds(2000*1152, 44100), 44100, 2)
}

func TestMP3OtherLayersAndVersions(t *testing.T) {
	expect(t, read(t, frames(mpeg1L2Stereo256k, 768, 10)), MP3, seconds(10*768*8, 256000), 48000, 2)
	expect(t, read(t, frames(mpeg1L1Stereo128k, 136, 50)), MP3, seconds(50*136*8, 128000), 44100, 2)
	expect(t, read(t, frames(mpeg25L3Mono8k, 72, 20)), MP3, 1440*time.Millisecond, 8000, 1)
}

func TestMP3FindsFirstRealFrame(t *testing.T) {
	// Leading junk and a lone false sync are skipped: a frame only counts
	// when the next frame header follows it.
	junk := cat(zeros(50), mpeg1L3Stereo128k, zeros(30))
	data := cat(junk, frames(mpeg1L3Stereo128k, 417, 4))
	expect(t, read(t, data), MP3, seconds(4*417*8, 128000), 44100, 2)

	// A single frame that ends exactly at the end of the data is accepted.
	expect(t, read(t, frames(mpeg1L3Stereo128k, 417, 1)), MP3, seconds(417*8, 128000), 44100, 2)
}

func TestMP3NotFound(t *testing.T) {
	for name, data := range map[string][]byte{
		"text":           []byte(strings.Repeat("not audio at all ", 100)),
		"adts":           cat([]byte{0xFF, 0xF1, 0x50, 0x80, 0x2A, 0xFF, 0xFC}, zeros(400)),
		"truncated sync": cat(zeros(10), mpeg1L3Stereo128k, zeros(100)),
		"id3 only":       id3v2Tag(100, false),
	} {
		_, err := Read(strings.NewReader(string(data)))
		var unsupported *UnsupportedFormatError
		if !errors.As(err, &unsupported) {
			t.Errorf("%s: err = %v, want UnsupportedFormatError", name, err)
		}
	}
}

// Free-format streams (bit rate index 0) give no frame length in their
// headers: it is the distance to the next frame header, and the duration
// follows from the frame count the audio size implies (or a Xing header).
func TestMP3FreeFormat(t *testing.T) {
	free44k := []byte{0xFF, 0xFB, 0x00, 0x00}       // MPEG-1 layer III, 44.1 kHz stereo, free format
	free44kPadded := []byte{0xFF, 0xFB, 0x02, 0x00} // the same with a padding byte
	free22kMono := []byte{0xFF, 0xF3, 0x00, 0xC0}   // MPEG-2 layer III, 22.05 kHz mono

	// About 400 kbit/s, a rate no table holds: 1306-byte frames.
	expect(t, read(t, frames(free44k, 1306, 100)), MP3, seconds(100*1152, 44100), 44100, 2)
	// Padded frames are one byte longer; as with a constant bit rate, the
	// bytes count at the rate the unpadded length implies.
	mixed := cat(frame(free44kPadded, 1307, 0, nil), frames(free44k, 1306, 2), frame(free44kPadded, 1307, 0, nil), frames(free44k, 1306, 6))
	expect(t, read(t, mixed), MP3, seconds(float64(len(mixed))/1306*1152, 44100), 44100, 2)
	expect(t, read(t, cat(id3v2Tag(300, false), frames(free22kMono, 500, 40))), MP3, seconds(40*576, 22050), 22050, 1)
	// A Xing header counts the frames itself.
	withXing := cat(frame(free44k, 1306, 4+32, xing("Xing", 5000)), frames(free44k, 1306, 3))
	expect(t, read(t, withXing), MP3, seconds(5000*1152, 44100), 44100, 2)

	// A free-format header that no other one follows is not audio.
	for name, data := range map[string][]byte{
		"lone header":  cat(free44k, zeros(3000)),
		"inconsistent": cat(frame(free44k, 1306, 0, nil), frame(free44k, 900, 0, nil), zeros(2000)),
	} {
		var unsupported *UnsupportedFormatError
		if _, err := Read(strings.NewReader(string(data))); !errors.As(err, &unsupported) {
			t.Errorf("%s: err = %v, want UnsupportedFormatError", name, err)
		}
	}
}
