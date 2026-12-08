package enginedb

import (
	"context"
	"testing"

	"enginedj-eaas/conformance"
)

// TestRun2RiskyCases replays the cases recorded last in run 2 because they
// could take Engine DJ down. Track 47 (nine quick-cue slots) is compared
// with the recording. The others are answered on purpose differently,
// because Engine DJ's answer cannot be (or should not be) reproduced:
//
//   - track/48 (truncated loops blob): Engine DJ reads past the blob and
//     sends a GetTrackResponse that is not valid protobuf (invalid UTF-8),
//     which clients reject; we answer UNIMPLEMENTED "" like for the other
//     corrupt blob.
//   - track/bad/int64-max and track/bad/overflow: Engine DJ 5.1.0 crashes
//     (std::stoul out_of_range escapes; the recording shows the connection
//     reset and then refused); we answer ABORTED "Could not locate track".
func TestRun2RiskyCases(t *testing.T) {
	var cases []conformance.Case
	var recorded []conformance.Result
	loadJSON(t, "risky/risky-cases.json", &cases)
	loadJSON(t, "risky/risky-recording.json", &recorded)
	_, grpcAddr, httpBase := serveRun2(t, run2Library(t))
	got, err := conformance.Record(context.Background(), grpcAddr, httpBase, cases)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"track/47":            {"Unimplemented", ""},
		"track/48":            {"Unimplemented", ""},
		"track/bad/int64-max": {"Aborted", "Could not locate track"},
		"track/bad/overflow":  {"Aborted", "Could not locate track"},
	}
	for _, r := range got {
		w, ok := want[r.Name]
		if !ok {
			t.Errorf("unexpected case %s", r.Name)
			continue
		}
		if r.Code != w[0] || r.Message != w[1] {
			t.Errorf("%s: %s %q, want %s %q", r.Name, r.Code, r.Message, w[0], w[1])
		}
	}
	for _, r := range recorded {
		if r.Name == "track/47" && (r.Code != "Unimplemented" || r.Message != "") {
			t.Errorf("recording changed: track/47 is %s %q", r.Code, r.Message)
		}
	}
}
