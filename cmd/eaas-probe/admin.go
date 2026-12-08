package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"google.golang.org/protobuf/proto"
)

var flagAdmin = flag.Int("admin-port", 50099, "loopback-only control port for pushing events")

// serveAdmin exposes a loopback control surface for live experiments:
//
//	/push?event=hierarchy
//	/push?event=content&playlists=1,2
//	/push?event=metadata&track=11[&title=New+Title]
//	/push?event=perf&track=11
//	/rename?playlist=1&title=Renamed     (mutates the library, no event)
//
// Optional on /push: library=<id|none> (default: the probe library id) and
// device=<id> (default empty) to see how clients treat those event fields.
func serveAdmin(lib *probeLibrary) {
	mux := http.NewServeMux()
	mux.HandleFunc("/push", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		event := &enginelibraryv1.Event{LibraryId: probeLibraryID, DeviceId: q.Get("device")}
		if v := q.Get("library"); v == "none" {
			event.LibraryId = ""
		} else if v != "" {
			event.LibraryId = v
		}
		switch q.Get("event") {
		case "hierarchy":
			event.Data = &enginelibraryv1.Event_PlaylistHierarchyChanged{PlaylistHierarchyChanged: &enginelibraryv1.EventPlaylistHierarchyChanged{}}
		case "content":
			event.Data = &enginelibraryv1.Event_PlaylistsContentChanged{PlaylistsContentChanged: &enginelibraryv1.EventPlaylistsContentChanged{
				PlaylistId: strings.Split(q.Get("playlists"), ","),
			}}
		case "metadata", "perf":
			t := lib.track(q.Get("track"))
			if t == nil {
				http.Error(w, "unknown track", http.StatusNotFound)
				return
			}
			if title := q.Get("title"); title != "" {
				t.title = title
			}
			if q.Get("event") == "metadata" {
				event.Data = &enginelibraryv1.Event_TrackMetadataChanged{TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{
					TrackMetadata: []*enginelibraryv1.TrackMetadata{t.metadata()},
				}}
			} else {
				event.Data = &enginelibraryv1.Event_TrackPerformanceDataChanged{TrackPerformanceDataChanged: &enginelibraryv1.EventTrackPerformanceDataChanged{
					TrackPerformanceData: []*enginelibraryv1.TrackPerformanceData{{Id: t.id(), Bpm: proto.Float64(t.bpm), MainCue: &enginelibraryv1.MainCue{}}},
				}}
			}
		default:
			http.Error(w, "event must be hierarchy|content|metadata|perf", http.StatusBadRequest)
			return
		}
		delivered := probeService.broadcast(&enginelibraryv1.EventStreamResponse{Event: []*enginelibraryv1.Event{event}})
		rec.record("push", map[string]any{"event": describe(event), "delivered": delivered})
		json.NewEncoder(w).Encode(map[string]any{"delivered": delivered, "event": describe(event)})
	})
	mux.HandleFunc("/rename", func(w http.ResponseWriter, r *http.Request) {
		p := lib.findPlaylist(r.URL.Query().Get("playlist"), lib.playlists)
		if p == nil {
			http.Error(w, "unknown playlist", http.StatusNotFound)
			return
		}
		p.title = r.URL.Query().Get("title")
		rec.record("rename", map[string]any{"playlist": p.id, "title": p.title})
		fmt.Fprintf(w, "playlist %s renamed to %q\n", p.id, p.title)
	})
	if err := http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *flagAdmin), mux); err != nil {
		log.Printf("admin: %v", err)
	}
}
