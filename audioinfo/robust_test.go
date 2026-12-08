package audioinfo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
	"time"
)

// sample is a small valid file of every kind Read supports. header is a
// lower bound of the bytes Read needs: every shorter prefix must fail.
type sample struct {
	name   string
	data   []byte
	format Format
	header int
}

func samples() []sample {
	wav := riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 2, 8000, 16)), riffChunk("data", zeros(800)))

	ds64 := cat(u64le(0), u64le(600), u64le(100), u32le(0))
	rf64 := cat([]byte("RF64"), u32le(0xFFFFFFFF), []byte("WAVE"), riffChunk("ds64", ds64),
		riffChunk("fmt ", fmtChunk(wavePCM, 2, 1000, 24)), []byte("data"), u32le(0xFFFFFFFF), zeros(600))

	aiff := aiffFile("AIFF", aiffChunk("COMM", commChunk(1, 500, 16, 1000)), aiffChunk("SSND", cat(u32be(0), u32be(0), zeros(1000))))
	aifc := aiffFile("AIFC", aiffChunk("FVER", u32be(0xA2805140)), aiffChunk("ANNO", []byte("odd")),
		aiffChunk("COMM", cat(commChunk(2, 250, 24, 1000), []byte("sowt\x03raw"))), aiffChunk("SSND", zeros(16)))

	flac := cat([]byte("fLaC"), flacBlock(0, false, streamInfo(1000, 2, 16, 1500)),
		flacBlock(4, true, cat(u32le(0), u32le(0))), []byte{0xFF, 0xF8, 0x69, 0x08})

	tag := id3v2Tag(40, false)
	cbr := cat(tag, frames(mpeg1L3Stereo128k, 417, 6))
	xingMP3 := cat(frame(mpeg1L3Stereo128k, 417, 36, xing("Xing", 300)), frames(mpeg1L3Stereo128k, 417, 2))
	vbri := cat([]byte("VBRI"), u16be(1), u16be(576), u16be(75), u32be(800), u32be(200))
	vbriMP3 := cat(frame(mpeg1L3Stereo128k, 417, 36, vbri), frames(mpeg1L3Stereo128k, 417, 2))

	mp4 := cat(ftyp(), box("moov", box("mvhd", timeHeader(0, 1000, 1500, 80)),
		trak("soun", 8000, 12000, 0, audioEntry("mp4a", 2, 8000<<16))), box("mdat", zeros(64)))
	mp4Large := cat(ftyp(), box64("mdat", zeros(32)), box("moov", box("mvhd", timeHeader(1, 1000, 0, 80)),
		trak("soun", 48000, 96000, 1, audioEntry("alac", 1, 48000<<16))))

	entryEnd := func(data []byte, typ string) int { return bytes.Index(data, []byte(typ)) + 4 + 28 }
	return []sample{
		{"wav", wav, WAV, 12 + 24 + 8},
		{"rf64", rf64, WAV, 12 + 36 + 24 + 8},
		{"aiff", aiff, AIFF, 12 + 8 + 18},
		{"aifc", aifc, AIFF, bytes.Index(aifc, []byte("COMM")) + 8 + 18},
		{"flac", flac, FLAC, 4 + 4 + 34},
		{"mp3 cbr", cbr, MP3, len(tag) + 417},
		{"mp3 xing", xingMP3, MP3, 417},
		{"mp3 vbri", vbriMP3, MP3, 417},
		{"mp4", mp4, MP4, entryEnd(mp4, "mp4a")},
		{"mp4 64-bit boxes", mp4Large, MP4, entryEnd(mp4Large, "alac")},
	}
}

// safeRead is Read that turns a panic into a test failure.
func safeRead(t *testing.T, what string, data []byte) (info Info, err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%s: Read panicked: %v", what, p)
		}
	}()
	return Read(bytes.NewReader(data))
}

