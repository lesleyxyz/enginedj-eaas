package store

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enginedj-eaas/client"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"
	"enginedj-eaas/perfdata"
	"enginedj-eaas/server"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// served is a store published by server.New on loopback listeners, with a
// client talking to it like an Engine OS player.
type served struct {
	store    *Store
	srv      *server.Server
	c        *client.Client
	httpBase string
	media    string
	added    time.Time
}

func serve(t *testing.T) *served {
	t.Helper()
	ctx := context.Background()
	s := openStore(t, Options{Name: "Store Library", FolderPlaylists: true})
	added := time.Unix(1750000000, 0)
	s.now = func() time.Time { return added }
	media := t.TempDir()
	writeFile(t, media, "Set/One.mp3", cat(id3v2(4, id3Text("TIT2", encUTF8, "One"), id3Text("TPE1", encUTF8, "Ann"),
		id3Text("TCON", encUTF8, "House"), id3Text("TBPM", encUTF8, "124.4"), id3Text("TKEY", encUTF8, "Am"),
		id3Picture("image/jpeg", 3, testJPEG(t, 300, 300))), mp3Audio(framesFor(200))))
	writeFile(t, media, "Set/Two.flac", flacFile(90, vorbisComments("TITLE=Two", "ARTIST=Bob", "BPM=128.6", "INITIALKEY=12A"), nil))
	writeFile(t, media, "Three.wav", wavFile(3000))
	if res, err := s.Import(ctx, media); err != nil || res.Added != 3 {
		t.Fatalf("import: %+v, %v", res, err)
	}
	if _, err := s.CreateSmartlist(ctx, "", "Fast", Rules{Rules: []Rule{{Field: FieldBPM, Op: OpGreater, Value: "126"}}}); err != nil {
		t.Fatal(err)
	}

	srv, err := server.New(server.Config{Library: s, Name: "Test Host", DiscoveryPort: -1})
	if err != nil {
		t.Fatal(err)
	}
	grpcLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { srv.ServeListeners(sctx, grpcLn, httpLn); close(done) }()
	<-srv.Ready()
	c, err := client.Dial(grpcLn.Addr().String(), client.Options{
		DeviceID: "0b1e5eaa-5c11-4e4a-9d00-c0ffee000002", DeviceName: "store test", HTTPPort: httpLn.Addr().(*net.TCPAddr).Port,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); cancel(); <-done })
	return &served{store: s, srv: srv, c: c, httpBase: "http://" + httpLn.Addr().String(), media: media, added: added}
}

// byTitle indexes listed tracks.
func byTitle(tracks []*enginelibraryv1.ListTrack) map[string]*enginelibraryv1.ListTrack {
	out := map[string]*enginelibraryv1.ListTrack{}
	for _, tr := range tracks {
		out[tr.GetMetadata().GetTitle()] = tr
	}
	return out
}

func listTitles(tracks []*enginelibraryv1.ListTrack) string {
	var out []string
	for _, tr := range tracks {
		out = append(out, tr.GetMetadata().GetTitle())
	}
	return strings.Join(out, ",")
}

