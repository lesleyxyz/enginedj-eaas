package perfdata

import (
	"bytes"
	"encoding/json"
	"testing"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"
)

// testdata/enginedb-track*.bin are blobs from an Engine library database;
// testdata/enginedj-gettrack-track*.json is what Engine DJ 5.1.0 answered in
// GetTrack for the same tracks (re/findings/11-live-enginedj.md).

func expectedFromEngineDJ(t *testing.T, track string) *enginelibraryv1.TrackPerformanceData {
	t.Helper()
	raw := golden(t, "enginedj-gettrack-track"+track+"-cues.json")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	// Re-assemble as a TrackPerformanceData JSON object (null maps dropped).
	obj := map[string]json.RawMessage{}
	for k, v := range fields {
		if string(v) != "null" {
			obj[k] = v
		}
	}
	text, _ := json.Marshal(obj)
	pd := &enginelibraryv1.TrackPerformanceData{}
	if err := protojson.Unmarshal(text, pd); err != nil {
		t.Fatal(err)
	}
	return pd
}

func TestQuickCuesMatchEngineDJ(t *testing.T) {
	for _, track := range []string{"22", "34"} {
		blob := golden(t, "enginedb-track"+track+"-quickcues.bin")
		q, err := DecodeQuickCues(blob)
		if err != nil {
			t.Fatalf("track %s: %v", track, err)
		}
		if len(q.Cues) != 8 {
			t.Fatalf("track %s: %d slots", track, len(q.Cues))
		}
		loops, err := DecodeLoops(golden(t, "enginedb-track"+track+"-loops.bin"))
		if err != nil {
			t.Fatalf("track %s loops: %v", track, err)
		}
		got := &enginelibraryv1.TrackPerformanceData{}
		got.QuickCues, got.MainCue = QuickCuesToProto(q)
		got.Loops = LoopsToProto(loops, -1)
		if len(got.Loops) == 0 {
			got.Loops = nil
		}
		want := expectedFromEngineDJ(t, track)
		if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
			t.Errorf("track %s differs from Engine DJ's GetTrack (-engine dj +ours):\n%s", track, diff)
		}
		// Byte-exact re-encoding of the database blobs.
		inflated, _ := Decompress(blob)
		reencoded, _ := Decompress(q.Encode())
		if !bytes.Equal(inflated, reencoded) {
			t.Errorf("track %s: quick cues re-encoding differs", track)
		}
		if !bytes.Equal(EncodeLoops(loops), golden(t, "enginedb-track"+track+"-loops.bin")) {
			t.Errorf("track %s: loops re-encoding differs", track)
		}
	}
}

func TestCuesFromEngineOSRoundTrip(t *testing.T) {
	// Engine OS sends all eight slots, empty ones at -1 (PutEvents capture).
	device := map[uint32]*enginelibraryv1.QuickCue{}
	for i := uint32(0); i < 8; i++ {
		device[i] = &enginelibraryv1.QuickCue{Position: Unset, Color: &enginelibraryv1.Color{}}
	}
	device[2] = &enginelibraryv1.QuickCue{Name: "Drop", Position: 441000, Color: &enginelibraryv1.Color{R: 255, A: 255}}
	q := QuickCuesFromProto(device, &enginelibraryv1.MainCue{Position: 88200, IsSetManually: true}, 8)
	if q.Cues[2].Name != "Drop" || q.Cues[0].IsSet() || q.MainCue != 88200 || !q.MainCueAdjusted {
		t.Fatalf("decoded %+v", q)
	}
	back, main := QuickCuesToProto(q)
	if len(back) != 1 || back[2].Name != "Drop" || main.Position != 88200 {
		t.Fatalf("round trip produced %v %v", back, main)
	}
	again, err := DecodeQuickCues(q.Encode())
	if err != nil || len(again.Cues) != 8 || again.Cues[2].Position != 441000 {
		t.Fatalf("blob round trip: %+v %v", again, err)
	}
}