// plausible checks what any successful Read must return.
func plausible(info Info) error {
	switch {
	case info.Format != WAV && info.Format != AIFF && info.Format != FLAC && info.Format != MP3 && info.Format != MP4:
		return fmt.Errorf("format %q", info.Format)
	case info.SampleRate <= 0 || info.Channels <= 0:
		return fmt.Errorf("rate %d, channels %d", info.SampleRate, info.Channels)
	case info.Duration < 0:
		return fmt.Errorf("duration %v", info.Duration)
	}
	return nil
}

func TestSamplesAreValid(t *testing.T) {
	for _, s := range samples() {
		info, err := safeRead(t, s.name, s.data)
		if err != nil || plausible(info) != nil || info.Format != s.format || info.Duration <= 0 {
			t.Errorf("%s: %+v, %v", s.name, info, err)
		}
	}
}

// Every prefix of a valid file either fails or describes the same stream,
// no longer than the whole file; prefixes without the headers fail.
func TestTruncatedFiles(t *testing.T) {
	for _, s := range samples() {
		full, err := Read(bytes.NewReader(s.data))
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		for n := 0; n < len(s.data); n++ {
			info, err := safeRead(t, fmt.Sprintf("%s[:%d]", s.name, n), s.data[:n])
			switch {
			case n < s.header && err == nil:
				t.Errorf("%s cut to %d bytes (headers end at %d): got %+v, want an error", s.name, n, s.header, info)
			case err != nil:
				continue
			case info.Format != full.Format || info.SampleRate != full.SampleRate || info.Channels != full.Channels ||
				info.Duration < 0 || info.Duration > full.Duration:
				t.Errorf("%s cut to %d bytes: got %+v, whole file %+v", s.name, n, info, full)
			}
		}
	}
}

// Damaged files never panic and never yield implausible values.
func TestCorruptFiles(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	extremes := []uint32{0, 1, 0x7FFFFFFF, 0x80000000, 0xFFFFFFFE, 0xFFFFFFFF}
	for _, s := range samples() {
		for i := 0; i < 1500; i++ {
			data := bytes.Clone(s.data)
			for k := 1 + rng.IntN(4); k > 0; k-- {
				at := rng.IntN(len(data))
				switch rng.IntN(3) {
				case 0:
					data[at] = byte(rng.Uint32())
				case 1:
					data[at] = 0xFF
				default: // a size field gone wrong
					if at+4 <= len(data) {
						binary.BigEndian.PutUint32(data[at:], extremes[rng.IntN(len(extremes))])
					}
				}
			}
			info, err := safeRead(t, s.name, data)
			if err == nil {
				if perr := plausible(info); perr != nil {
					t.Fatalf("%s mutation %d: implausible %+v: %v", s.name, i, info, perr)
				}
			}
		}
	}
}

// Size fields claiming gigabytes must not make Read allocate them.
func TestHugeSizesDoNotAllocate(t *testing.T) {
	ds64 := cat(u64le(0), u64le(1<<62), u64le(1<<60), u32le(0))
	for name, data := range map[string][]byte{
		"wav fmt size":   cat([]byte("RIFF"), u32le(100), []byte("WAVE"), []byte("fmt "), u32le(0xFFFFFFFF), fmtChunk(wavePCM, 2, 44100, 16)),
		"wav data size":  cat([]byte("RIFF"), u32le(100), []byte("WAVE"), riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 16)), []byte("data"), u32le(0xFFFFFFFE), zeros(10)),
		"rf64 ds64 size": cat([]byte("RF64"), u32le(0xFFFFFFFF), []byte("WAVE"), riffChunk("ds64", ds64), riffChunk("fmt ", fmtChunk(wavePCM, 2, 44100, 16)), []byte("data"), u32le(0xFFFFFFFF), zeros(10)),
		"aiff chunk":     cat([]byte("FORM"), u32be(0xFFFFFFFF), []byte("AIFF"), []byte("ANNO"), u32be(0xFFFFFFF0), zeros(10)),
		"flac block":     cat([]byte("fLaC"), []byte{0x00, 0xFF, 0xFF, 0xFF}, zeros(40)),
		"id3v2 size":     cat([]byte("ID3\x03\x00\x00\x7F\x7F\x7F\x7F"), zeros(100)),
		"mp4 box 64":     cat(ftyp(), u32be(1), []byte("moov"), u64be(1<<62), box("trak", zeros(8))),
		"mp4 stsd size":  cat(ftyp(), box("moov", box("trak", box("mdia", box("minf", box("stbl", cat(u32be(0xFFFFFFF0), []byte("stsd"), zeros(30)))))))),
		"mp4 mvhd 64":    cat(ftyp(), box("moov", cat(u32be(1), []byte("mvhd"), u64be(math.MaxInt64), zeros(40)))),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		safeRead(t, name, data)
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
			t.Errorf("%s: Read allocated %d bytes", name, n)
		}
	}
}

