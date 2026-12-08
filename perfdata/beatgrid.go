package perfdata

import (
	"encoding/binary"
	"fmt"
	"math"
)

// BeatGrid is the decoded beat_grid blob (Engine "beatData").
//
// Layout of the inflated blob (138 bytes for two markers per grid):
//
//	f64 BE  sample rate
//	f64 BE  sample count
//	u8      is set
//	grid    default   (i64 BE marker count, then markers)
//	grid    adjusted
//	...     trailer (9 zero bytes in every observed blob; kept verbatim)
//
// Markers are little-endian: f64 sample offset, i64 beat index, i32 number of
// beats until the next marker, i32 opaque (uninitialised-looking values on
// Engine OS; preserved so re-encoding is byte-exact).
type BeatGrid struct {
	SampleRate  float64
	SampleCount float64
	IsSet       bool
	Default     []BeatMarker
	Adjusted    []BeatMarker
	Trailer     []byte
}

// BeatMarker anchors a beat index to a sample position.
type BeatMarker struct {
	SampleOffset   float64
	BeatIndex      int64
	BeatsUntilNext int32
	Opaque         int32
}

const beatMarkerSize = 24

// DecodeBeatGrid parses a qCompress-framed beat_grid blob.
func DecodeBeatGrid(blob []byte) (*BeatGrid, error) {
	raw, err := Decompress(blob)
	if err != nil {
		return nil, err
	}
	return ParseBeatGrid(raw)
}

// ParseBeatGrid parses an inflated beat_grid blob.
func ParseBeatGrid(raw []byte) (*BeatGrid, error) {
	r := reader{buf: raw}
	g := &BeatGrid{
		SampleRate:  r.f64BE(),
		SampleCount: r.f64BE(),
		IsSet:       r.u8() != 0,
	}
	g.Default = r.markers()
	g.Adjusted = r.markers()
	if r.err != nil {
		return nil, fmt.Errorf("perfdata: beat grid: %w", r.err)
	}
	g.Trailer = append([]byte{}, raw[r.off:]...)
	return g, nil
}

// Encode returns the qCompress-framed blob.
func (g *BeatGrid) Encode() []byte { return Compress(g.Marshal()) }

// Marshal returns the inflated blob.
func (g *BeatGrid) Marshal() []byte {
	out := make([]byte, 0, 17+16+beatMarkerSize*(len(g.Default)+len(g.Adjusted))+len(g.Trailer))
	out = binary.BigEndian.AppendUint64(out, math.Float64bits(g.SampleRate))
	out = binary.BigEndian.AppendUint64(out, math.Float64bits(g.SampleCount))
	if g.IsSet {
		out = append(out, 1)
	} else {
		out = append(out, 0)
	}
	for _, grid := range [][]BeatMarker{g.Default, g.Adjusted} {
		out = binary.BigEndian.AppendUint64(out, uint64(len(grid)))
		for _, m := range grid {
			out = binary.LittleEndian.AppendUint64(out, math.Float64bits(m.SampleOffset))
			out = binary.LittleEndian.AppendUint64(out, uint64(m.BeatIndex))
			out = binary.LittleEndian.AppendUint32(out, uint32(m.BeatsUntilNext))
			out = binary.LittleEndian.AppendUint32(out, uint32(m.Opaque))
		}
	}
	return append(out, g.Trailer...)
}

// NewConstantBeatGrid describes a fixed tempo whose beat 0 falls on
// firstBeatSample, in the shape Engine OS produces: one marker four beats
// before the first downbeat and one at the end of the track.
func NewConstantBeatGrid(sampleRate, sampleCount, bpm, firstBeatSample float64) *BeatGrid {
	samplesPerBeat := sampleRate * 60 / bpm
	start := firstBeatSample - 4*samplesPerBeat
	beats := int64(math.Ceil((sampleCount - start) / samplesPerBeat))
	markers := []BeatMarker{
		{SampleOffset: start, BeatIndex: -4, BeatsUntilNext: int32(beats)},
		{SampleOffset: start + float64(beats)*samplesPerBeat, BeatIndex: beats - 4},
	}
	return &BeatGrid{
		SampleRate: sampleRate, SampleCount: sampleCount, IsSet: true,
		Default: markers, Adjusted: append([]BeatMarker(nil), markers...),
		Trailer: make([]byte, 9),
	}
}

// reader is a cursor over a byte slice that remembers the first error.
type reader struct {
	buf []byte
	off int
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return make([]byte, n)
	}
	if r.off+n > len(r.buf) {
		r.err = fmt.Errorf("truncated at offset %d (need %d of %d bytes)", r.off, n, len(r.buf))
		return make([]byte, n)
	}
	b := r.buf[r.off : r.off+n]
	r.off += n
	return b
}

func (r *reader) u8() byte       { return r.take(1)[0] }
func (r *reader) u64BE() uint64  { return binary.BigEndian.Uint64(r.take(8)) }
func (r *reader) f64BE() float64 { return math.Float64frombits(r.u64BE()) }
func (r *reader) u64LE() uint64  { return binary.LittleEndian.Uint64(r.take(8)) }
func (r *reader) u32LE() uint32  { return binary.LittleEndian.Uint32(r.take(4)) }
func (r *reader) f64LE() float64 { return math.Float64frombits(r.u64LE()) }

func (r *reader) markers() []BeatMarker {
	count := r.u64BE()
	if r.err == nil && count > uint64(len(r.buf)-r.off)/beatMarkerSize {
		r.err = fmt.Errorf("marker count %d exceeds remaining %d bytes", count, len(r.buf)-r.off)
		return nil
	}
	markers := make([]BeatMarker, 0, count)
	for i := uint64(0); i < count && r.err == nil; i++ {
		markers = append(markers, BeatMarker{
			SampleOffset:   r.f64LE(),
			BeatIndex:      int64(r.u64LE()),
			BeatsUntilNext: int32(r.u32LE()),
			Opaque:         int32(r.u32LE()),
		})
	}
	return markers
}