func TestServedBrowse(t *testing.T) {
	ctx := context.Background()
	f := serve(t)
	info, _ := f.store.Info(ctx)

	lists, err := f.c.Playlists(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 2 || lists[0].GetTitle() != "Set" || lists[0].GetListType() != enginelibraryv1.ListType_LIST_TYPE_PLAY ||
		lists[1].GetTitle() != "Fast" || lists[1].GetListType() != enginelibraryv1.ListType_LIST_TYPE_SMART {
		t.Fatalf("GetLibrary = %v", lists)
	}
	if _, err := f.c.Playlists(ctx, info.ID); err != nil { // exactly as stored: Engine DJ compares case-sensitively
		t.Errorf("library_id = the store's UUID: %v", err)
	}

	all, err := f.c.Tracks(ctx, client.CollectionRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := listTitles(all); got != "One,Two,Three" {
		t.Errorf("collection = %s", got)
	}
	tracks := byTitle(all)
	one := tracks["One"].GetMetadata()
	if one.GetArtist() != "Ann" || one.GetGenre() != "House" || one.GetKey() != "8A" || one.GetBpm() != 124 ||
		one.GetLengthSeconds() != 200 || one.GetDateAdded().GetSeconds() != f.added.Unix() {
		t.Errorf("One = %v", one)
	}
	if !strings.HasSuffix(one.GetId(), " "+info.ID) {
		t.Errorf("track id %q is not in this library", one.GetId())
	}
	tr, _ := f.store.Track(ctx, mustParse(t, one.GetId()))
	art, _ := f.store.Artwork(ctx, tr.ArtworkID)
	if len(art) == 0 || !bytes.Equal(tracks["One"].GetPreviewArtwork(), art) {
		t.Errorf("preview artwork: %d bytes, want the stored %d", len(tracks["One"].GetPreviewArtwork()), len(art))
	}
	if two := tracks["Two"].GetMetadata(); two.GetKey() != "12A" || two.GetBpm() != 129 || two.GetLengthSeconds() != 90 {
		t.Errorf("Two = %v", two)
	}
	if three := tracks["Three"]; three.GetMetadata().GetKey() != "8B" || three.GetMetadata().Bpm != nil || len(three.GetPreviewArtwork()) != 0 {
		t.Errorf("Three = %v (unknown key renders 8B, no bpm, no artwork)", three)
	}

	if members, err := f.c.Tracks(ctx, client.PlaylistRequest(lists[0])); err != nil || listTitles(members) != "One,Two" {
		t.Errorf("playlist Set = %s, %v", listTitles(members), err)
	}
	if members, err := f.c.Tracks(ctx, client.PlaylistRequest(lists[1])); err != nil || listTitles(members) != "Two" {
		t.Errorf("smartlist Fast = %s, %v", listTitles(members), err)
	}
	text := "ann"
	found, err := f.c.Search(ctx, &enginelibraryv1.SearchTracksRequest{Query: &text, PageSize: 25,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_ARTIST}})
	if err != nil || listTitles(found) != "One" {
		t.Errorf("search = %s, %v", listTitles(found), err)
	}
}

func mustParse(t *testing.T, id string) library.TrackID {
	t.Helper()
	tid, err := library.ParseTrackID(id)
	if err != nil {
		t.Fatal(err)
	}
	return tid
}

func TestServedTrackAndDownload(t *testing.T) {
	ctx := context.Background()
	f := serve(t)
	all, _ := f.c.Tracks(ctx, client.CollectionRequest())
	one := byTitle(all)["One"].GetMetadata()

	resp, err := f.c.Track(ctx, "", one.GetId())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.media, "Set", "One.mp3")
	data, _ := os.ReadFile(path)
	abs, _ := absPath(path)
	blob := resp.GetBlob().GetUrl()
	if blob.GetUrl() != "<"+filepath.ToSlash(abs)+">" || blob.GetFileSize() != uint32(len(data)) {
		t.Errorf("blob = %v, want <%s> %d", blob, filepath.ToSlash(abs), len(data))
	}
	if perf := resp.GetPerformanceData(); perf.GetBpm() != 124.4 || len(perf.GetBeatGrid()) != 0 {
		t.Errorf("performance data = %v", perf)
	}

	var got bytes.Buffer
	if n, err := f.c.Download(ctx, blob.GetUrl(), &got); err != nil || n != int64(len(data)) || !bytes.Equal(got.Bytes(), data) {
		t.Errorf("download: %d bytes, %v", n, err)
	}
	status := func(path string) int {
		t.Helper()
		r, err := http.Get(f.httpBase + client.DownloadPath("<"+path+">"))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return r.StatusCode
	}
	if code := status(filepath.ToSlash(filepath.Join(f.store.Dir(), DatabaseFile))); code != http.StatusForbidden {
		t.Errorf("download of a non-library file: %d, want 403", code)
	}

	// A track whose file disappeared: listed, but not loadable.
	three := byTitle(all)["Three"].GetMetadata()
	threeResp, _ := f.c.Track(ctx, "", three.GetId())
	os.Remove(filepath.Join(f.media, "Three.wav"))
	_, err = f.c.Track(ctx, "", three.GetId())
	if st, _ := status2(err); st.Code() != codes.Aborted || st.Message() != "Could not locate track" {
		t.Errorf("GetTrack of a missing file: %v", err)
	}
	if code := status(strings.Trim(threeResp.GetBlob().GetUrl().GetUrl(), "<>")); code != http.StatusNotFound {
		t.Errorf("download of a missing library file: %d, want 404", code)
	}
	if listed, _ := f.c.Tracks(ctx, client.CollectionRequest()); len(listed) != 3 {
		t.Errorf("%d tracks listed after a file went missing", len(listed))
	}
}

func status2(err error) (*status.Status, bool) { return status.FromError(err) }

// eventStream delivers the messages of one EventStream.
type eventStream <-chan []*enginelibraryv1.Event

// events returns what the stream delivers until it is quiet.
func events(t *testing.T, stream eventStream, quiet time.Duration) []*enginelibraryv1.Event {
	t.Helper()
	var out []*enginelibraryv1.Event
	for {
		select {
		case evs, ok := <-stream:
			if !ok {
				return out
			}
			out = append(out, evs...)
		case <-time.After(quiet):
			return out
		}
	}
}

// openEvents opens an EventStream for device, read by one goroutine, and
// consumes the stream-start pair.
func openEvents(t *testing.T, f *served, device string) eventStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := f.c.Library.EventStream(ctx, &enginelibraryv1.EventStreamRequest{DeviceId: device})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan []*enginelibraryv1.Event, 64)
	go func() {
		defer close(ch)
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			ch <- msg.Event
		}
	}()
	if first := events(t, ch, 300*time.Millisecond); len(first) != 2 {
		t.Fatalf("stream start = %v", first)
	}
	return ch
}

