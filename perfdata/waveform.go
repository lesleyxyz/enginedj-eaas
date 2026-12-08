package perfdata

import (
	"encoding/binary"
	"fmt"
	"math"
)

// OverviewWaveform is the decoded overview_waveform or overview_waveform_rgb
// blob (Engine "overviewWaveFormData"). Inflated layout (3099 bytes for the
// usual 1024 entries):
//
//	u64 BE  entry count
//	u64 BE  entry count (repeated; equal in every observed blob)
//	f64 BE  samples per entry (sample count / entry count)
//	n × 3   entries: one byte per band (low, mid, high)
//	3       trailer: per-band peak for overview_waveform; the RGB variant's
//	        first byte differs from its band maximum, so it is kept verbatim
type OverviewWaveform struct {
	EntryCount      uint64
	EntryCountAgain uint64
	SamplesPerEntry float64
	Entries         [][3]byte
	Trailer         [3]byte
}

// DecodeOverviewWaveform parses a qCompress-framed waveform blob. An empty
// blob (4 zero bytes) decodes to nil.
func DecodeOverviewWaveform(blob []byte) (*OverviewWaveform, error) {
	raw, err := Decompress(blob)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	return ParseOverviewWaveform(raw)
}

// ParseOverviewWaveform parses an inflated waveform blob.
func ParseOverviewWaveform(raw []byte) (*OverviewWaveform, error) {
	r := reader{buf: raw}
	w := &OverviewWaveform{EntryCount: r.u64BE(), EntryCountAgain: r.u64BE(), SamplesPerEntry: r.f64BE()}
	if r.err != nil {
		return nil, fmt.Errorf("perfdata: waveform: %w", r.err)
	}
	if want := 24 + 3*w.EntryCount + 3; uint64(len(raw)) != want {
		return nil, fmt.Errorf("perfdata: waveform with %d entries must be %d bytes, got %d", w.EntryCount, want, len(raw))
	}
	w.Entries = make([][3]byte, w.EntryCount)
	for i := range w.Entries {
		copy(w.Entries[i][:], r.take(3))
	}
	copy(w.Trailer[:], r.take(3))
	return w, nil
}

// Encode returns the qCompress-framed blob.
func (w *OverviewWaveform) Encode() []byte { return Compress(w.Marshal()) }

// Marshal returns the inflated blob.
func (w *OverviewWaveform) Marshal() []byte {
	out := make([]byte, 0, 24+3*len(w.Entries)+3)
	out = binary.BigEndian.AppendUint64(out, w.EntryCount)
	out = binary.BigEndian.AppendUint64(out, w.EntryCountAgain)
	out = binary.BigEndian.AppendUint64(out, math.Float64bits(w.SamplesPerEntry))
	for _, e := range w.Entries {
		out = append(out, e[:]...)
	}
	return append(out, w.Trailer[:]...)
}

// NewOverviewWaveform builds a waveform from per-entry band values, deriving
// the counts, samples per entry and the peak trailer the way Engine OS does
// for overview_waveform.
func NewOverviewWaveform(sampleCount float64, entries [][3]byte) *OverviewWaveform {
	w := &OverviewWaveform{
		EntryCount:      uint64(len(entries)),
		EntryCountAgain: uint64(len(entries)),
		Entries:         entries,
	}
	if len(entries) > 0 {
		w.SamplesPerEntry = sampleCount / float64(len(entries))
	}
	for _, e := range entries {
		for band := range e {
			w.Trailer[band] = max(w.Trailer[band], e[band])
		}
	}
	return w
}
