package perfdata

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Unset marks an empty cue or loop position in Engine blobs and in the
// EAAS messages Engine OS sends.
const Unset = -1.0

// ARGB is a colour as stored in Engine blobs (alpha first).
type ARGB struct{ A, R, G, B uint8 }

// Cue is one hot cue slot. Positions are in samples.
type Cue struct {
	Name     string
	Position float64
	Color    ARGB
}

// IsSet reports whether the slot holds a cue (Engine uses -1 for empty).
func (c Cue) IsSet() bool { return c.Position != Unset }

// QuickCues is the decoded "quickCues" library blob (qCompress framed).
//
// Inflated layout, all big-endian:
//
//	i64     slot count (8)
//	slots   u8 name length, UTF-8 name, f64 position (-1 unset), u8 a, r, g, b
//	f64     main cue position (the adjusted one, used for playback)
//	u8      main cue was adjusted by the user
//	f64     default main cue position (from analysis)
type QuickCues struct {
	Cues            []Cue
	MainCue         float64
	MainCueAdjusted bool
	DefaultMainCue  float64
}

// DecodeQuickCues parses a qCompress-framed quickCues blob.
func DecodeQuickCues(blob []byte) (*QuickCues, error) {
	raw, err := Decompress(blob)
	if err != nil {
		return nil, err
	}
	r := reader{buf: raw}
	count := r.u64BE()
	if r.err == nil && count > uint64(len(raw)) {
		return nil, fmt.Errorf("perfdata: quick cues: implausible slot count %d", count)
	}
	q := &QuickCues{Cues: make([]Cue, 0, count)}
	for i := uint64(0); i < count && r.err == nil; i++ {
		var c Cue
		c.Name = string(r.take(int(r.u8())))
		c.Position = r.f64BE()
		c.Color = ARGB{r.u8(), r.u8(), r.u8(), r.u8()}
		q.Cues = append(q.Cues, c)
	}
	q.MainCue = r.f64BE()
	q.MainCueAdjusted = r.u8() != 0
	q.DefaultMainCue = r.f64BE()
	if r.err != nil {
		return nil, fmt.Errorf("perfdata: quick cues: %w", r.err)
	}
	if r.off != len(raw) {
		return nil, fmt.Errorf("perfdata: quick cues: %d trailing bytes", len(raw)-r.off)
	}
	return q, nil
}

// Encode returns the qCompress-framed blob.
func (q *QuickCues) Encode() []byte {
	out := binary.BigEndian.AppendUint64(nil, uint64(len(q.Cues)))
	for _, c := range q.Cues {
		out = append(out, byte(len(c.Name)))
		out = append(out, c.Name...)
		out = binary.BigEndian.AppendUint64(out, math.Float64bits(c.Position))
		out = append(out, c.Color.A, c.Color.R, c.Color.G, c.Color.B)
	}
	out = binary.BigEndian.AppendUint64(out, math.Float64bits(q.MainCue))
	if q.MainCueAdjusted {
		out = append(out, 1)
	} else {
		out = append(out, 0)
	}
	out = binary.BigEndian.AppendUint64(out, math.Float64bits(q.DefaultMainCue))
	return Compress(out)
}

// EmptyQuickCues returns n unset slots, as Engine creates for a new track.
func EmptyQuickCues(n int) *QuickCues {
	q := &QuickCues{Cues: make([]Cue, n)}
	for i := range q.Cues {
		q.Cues[i].Position = Unset
	}
	return q
}

// Loop is one saved loop slot. Positions are in samples.
type Loop struct {
	Name     string
	Start    float64
	End      float64
	StartSet bool
	EndSet   bool
	Color    ARGB
}

// IsSet reports whether both loop points are set.
func (l Loop) IsSet() bool { return l.StartSet && l.EndSet }

// DecodeLoops parses the "loops" library blob. Unlike the other blobs it is
// neither compressed nor big-endian:
//
//	i64 LE  slot count (8)
//	slots   u8 name length, UTF-8 name, f64 LE start, f64 LE end,
//	        u8 start set, u8 end set, u8 a, r, g, b
func DecodeLoops(blob []byte) ([]Loop, error) {
	r := reader{buf: blob}
	count := r.u64LE()
	if r.err == nil && count > uint64(len(blob)) {
		return nil, fmt.Errorf("perfdata: loops: implausible slot count %d", count)
	}
	loops := make([]Loop, 0, count)
	for i := uint64(0); i < count && r.err == nil; i++ {
		var l Loop
		l.Name = string(r.take(int(r.u8())))
		l.Start = r.f64LE()
		l.End = r.f64LE()
		l.StartSet = r.u8() != 0
		l.EndSet = r.u8() != 0
		l.Color = ARGB{r.u8(), r.u8(), r.u8(), r.u8()}
		loops = append(loops, l)
	}
	if r.err != nil {
		return nil, fmt.Errorf("perfdata: loops: %w", r.err)
	}
	if r.off != len(blob) {
		return nil, fmt.Errorf("perfdata: loops: %d trailing bytes", len(blob)-r.off)
	}
	return loops, nil
}

// EncodeLoops returns the raw loops blob.
func EncodeLoops(loops []Loop) []byte {
	out := binary.LittleEndian.AppendUint64(nil, uint64(len(loops)))
	for _, l := range loops {
		out = append(out, byte(len(l.Name)))
		out = append(out, l.Name...)
		out = binary.LittleEndian.AppendUint64(out, math.Float64bits(l.Start))
		out = binary.LittleEndian.AppendUint64(out, math.Float64bits(l.End))
		out = append(out, boolByte(l.StartSet), boolByte(l.EndSet), l.Color.A, l.Color.R, l.Color.G, l.Color.B)
	}
	return out
}

// EmptyLoops returns n unset loop slots.
func EmptyLoops(n int) []Loop {
	loops := make([]Loop, n)
	for i := range loops {
		loops[i].Start, loops[i].End = Unset, Unset
	}
	return loops
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}
