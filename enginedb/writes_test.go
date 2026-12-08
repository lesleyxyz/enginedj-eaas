package enginedb

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"enginedj-eaas/conformance"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/internal/synth"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
)

// observedEvent is one EventStream message seen during a write case
// (re/tools/synthlib's write-events.json).
type observedEvent struct {
	Case    string          `json:"case"`
	Stream  string          `json:"stream"`
	Message json.RawMessage `json:"message"`
}

const observerDevice = "eaas-conformance-observer"

// TestConformanceRun2Writes replays the PutEvents cases of live run 2 one
// by one, with an event stream open for the writing device and for an
// observer, exactly like synthlib's recordWrites. It compares every answer
// and read-back with Engine DJ 5.1.0's, and the events each case caused on
// each stream (their number and content, in order; how Engine DJ split them
// into messages depends on timing and is not compared).
func TestConformanceRun2Writes(t *testing.T) {
	var cases []conformance.Case
	var want []conformance.Result
	var wantEvents []observedEvent
	loadJSON(t, "writes/write-cases.json", &cases)
	loadJSON(t, "writes/write-recording.json", &want)
	loadJSON(t, "writes/write-events.json", &wantEvents)
	root := run2Library(t)
	_, grpcAddr, httpBase := serveRun2(t, root)
	sub := rootSubstitution{recorded: recordedRoot, local: filepath.ToSlash(root)}

	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var (
		mu      sync.Mutex
		current = "(open)"
		got     []observedEvent
		changed = make(chan struct{}, 64)
	)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	for _, device := range []string{synth.WriterDevice, observerDevice} {
		stream, err := enginelibraryv1.NewEngineLibraryServiceClient(conn).EventStream(ctx, &enginelibraryv1.EventStreamRequest{DeviceId: device})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				m, err := stream.Recv()
				if err != nil {
					return
				}
				raw, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
				mu.Lock()
				got = append(got, observedEvent{Case: current, Stream: device, Message: sub.answer(canonicalJSON(raw))})
				mu.Unlock()
				changed <- struct{}{}
			}
		}()
	}
	settle := func() { // wait until the streams have been quiet for a while
		for {
			select {
			case <-changed:
			case <-time.After(150 * time.Millisecond):
				return
			}
		}
	}
	settle()

	var results []conformance.Result
	for _, c := range cases {
		mu.Lock()
		current = c.Name
		mu.Unlock()
		r, err := conformance.Record(context.Background(), grpcAddr, httpBase, []conformance.Case{c})
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, r...)
		settle()
	}
	stop()
	normaliseResults(sub, results)
	applyAllowlist(want, results)
	diffs := conformance.Compare(want, results)
	for _, d := range diffs {
		t.Error(d)
	}

	mu.Lock()
	defer mu.Unlock()
	eventDiffs := compareEvents(wantEvents, got)
	for _, d := range eventDiffs {
		t.Error(d)
	}
	t.Logf("%d write cases compared, %d differences; events of %d case/stream pairs compared, %d differences",
		len(want), len(diffs), len(eventKeys(wantEvents, got)), len(eventDiffs))
}

func canonicalJSON(raw []byte) json.RawMessage {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	out, _ := json.Marshal(v)
	return out
}

type eventKey struct{ Case, Stream string }

// flatten returns, per case and stream, the events in arrival order (the
// "event" arrays of all messages concatenated), each as canonical JSON.
func flatten(evs []observedEvent) map[eventKey][]string {
	out := map[eventKey][]string{}
	for _, e := range evs {
		var m struct {
			Event []json.RawMessage `json:"event"`
		}
		json.Unmarshal(e.Message, &m)
		k := eventKey{e.Case, e.Stream}
		for _, ev := range m.Event {
			ev = canonicalJSON(ev)
			if slices.Contains(garbageMainCue, e.Case) {
				// The performance event carries the same uninitialised main
				// cue as the read-back (see allowlist_test.go).
				ev = withoutPerfMainCue(ev)
			}
			out[k] = append(out[k], string(ev))
		}
	}
	return out
}

// withoutPerfMainCue removes main_cue from a track_performance_data_changed
// event.
func withoutPerfMainCue(ev json.RawMessage) json.RawMessage {
	var v map[string]map[string][]map[string]any
	if json.Unmarshal(ev, &v) != nil {
		return ev
	}
	for _, pd := range v["track_performance_data_changed"]["track_performance_data"] {
		delete(pd, "main_cue")
	}
	out, err := json.Marshal(v)
	if err != nil {
		return ev
	}
	return out
}

func eventKeys(want, got []observedEvent) []eventKey {
	seen := map[eventKey]bool{}
	for k := range flatten(want) {
		seen[k] = true
	}
	for k := range flatten(got) {
		seen[k] = true
	}
	keys := make([]eventKey, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Case != keys[j].Case {
			return keys[i].Case < keys[j].Case
		}
		return keys[i].Stream < keys[j].Stream
	})
	return keys
}

func compareEvents(want, got []observedEvent) []string {
	w, g := flatten(want), flatten(got)
	var diffs []string
	for _, k := range eventKeys(want, got) {
		we, ge := w[k], g[k]
		if len(we) != len(ge) {
			diffs = append(diffs, fmt.Sprintf("events %s on %s: Engine DJ sent %d, we sent %d\n  want %v\n  got  %v", k.Case, k.Stream, len(we), len(ge), clip(we), clip(ge)))
			continue
		}
		for i := range we {
			if we[i] != ge[i] {
				diffs = append(diffs, fmt.Sprintf("events %s on %s: event %d differs\n  want %s\n  got  %s", k.Case, k.Stream, i, we[i], ge[i]))
			}
		}
	}
	return diffs
}

func clip(evs []string) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		if len(e) > 160 {
			e = e[:160] + "…"
		}
		out[i] = e
	}
	return out
}
