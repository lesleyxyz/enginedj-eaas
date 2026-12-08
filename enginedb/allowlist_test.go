package enginedb

import (
	"encoding/json"
	"strings"

	"enginedj-eaas/conformance"
)

// allowance removes, from both the recording and our answer of one case,
// a part that cannot be reproduced. Every entry says why.
type allowance struct {
	Case string
	Why  string
	Hide func(r *conformance.Result)
}

// allowlist is the complete list of tolerated differences from live run 2.
var allowlist = []allowance{
	{
		Case: "http/t1/range-two-ranges",
		Why: "cpp-httplib draws the multipart boundary at random (mt19937 seeded from random_device), " +
			"so the Content-Type parameter and the body differ on every request; the length, status and " +
			"other headers are still compared",
		Hide: func(r *conformance.Result) {
			if r.HTTP == nil {
				return
			}
			r.HTTP.BodySHA256 = "(random multipart boundary)"
			if ct := r.HTTP.Headers["Content-Type"]; strings.HasPrefix(ct, "multipart/byteranges; boundary=") {
				r.HTTP.Headers["Content-Type"] = "multipart/byteranges; boundary=(random)"
			}
		},
	},
}

// garbageMainCue lists the write cases whose PutEvents carried no main_cue:
// Engine DJ then stores uninitialised stack memory as the main cue (report
// 13; recorded values like 1.1e-311 with is_set_manually true), so the read
// back main_cue and the main_cue of the performance event are arbitrary.
var garbageMainCue = []string{
	"write/perf-grid-no-waveform", "write/perf-rgb-only", "write/perf-empty-waveforms", "write/perf-clear-cues",
}

func init() {
	for _, c := range garbageMainCue {
		allowlist = append(allowlist, allowance{
			Case: c + "/readback",
			Why:  "the main cue Engine DJ stored is uninitialised memory (no main_cue in the PutEvents)",
			Hide: func(r *conformance.Result) {
				for i, m := range r.Messages {
					r.Messages[i] = withoutMainCue(m, "performance_data")
				}
			},
		})
	}
}

// withoutMainCue deletes main_cue from the performance data object found
// under path (one key) or, with path "", at the top level.
func withoutMainCue(m json.RawMessage, key string) json.RawMessage {
	var v map[string]any
	if json.Unmarshal(m, &v) != nil {
		return m
	}
	obj := v
	if key != "" {
		sub, ok := v[key].(map[string]any)
		if !ok {
			return m
		}
		obj = sub
	}
	delete(obj, "main_cue")
	out, err := json.Marshal(v)
	if err != nil {
		return m
	}
	return out
}

// applyAllowlist hides the tolerated parts in both recordings.
func applyAllowlist(want, got []conformance.Result) {
	for _, a := range allowlist {
		for _, rs := range [][]conformance.Result{want, got} {
			for i := range rs {
				if rs[i].Name == a.Case {
					a.Hide(&rs[i])
				}
			}
		}
	}
}
