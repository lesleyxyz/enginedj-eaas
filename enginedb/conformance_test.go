package enginedb

import (
	"context"
	"path/filepath"
	"testing"

	"enginedj-eaas/conformance"
)

// TestConformanceRun2ReadOnly replays the 432 read-only cases of live run 2
// (phase-a: GetLibrary, GetTracks, GetTrack, SearchTracks,
// GetSearchFilters, event-stream opening, unimplemented calls and the
// HTTP file server) against this package and requires Engine DJ 5.1.0's
// answers, byte for byte, apart from the allowlist below.
func TestConformanceRun2ReadOnly(t *testing.T) {
	var cases []conformance.Case
	var want []conformance.Result
	loadJSON(t, "phase-a/cases.json", &cases)
	loadJSON(t, "phase-a/recording.json", &want)
	root := run2Library(t)
	_, grpcAddr, httpBase := serveRun2(t, root)

	sub := rootSubstitution{recorded: recordedRoot, local: filepath.ToSlash(root)}
	for i := range cases {
		if cases[i].HTTPPath != "" {
			cases[i].HTTPPath = sub.casePath(cases[i].HTTPPath)
		}
	}
	got, err := conformance.Record(context.Background(), grpcAddr, httpBase, cases)
	if err != nil {
		t.Fatal(err)
	}
	normaliseResults(sub, got)
	applyAllowlist(want, got)
	diffs := conformance.Compare(want, got)
	for _, d := range diffs {
		t.Error(d)
	}
	t.Logf("%d cases compared, %d differences", len(want), len(diffs))
}