func TestServedPutEvents(t *testing.T) {
	ctx := context.Background()
	f := serve(t)
	all, _ := f.c.Tracks(ctx, client.CollectionRequest())
	id := byTitle(all)["Three"].GetMetadata().GetId()
	writer := openEvents(t, f, "writer")
	other := openEvents(t, f, "other")

	// Analysis: only bpm and key are applied.
	_, err := f.c.PutEvents(ctx, "", &enginelibraryv1.Event{DeviceId: "writer", Data: &enginelibraryv1.Event_TrackMetadataChanged{
		TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{TrackMetadata: []*enginelibraryv1.TrackMetadata{
			{Id: id, Bpm: proto.Float64(130.2), Key: "3", Title: "ignored"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := f.store.Track(ctx, mustParse(t, id))
	if bpmOf(tr) != 130.2 || tr.Key != 3 || tr.Title != "Three" {
		t.Errorf("after metadata put: %+v (bpm %v)", *tr, bpmOf(tr))
	}
	// Engine DJ's echo pattern: the writer gets one copy, others two. A
	// Watch change from the store would add one more.
	if n := len(events(t, other, 300*time.Millisecond)); n != 2 {
		t.Errorf("other device got %d metadata events, want 2", n)
	}
	if n := len(events(t, writer, 300*time.Millisecond)); n != 1 {
		t.Errorf("writer got %d metadata events, want 1", n)
	}

	// Performance data: stored with Engine DJ's rules, served back.
	grid := perfdata.NewConstantBeatGrid(44100, 44100*3, 130.2, 0).Encode()
	_, err = f.c.PutEvents(ctx, "", &enginelibraryv1.Event{DeviceId: "writer", Data: &enginelibraryv1.Event_TrackPerformanceDataChanged{
		TrackPerformanceDataChanged: &enginelibraryv1.EventTrackPerformanceDataChanged{TrackPerformanceData: []*enginelibraryv1.TrackPerformanceData{{
			Id: id, BeatGrid: grid, OverviewWaveform: []byte{0, 0, 0, 0}, OverviewWaveformRgb: []byte{0, 0, 0, 0},
			QuickCues: map[uint32]*enginelibraryv1.QuickCue{3: {Name: "Drop", Position: 22050, Color: &enginelibraryv1.Color{R: 255, A: 255}}},
			MainCue:   &enginelibraryv1.MainCue{Position: 1000, IsSetManually: true},
			Loops:     map[uint32]*enginelibraryv1.Loop{1: {Name: "L", LoopIn: proto.Float64(100), LoopOut: proto.Float64(200), ActiveOnLoad: true, Color: &enginelibraryv1.Color{B: 9, A: 255}}},
		}}}}})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := f.store.PerformanceData(ctx, mustParse(t, id))
	if p == nil || !bytes.Equal(p.BeatGrid, grid) || !bytes.Equal(p.OverviewWaveformRGB, []byte{0, 0, 0, 0}) || p.ActiveOnLoadLoops != 2 {
		t.Fatalf("stored performance data = %+v", p)
	}
	resp, err := f.c.Track(ctx, "", id)
	if err != nil {
		t.Fatal(err)
	}
	perf := resp.GetPerformanceData()
	if !bytes.Equal(perf.GetBeatGrid(), grid) || perf.GetQuickCues()[3].GetName() != "Drop" || perf.GetMainCue().GetPosition() != 1000 ||
		!perf.GetLoops()[1].GetActiveOnLoad() || perf.GetBpm() != 130.2 {
		t.Errorf("GetTrack performance data = %v", perf)
	}
	if n := len(events(t, other, 300*time.Millisecond)); n != 1 {
		t.Errorf("other device got %d performance events, want 1", n)
	}
	if n := len(events(t, writer, 300*time.Millisecond)); n != 0 {
		t.Errorf("writer got %d performance events, want 0", n)
	}

	// Store edits reach players through Watch.
	if _, err := f.store.CreatePlaylist(ctx, "", "New"); err != nil {
		t.Fatal(err)
	}
	got := events(t, other, 300*time.Millisecond)
	if len(got) != 1 || got[0].GetPlaylistHierarchyChanged() == nil {
		t.Errorf("after CreatePlaylist: %v", got)
	}
	if err := f.store.UpdateTrack(ctx, mustParse(t, id), func(tr *library.Track) { tr.Title = "Renamed" }); err != nil {
		t.Fatal(err)
	}
	var renamed bool
	for _, e := range events(t, other, 300*time.Millisecond) {
		for _, md := range e.GetTrackMetadataChanged().GetTrackMetadata() {
			renamed = renamed || md.GetTitle() == "Renamed"
		}
	}
	if !renamed {
		t.Error("a metadata edit did not reach the player")
	}
}
