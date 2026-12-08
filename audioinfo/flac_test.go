package audioinfo

import (
	"strings"
	"testing"
	"time"
)

// streamInfo is a STREAMINFO body: block and frame sizes, then sample rate
// (20 bits), channels-1 (3), bits per sample-1 (5) and total samples (36).
func streamInfo(rate uint32, channels, bits int, samples uint64) []byte {
	packed := uint64(rate)<<44 | uint64(channels-1)<<41 | uint64(bits-1)<<36 | samples
	return cat(u16be(4096), u16be(4096), zeros(3), zeros(3), u64be(packed), zeros(16))
}

// flacBlock is a metadata block header plus body.
func flacBlock(typ byte, last bool, body []byte) []byte {
	if last {
		typ |= 0x80
	}
	n := len(body)
	return cat([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n)}, body)
}

func TestFLAC(t *testing.T) {
	data := cat([]byte("fLaC"),
		flacBlock(0, false, streamInfo(44100, 2, 16, 441000)),
		flacBlock(4, true, cat(u32le(0), u32le(0))), // empty VORBIS_COMMENT
		[]byte{0xFF, 0xF8, 0x69, 0x08})              // start of a frame
	expect(t, read(t, data), FLAC, 10*time.Second, 44100, 2)
}

func TestFLACWideFields(t *testing.T) {
	// 192 kHz needs all 20 rate bits; 8 channels and a sample count above
	// 32 bits exercise the other packed fields.
	samples := uint64(1)<<33 + 96000
	data := cat([]byte("fLaC"), flacBlock(0, true, streamInfo(192000, 8, 24, samples)))
	expect(t, read(t, data), FLAC, seconds(float64(samples), 192000), 192000, 8)
}

func TestFLACUnknownLengthAndID3Prefix(t *testing.T) {
	// Some taggers put an ID3v2 tag before "fLaC"; total samples 0 means
	// the encoder did not know the length.
	data := cat(id3v2Tag(300, false), []byte("fLaC"), flacBlock(0, true, streamInfo(48000, 1, 16, 0)))
	expect(t, read(t, data), FLAC, 0, 48000, 1)
}

func TestFLACErrors(t *testing.T) {
	for name, data := range map[string][]byte{
		"padding first": cat([]byte("fLaC"), flacBlock(1, false, zeros(10)), flacBlock(0, true, streamInfo(44100, 2, 16, 1))),
		"short block":   cat([]byte("fLaC"), flacBlock(0, true, zeros(20))),
		"truncated":     cat([]byte("fLaC"), flacBlock(0, true, streamInfo(44100, 2, 16, 1)))[:20],
		"zero rate":     cat([]byte("fLaC"), flacBlock(0, true, streamInfo(0, 2, 16, 1))),
	} {
		if _, err := Read(strings.NewReader(string(data))); err == nil || strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want a flac error", name, err)
		}
	}
}
