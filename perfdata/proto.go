package perfdata

import (
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"google.golang.org/protobuf/proto"
)

// Engine DJ 5.1.0 converts library blobs to TrackPerformanceData like this
// (verified against its GetTrack answers): only set cue/loop slots appear in
// the maps, keyed by slot index; colours keep their alpha; the main cue is the
// adjusted position, is_set_manually the adjusted flag and initial_position
// the analysed default.

// QuickCuesToProto converts quick cues for TrackPerformanceData.
func QuickCuesToProto(q *QuickCues) (map[uint32]*enginelibraryv1.QuickCue, *enginelibraryv1.MainCue) {
	if q == nil {
		return nil, nil
	}
	cues := map[uint32]*enginelibraryv1.QuickCue{}
	for i, c := range q.Cues {
		if !c.IsSet() {
			continue
		}
		cues[uint32(i)] = &enginelibraryv1.QuickCue{Name: c.Name, Position: c.Position, Color: colorToProto(c.Color)}
	}
	main := &enginelibraryv1.MainCue{Position: q.MainCue, IsSetManually: q.MainCueAdjusted, InitialPosition: q.DefaultMainCue}
	return cues, main
}

// LoopsToProto converts loops for TrackPerformanceData; activeOnLoad is the
// slot index flagged active-on-load, or -1.
func LoopsToProto(loops []Loop, activeOnLoad int) map[uint32]*enginelibraryv1.Loop {
	out := map[uint32]*enginelibraryv1.Loop{}
	for i, l := range loops {
		if !l.IsSet() {
			continue
		}
		out[uint32(i)] = &enginelibraryv1.Loop{
			Name: l.Name, LoopIn: proto.Float64(l.Start), LoopOut: proto.Float64(l.End),
			Color: colorToProto(l.Color), ActiveOnLoad: i == activeOnLoad,
		}
	}
	return out
}

// QuickCuesFromProto rebuilds slots from a client's TrackPerformanceData.
// Engine OS sends all eight slots, empty ones with position -1; a missing
// slot is treated as empty too.
func QuickCuesFromProto(cues map[uint32]*enginelibraryv1.QuickCue, main *enginelibraryv1.MainCue, slots int) *QuickCues {
	q := EmptyQuickCues(slots)
	for i, c := range cues {
		if int(i) >= slots || c == nil {
			continue
		}
		q.Cues[i] = Cue{Name: c.Name, Position: c.Position, Color: colorFromProto(c.Color)}
	}
	if main != nil {
		q.MainCue, q.MainCueAdjusted, q.DefaultMainCue = main.Position, main.IsSetManually, main.InitialPosition
	}
	return q
}

// LoopsFromProto rebuilds loop slots from a client's TrackPerformanceData.
func LoopsFromProto(loops map[uint32]*enginelibraryv1.Loop, slots int) []Loop {
	out := EmptyLoops(slots)
	for i, l := range loops {
		if int(i) >= slots || l == nil {
			continue
		}
		loop := Loop{Name: l.Name, Start: Unset, End: Unset, Color: colorFromProto(l.Color)}
		if l.LoopIn != nil && *l.LoopIn != Unset {
			loop.Start, loop.StartSet = *l.LoopIn, true
		}
		if l.LoopOut != nil && *l.LoopOut != Unset {
			loop.End, loop.EndSet = *l.LoopOut, true
		}
		out[i] = loop
	}
	return out
}

func colorToProto(c ARGB) *enginelibraryv1.Color {
	return &enginelibraryv1.Color{R: uint32(c.R), G: uint32(c.G), B: uint32(c.B), A: uint32(c.A)}
}

func colorFromProto(c *enginelibraryv1.Color) ARGB {
	if c == nil {
		return ARGB{}
	}
	return ARGB{A: uint8(c.A), R: uint8(c.R), G: uint8(c.G), B: uint8(c.B)}
}
