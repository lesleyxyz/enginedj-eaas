package audioinfo

import (
	"math"
	"strings"
	"testing"
	"time"
)

func box(typ string, payload ...[]byte) []byte {
	body := cat(payload...)
	return cat(u32be(uint32(8+len(body))), []byte(typ), body)
}

// box64 uses the 64-bit size form (size field 1, then the real size).
func box64(typ string, payload ...[]byte) []byte {
	body := cat(payload...)
	return cat(u32be(1), []byte(typ), u64be(uint64(16+len(body))), body)
}

// timeHeader is an mvhd/mdhd payload: version 0 has 32-bit times,
// version 1 64-bit ones; the remaining fields are zero.
func timeHeader(version byte, timescale uint32, duration uint64, rest int) []byte {
	if version == 1 {
		return cat([]byte{1, 0, 0, 0}, u64be(0), u64be(0), u32be(timescale), u64be(duration), zeros(rest))
	}
	return cat([]byte{0, 0, 0, 0}, u32be(0), u32be(0), u32be(timescale), u32be(uint32(duration)), zeros(rest))
}

func hdlr(handler string) []byte {
	return box("hdlr", zeros(4), zeros(4), []byte(handler), zeros(12), []byte("\x00"))
}

// audioEntry is a version 0 AudioSampleEntry with a 16.16 sample rate.
func audioEntry(typ string, channels uint16, rate16_16 uint32) []byte {
	return box(typ, zeros(6), u16be(1), zeros(8), u16be(channels), u16be(16), zeros(4), u32be(rate16_16))
}

// quickTimeV2Entry is a QuickTime version 2 sound description.
func quickTimeV2Entry(rate float64, channels uint32) []byte {
	return box("lpcm", zeros(6), u16be(1), u16be(2), zeros(6),
		u16be(3), u16be(16), u16be(0xFFFE), u16be(0), u32be(65536),
		u32be(72), u64be(math.Float64bits(rate)), u32be(channels), zeros(20))
}

func trak(handler string, timescale uint32, duration uint64, mdhdVersion byte, entry []byte) []byte {
	stsd := box("stsd", zeros(4), u32be(1), entry)
	return box("trak",
		box("tkhd", zeros(84)),
		box("mdia",
			box("mdhd", timeHeader(mdhdVersion, timescale, duration, 4)),
			hdlr(handler),
			box("minf", box("smhd", zeros(8)), box("stbl", stsd, box("stts", zeros(8))))))
}

func ftyp() []byte { return box("ftyp", []byte("M4A "), u32be(0), []byte("M4A isommp42")) }

func TestMP4(t *testing.T) {
	// Movie duration (edit lists applied) wins over the media duration that
	// includes encoder priming.
	data := cat(ftyp(),
		box("moov",
			box("mvhd", timeHeader(0, 1000, 10500, 80)),
			trak("soun", 44100, 464128, 0, audioEntry("mp4a", 2, 44100<<16))),
		box("mdat", zeros(1000)))
	expect(t, read(t, data), MP4, 10500*time.Millisecond, 44100, 2)
}

func TestMP4LargeBoxesMoovLastAndVideoFirst(t *testing.T) {
	// A 64-bit mdat before moov, a video track before the sound track, a
	// version 1 mdhd, and no movie duration (falls back to the media one).
	data := cat(ftyp(),
		box64("mdat", zeros(64)),
		box("free", zeros(3)),
		box("moov",
			box("mvhd", timeHeader(1, 600, 0, 80)),
			trak("vide", 90000, 900000, 0, box("avc1", zeros(78))),
			trak("soun", 48000, 48000*90, 1, audioEntry("mp4a", 1, 48000<<16))))
	expect(t, read(t, data), MP4, 90*time.Second, 48000, 1)
}

func TestMP4HighRatesAndQuickTimeV2(t *testing.T) {
	// 96 kHz does not fit a 16.16 rate: the track timescale carries it.
	data := cat(ftyp(), box("moov",
		box("mvhd", timeHeader(0, 1000, 5000, 80)),
		trak("soun", 96000, 96000*5, 0, audioEntry("alac", 2, 96000<<16&math.MaxUint32))))
	expect(t, read(t, data), MP4, 5*time.Second, 96000, 2)

	// QuickTime sound description version 2: float64 rate, 32-bit channels.
	data = cat(box("wide", nil), box("moov",
		box("mvhd", timeHeader(0, 600, 1200, 80)),
		trak("soun", 192000, 192000*2, 0, quickTimeV2Entry(192000, 6))))
	expect(t, read(t, data), MP4, 2*time.Second, 192000, 6)

	// A zero entry rate falls back to the timescale.
	data = cat(ftyp(), box("moov", trak("soun", 32000, 64000, 0, audioEntry("mp4a", 2, 0))))
	expect(t, read(t, data), MP4, 2*time.Second, 32000, 2)
}

func TestMP4TruncatedAndToEndBoxes(t *testing.T) {
	// moov first, then an mdat claiming more than the (cut) file holds.
	moov := box("moov", box("mvhd", timeHeader(0, 1000, 2500, 80)), trak("soun", 44100, 110250, 0, audioEntry("mp4a", 2, 44100<<16)))
	data := cat(ftyp(), moov, u32be(1<<30), []byte("mdat"), zeros(100))
	expect(t, read(t, data), MP4, 2500*time.Millisecond, 44100, 2)

	// Size 0 means "to the end of the file".
	data = cat(ftyp(), moov, u32be(0), []byte("mdat"), zeros(100))
	expect(t, read(t, data), MP4, 2500*time.Millisecond, 44100, 2)
}

func TestMP4Errors(t *testing.T) {
	for name, data := range map[string][]byte{
		"no moov":     cat(ftyp(), box("mdat", zeros(10))),
		"no sound":    cat(ftyp(), box("moov", box("mvhd", timeHeader(0, 600, 60, 80)), trak("vide", 600, 60, 0, box("avc1", zeros(78))))),
		"bad size":    cat(ftyp(), u32be(4), []byte("moov")),
		"short mvhd":  cat(ftyp(), box("moov", box("mvhd", zeros(8)))),
		"bad version": cat(ftyp(), box("moov", box("mvhd", cat([]byte{2}, zeros(40))))),
	} {
		if _, err := Read(strings.NewReader(string(data))); err == nil || strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want an mp4 error", name, err)
		}
	}
}
