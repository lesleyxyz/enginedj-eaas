package audioinfo

import (
	"strings"
	"testing"
	"time"
)

// riffChunk is a little-endian RIFF chunk, padded to an even size.
func riffChunk(id string, body []byte) []byte {
	c := cat([]byte(id), u32le(uint32(len(body))), body)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

func riffFile(form string, chunks ...[]byte) []byte {
	body := cat(append([][]byte{[]byte("WAVE")}, chunks...)...)
	return cat([]byte(form), u32le(uint32(len(body))), body)
}

// fmtChunk is a WAVEFORMATEX body.
func fmtChunk(format, channels uint16, rate uint32, bits uint16) []byte {
	align := channels * bits / 8
	return cat(u16le(format), u16le(channels), u32le(rate), u32le(rate*uint32(align)), u16le(align), u16le(bits))
}

func TestWAVPCM(t *testing.T) {
	// 44.1 kHz stereo 16-bit: 1.5 s = 66150 frames of 4 bytes.
	data := riffFile("RIFF",
		riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 16)),
		riffChunk("data", zeros(66150*4)))
	expect(t, read(t, data), WAV, 1500*time.Millisecond, 44100, 2)
}

func TestWAVChunkOrderAndPadding(t *testing.T) {
	// An odd-sized LIST chunk (padded) and an unknown chunk before fmt;
	// data before fmt is still found.
	data := riffFile("RIFF",
		riffChunk("LIST", []byte("INFOISFT\x03\x00\x00\x00ab\x00")),
		riffChunk("data", zeros(48000*3)),
		riffChunk("junk", zeros(7)),
		riffChunk("fmt ", fmtChunk(wavePCM, 1, 48000, 24)))
	expect(t, read(t, data), WAV, time.Second, 48000, 1)
}

func TestWAVExtensibleFloat(t *testing.T) {
	// WAVE_FORMAT_EXTENSIBLE with a KSDATAFORMAT_SUBTYPE_IEEE_FLOAT GUID.
	ext := cat(fmtChunk(waveExtensible, 2, 96000, 32), u16le(22), u16le(32), u32le(3),
		u16le(waveIEEEFloat), []byte("\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71"))
	data := riffFile("RIFF", riffChunk("fmt ", ext), riffChunk("data", zeros(96000*8/4)))
	expect(t, read(t, data), WAV, 250*time.Millisecond, 96000, 2)
}

func TestWAVCompressedUsesFact(t *testing.T) {
	// IMA ADPCM (0x11): frames come from the fact chunk, not the data size.
	fmtBody := cat(u16le(0x11), u16le(1), u32le(22050), u32le(11100), u16le(512), u16le(4), u16le(2), u16le(1017))
	data := riffFile("RIFF",
		riffChunk("fmt ", fmtBody),
		riffChunk("fact", u32le(44100)),
		riffChunk("data", zeros(1024)))
	expect(t, read(t, data), WAV, 2*time.Second, 22050, 1)

	// Without fact: data bytes / byte rate.
	data = riffFile("RIFF", riffChunk("fmt ", fmtBody), riffChunk("data", zeros(11100/2)))
	expect(t, read(t, data), WAV, 500*time.Millisecond, 22050, 1)
}

func TestRF64(t *testing.T) {
	// RF64/BW64 put the real sizes in ds64; the data chunk says 0xFFFFFFFF.
	frames := 4410
	audio := zeros(frames * 6) // stereo 24-bit
	ds64 := cat(u64le(0), u64le(uint64(len(audio))), u64le(uint64(frames)), u32le(0))
	for _, form := range []string{"RF64", "BW64"} {
		data := cat([]byte(form), u32le(0xFFFFFFFF), []byte("WAVE"),
			riffChunk("ds64", ds64),
			riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 24)),
			[]byte("data"), u32le(0xFFFFFFFF), audio)
		expect(t, read(t, data), WAV, 100*time.Millisecond, 44100, 2)
	}
}

func TestWAVTruncatedAndUnpatchedData(t *testing.T) {
	// A data chunk claiming more than the file holds is cut at the end.
	full := riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 2, 8000, 16)), riffChunk("data", zeros(8000*4)))
	expect(t, read(t, full[:len(full)-8000*2]), WAV, 500*time.Millisecond, 8000, 2)

	// Streaming writers leave 0xFFFFFFFF: everything after the header is audio.
	data := cat([]byte("RIFF"), u32le(0xFFFFFFFF), []byte("WAVE"),
		riffChunk("fmt ", fmtChunk(wavePCM, 1, 8000, 8)),
		[]byte("data"), u32le(0xFFFFFFFF), zeros(2000))
	expect(t, read(t, data), WAV, 250*time.Millisecond, 8000, 1)
}

func TestWAVErrors(t *testing.T) {
	for name, data := range map[string][]byte{
		"no fmt":     riffFile("RIFF", riffChunk("data", zeros(16))),
		"no data":    riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 16))),
		"short fmt":  riffFile("RIFF", riffChunk("fmt ", zeros(8)), riffChunk("data", zeros(4))),
		"zero rate":  riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 2, 0, 16)), riffChunk("data", zeros(4))),
		"cut header": riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 16)))[:20],
	} {
		if _, err := Read(strings.NewReader(string(data))); err == nil || strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want a wav error", name, err)
		}
	}
}
