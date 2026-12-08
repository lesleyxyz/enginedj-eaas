package server

import (
	"context"
	"testing"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"google.golang.org/protobuf/proto"
)

func TestStoi(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"8", 8, true}, {"8A", 8, true}, {"  -3x", -3, true}, {"+24", 24, true}, {"\t7", 7, true},
		{"abc", 0, false}, {"", 0, false}, {" ", 0, false}, {"-", 0, false}, {"99999999999", 0, false},
	} {
		got, err := stoi(tc.in)
		if (err == nil) != tc.ok || (tc.ok && got != tc.want) {
			t.Errorf("stoi(%q) = %d, %v; want %d ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

// Engine DJ 5.1.0 (live run 2): a write that changes nothing (BPM 0 is
// ignored, no key) reaches only the other devices, once; an empty key is left
// alone while the BPM still applies; "8A" is key 8.
func TestPutEventsEchoAndKeys(t *testing.T) {
	f := start(t, nil)
	writer, cancelW := openStream(t, f, "writer")
	defer cancelW()
	other, cancelO := openStream(t, f, "other")
	defer cancelO()
	nextEvents(t, writer)
	nextEvents(t, other)
	put := func(md *enginelibraryv1.TrackMetadata) {
		t.Helper()
		ev := &enginelibraryv1.Event{DeviceId: "writer", Data: &enginelibraryv1.Event_TrackMetadataChanged{
			TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{TrackMetadata: []*enginelibraryv1.TrackMetadata{md}}}}
		if _, err := f.c.Library.PutEvents(context.Background(), &enginelibraryv1.PutEventsRequest{Events: []*enginelibraryv1.Event{ev}}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(stream enginelibraryv1.EngineLibraryService_EventStreamClient) int {
		n := 0
		got := make(chan int, 8)
		go func() {
			for {
				msg, err := stream.Recv()
				if err != nil {
					return
				}
				got <- len(msg.Event)
			}
		}()
		timeout := time.After(300 * time.Millisecond)
		for {
			select {
			case k := <-got:
				n += k
			case <-timeout:
				return n
			}
		}
	}

	put(&enginelibraryv1.TrackMetadata{Id: f.ids[0].String(), Bpm: proto.Float64(0)})
	if w, o := count(writer), count(other); w != 0 || o != 1 {
		t.Errorf("no-op write: writer %d, other %d events; want 0 and 1", w, o)
	}

	put(&enginelibraryv1.TrackMetadata{Id: f.ids[1].String(), Bpm: proto.Float64(141), Key: ""})
	tr, _ := f.lib.Track(context.Background(), f.ids[1])
	if *tr.BPM != 141 || tr.Key != 5 {
		t.Errorf("empty key: bpm %v key %v; want 141 and the old key 5", *tr.BPM, tr.Key)
	}

	put(&enginelibraryv1.TrackMetadata{Id: f.ids[2].String(), Key: "8A"})
	if tr, _ := f.lib.Track(context.Background(), f.ids[2]); tr.Key != 8 {
		t.Errorf(`key "8A" stored as %v, want 8`, tr.Key)
	}
}
