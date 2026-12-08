package store

import (
	"context"
	"errors"
	"math"
	"testing"

	"enginedj-eaas/library"
	"enginedj-eaas/perfdata"

	"github.com/google/go-cmp/cmp"
)

func TestUpdateTrackAnalysis(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	path := writeFile(t, t.TempDir(), "a.mp3", cat(id3v2(4, id3Text("TBPM", encUTF8, "120"), id3Text("TKEY", encUTF8, "Am")), mp3Audio(100)))
	id := importFile(t, s, path).ID

	// The tagged tempo shows (and is the performance-data BPM) until a
	// player analyses one.
	if p, err := s.PerformanceData(ctx, id); err != nil || p == nil || *p.BPM != 120 {
		t.Fatalf("performance data before analysis: %+v, %v", p, err)
	}
	for _, bpm := range []float64{0, -5, math.NaN(), math.Inf(1)} {
		if err := s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: ptr(bpm)}); err != nil {
			t.Fatal(err)
		}
	}
	if tr, _ := s.Track(ctx, id); bpmOf(tr) != 120 {
		t.Errorf("BPM %v after ignorable updates, want 120", bpmOf(tr))
	}
	key := library.Key(17)
	if err := s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: ptr(123.45), Key: &key}); err != nil {
		t.Fatal(err)
	}
	tr, _ := s.Track(ctx, id)
	p, _ := s.PerformanceData(ctx, id)
	if bpmOf(tr) != 123.45 || tr.Key != 17 || p == nil || *p.BPM != 123.45 {
		t.Errorf("after analysis: bpm %v key %d perf %+v", bpmOf(tr), tr.Key, p)
	}
	// A key alone leaves the tempo; NoKey clears the key.
	noKey := library.NoKey
	s.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{Key: &noKey})
	if tr, _ := s.Track(ctx, id); tr.Key != library.NoKey || bpmOf(tr) != 123.45 {
		t.Errorf("after clearing the key: key %d bpm %v", tr.Key, bpmOf(tr))
	}
	for _, bad := range []library.TrackID{{Number: 99, Database: id.Database}, {Number: id.Number, Database: "00000000-0000-4000-8000-000000000000"}} {
		if err := s.UpdateTrackAnalysis(ctx, bad, library.AnalysisUpdate{BPM: ptr(1.0)}); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("UpdateTrackAnalysis(%v): %v", bad, err)
		}
		if err := s.UpdatePerformanceData(ctx, bad, library.PerformanceUpdate{}); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("UpdatePerformanceData(%v): %v", bad, err)
		}
		if _, err := s.PerformanceData(ctx, bad); !errors.Is(err, library.ErrNotFound) {
			t.Errorf("PerformanceData(%v): %v", bad, err)
		}
	}
}

// UpdatePerformanceData follows Engine DJ 5.1.0
// (re/findings/13-putevents-perfdata-roundtrip.md): beat grid and overview
// only together, the RGB overview on its own, cues, loops and the
// active-on-load mask always.
func TestUpdatePerformanceDataRules(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, Options{})
	id := importFile(t, s, writeFile(t, t.TempDir(), "a.wav", wavFile(100))).ID
	if p, err := s.PerformanceData(ctx, id); p != nil || err != nil {
		t.Fatalf("no data yet: %+v, %v", p, err)
	}

	cues := perfdata.EmptyQuickCues(8)
	cues.Cues[0] = perfdata.Cue{Name: "Intro", Position: 0, Color: perfdata.ARGB{A: 255, G: 200}}
	cues.MainCue, cues.MainCueAdjusted = 4410, true
	loops := perfdata.EmptyLoops(8)
	loops[2] = perfdata.Loop{Name: "L", Start: 100, End: 200, StartSet: true, EndSet: true, Color: perfdata.ARGB{A: 255, B: 9}}
	empty4 := []byte{0, 0, 0, 0} // qCompress of nothing, as the SC LIVE 4 first sends
	grid := perfdata.NewConstantBeatGrid(44100, 44100*60, 120, 0).Encode()

	steps := []struct {
		name   string
		update library.PerformanceUpdate
		want   library.PerformanceData
	}{
		{
			"grid without overview is dropped; cues stored",
			library.PerformanceUpdate{BeatGrid: grid, QuickCues: cues.Encode(), Loops: perfdata.EncodeLoops(loops), ActiveOnLoadLoops: 4},
			library.PerformanceData{QuickCues: cues.Encode(), Loops: perfdata.EncodeLoops(loops), ActiveOnLoadLoops: 4},
		},
		{
			"both, verbatim (even 00000000); RGB alone",
			library.PerformanceUpdate{BeatGrid: grid, OverviewWaveform: empty4, OverviewWaveformRGB: empty4},
			library.PerformanceData{BeatGrid: grid, OverviewWaveform: empty4, OverviewWaveformRGB: empty4},
		},
		{
			"overview without grid keeps both; RGB replaced; cues rewritten",
			library.PerformanceUpdate{OverviewWaveform: []byte{9, 9}, OverviewWaveformRGB: []byte{7}, QuickCues: cues.Encode()},
			library.PerformanceData{BeatGrid: grid, OverviewWaveform: empty4, OverviewWaveformRGB: []byte{7}, QuickCues: cues.Encode()},
		},
		{
			"empty update keeps the analysis, clears cues and loops",
			library.PerformanceUpdate{},
			library.PerformanceData{BeatGrid: grid, OverviewWaveform: empty4, OverviewWaveformRGB: []byte{7}},
		},
	}
	for _, step := range steps {
		if err := s.UpdatePerformanceData(ctx, id, step.update); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		got, err := s.PerformanceData(ctx, id)
		if err != nil || got == nil {
			t.Fatalf("%s: %+v, %v", step.name, got, err)
		}
		if diff := cmp.Diff(step.want, *got); diff != "" {
			t.Errorf("%s (-want +got):\n%s", step.name, diff)
		}
	}
	// Writes keep the track's metadata as it was.
	if tr, _ := s.Track(ctx, id); tr.BPM != nil || tr.Key != library.NoKey {
		t.Errorf("performance write changed the track: %+v", tr)
	}
}