func TestDurationOverflowIsUnknown(t *testing.T) {
	if d := durationOf(math.MaxUint64, 1); d != 0 {
		t.Errorf("durationOf(huge) = %v, want 0", d)
	}
	if d := durationOf(math.NaN(), 44100); d != 0 {
		t.Errorf("durationOf(NaN) = %v, want 0", d)
	}
	// A movie duration that overflows falls back to the media duration.
	data := cat(ftyp(), box("moov", box("mvhd", timeHeader(1, 1, 1<<62, 80)),
		trak("soun", 44100, 44100*3, 0, audioEntry("mp4a", 2, 44100<<16))))
	expect(t, read(t, data), MP4, 3*time.Second, 44100, 2)
}

func TestMP4SampleRateSources(t *testing.T) {
	moov := func(timescale uint32, entry []byte) []byte {
		return cat(ftyp(), box("moov", box("mvhd", timeHeader(0, 1000, 2000, 80)), trak("soun", timescale, uint64(timescale)*2, 0, entry)))
	}
	// A 90 kHz track timescale does not override a valid 48 kHz entry rate.
	expect(t, read(t, moov(90000, audioEntry("mp4a", 2, 48000<<16))), MP4, 2*time.Second, 48000, 2)
	// Entries that cannot hold 96 kHz: low 16 bits, saturated, zero.
	for _, raw := range []uint32{96000 << 16 & math.MaxUint32, 0xFFFF0000, 0} {
		expect(t, read(t, moov(96000, audioEntry("mp4a", 2, raw))), MP4, 2*time.Second, 96000, 2)
	}
	// No usable sample description is an error.
	if _, err := Read(bytes.NewReader(moov(44100, audioEntry("mp4a", 0, 44100<<16)))); err == nil {
		t.Error("zero channels: no error")
	}
	noEntry := cat(ftyp(), box("moov", box("mvhd", timeHeader(0, 1000, 2000, 80)),
		box("trak", box("mdia", box("mdhd", timeHeader(0, 44100, 88200, 4)), hdlr("soun")))))
	if _, err := Read(bytes.NewReader(noEntry)); err == nil || errors.Is(err, ErrUnsupported) {
		t.Errorf("sound track without stsd: err = %v", err)
	}
}

// FuzzRead checks the invariants on arbitrary input; `go test` runs the
// seeds (every sample, plus a few odd starts).
func FuzzRead(f *testing.F) {
	for _, s := range samples() {
		f.Add(s.data)
	}
	f.Add([]byte("ID3\x04\x00\x10\x00\x00\x00\x00"))
	f.Add([]byte(strings.Repeat("\xFF\xFB\x90\x00", 50)))
	f.Fuzz(func(t *testing.T, data []byte) {
		info, err := Read(bytes.NewReader(data))
		if err == nil {
			if perr := plausible(info); perr != nil {
				t.Fatalf("implausible %+v: %v", info, perr)
			}
		}
	})
}
