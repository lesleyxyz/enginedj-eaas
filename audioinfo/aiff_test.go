package audioinfo

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"
)

func aiffChunk(id string, body []byte) []byte {
	c := cat([]byte(id), u32be(uint32(len(body))), body)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

func aiffFile(formType string, chunks ...[]byte) []byte {
	body := cat(append([][]byte{[]byte(formType)}, chunks...)...)
	return cat([]byte("FORM"), u32be(uint32(len(body))), body)
}

// ext80 encodes a positive number as an 80-bit IEEE extended float.
func ext80(v float64) []byte {
	frac, exp := math.Frexp(v) // v = frac * 2^exp, frac in [0.5, 1)
	return cat(u16be(uint16(exp+16382)), u64be(uint64(math.Ldexp(frac, 64))))
}

func commChunk(channels int16, frames uint32, bits int16, rate float64) []byte {
	return cat(u16be(uint16(channels)), u32be(frames), u16be(uint16(bits)), ext80(rate))
}

func TestExtendedFloat(t *testing.T) {
	// The bytes every 44.1 kHz AIFF carries.
	known := []byte{0x40, 0x0E, 0xAC, 0x44, 0, 0, 0, 0, 0, 0}
	if !bytes.Equal(ext80(44100), known) {
		t.Fatalf("ext80(44100) = %x, want %x", ext80(44100), known)
	}
	for _, v := range []float64{8000, 11025, 22050, 44100, 48000, 88200, 96000, 176400, 192000, 44099.5} {
		if got := extendedFloat(ext80(v)); got != v {
			t.Errorf("extendedFloat(ext80(%v)) = %v", v, got)
		}
	}
	if got := extendedFloat(zeros(10)); got != 0 {
		t.Errorf("zero = %v", got)
	}
	if got := extendedFloat(append([]byte{0xC0, 0x0E}, known[2:]...)); got != -44100 {
		t.Errorf("negative = %v", got)
	}
}

func TestAIFF(t *testing.T) {
	data := aiffFile("AIFF",
		aiffChunk("COMM", commChunk(2, 88200, 16, 44100)),
		aiffChunk("SSND", cat(u32be(0), u32be(0), zeros(88200*4))))
	expect(t, read(t, data), AIFF, 2*time.Second, 44100, 2)
}

func TestAIFC(t *testing.T) {
	// AIFF-C: COMM grows a compression type and a Pascal-string name; an
	// odd-sized chunk before it is padded.
	comm := cat(commChunk(1, 24000, 24, 96000), []byte("sowt"), []byte{3}, []byte("raw"))
	data := aiffFile("AIFC",
		aiffChunk("FVER", u32be(0xA2805140)),
		aiffChunk("ANNO", []byte("odd")),
		aiffChunk("COMM", comm),
		aiffChunk("SSND", zeros(16)))
	expect(t, read(t, data), AIFF, 250*time.Millisecond, 96000, 1)
}

func TestAIFFErrors(t *testing.T) {
	for name, data := range map[string][]byte{
		"no COMM":     aiffFile("AIFF", aiffChunk("SSND", zeros(8))),
		"short COMM":  aiffFile("AIFF", aiffChunk("COMM", zeros(6))),
		"no channels": aiffFile("AIFF", aiffChunk("COMM", commChunk(0, 10, 16, 44100))),
		"zero rate":   aiffFile("AIFF", aiffChunk("COMM", commChunk(2, 10, 16, 0))),
	} {
		if _, err := Read(strings.NewReader(string(data))); err == nil || strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want an aiff error", name, err)
		}
	}
}
