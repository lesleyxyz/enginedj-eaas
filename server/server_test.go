package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"enginedj-eaas/client"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	networktrustv1 "enginedj-eaas/gen/networktrust/v1"
	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
	"enginedj-eaas/perfdata"

	"golang.org/x/net/http2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const dbID = "5fe8f859-5b7b-4884-a459-ee28e0a8afef"

type fixture struct {
	lib      *memory.Library
	srv      *Server
	c        *client.Client
	httpBase string
	ids      []library.TrackID
	cancel   context.CancelFunc
}

func bpm(v float64) *float64 { return &v }

func start(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	dir := t.TempDir()
	lib := memory.New("Test Library", dbID)
	var ids []library.TrackID
	for i, spec := range []struct {
		title, artist, genre string
		key                  library.Key
		bpm                  float64
	}{
		{"Alpha", "Ann", "House", 1, 124.4},
		{"beta", "Bob", "Techno", 5, 128.6},
		{"Gamma", "Ann", "House", library.NoKey, 0},
		{"delta", "Cid", "", 23, 174},
		{"Épsilon", "Bob", "Techno", 0, 120},
	} {
		file := filepath.Join(dir, spec.title+".wav")
		if err := os.WriteFile(file, []byte(strings.Repeat("x", 1000+i)), 0o644); err != nil {
			t.Fatal(err)
		}
		tr := library.Track{Title: spec.title, Artist: spec.artist, Genre: spec.genre, Key: spec.key, Rating: 20 * i,
			Year: 2020 + i, Length: 60 * (i + 1), Filename: spec.title + ".wav", DateAdded: time.Unix(1700000000+int64(i), 0)}
		if spec.bpm > 0 {
			tr.BPM = bpm(spec.bpm)
		}
		var perf *library.PerformanceData
		if i == 0 {
			q := perfdata.EmptyQuickCues(8)
			q.Cues[2] = perfdata.Cue{Name: "Drop", Position: 44100, Color: perfdata.ARGB{A: 255, R: 255}}
			q.MainCue, q.MainCueAdjusted = 22050, true
			perf = &library.PerformanceData{QuickCues: q.Encode(), Loops: perfdata.EncodeLoops(perfdata.EmptyLoops(8)), BPM: bpm(124.4)}
		}
		id, err := lib.AddTrack(tr, memory.Media{File: file}, []byte("art"+spec.title), perf)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	parent, _ := lib.AddPlaylist("", "Parent", ids[1], ids[0])
	lib.AddPlaylist(parent, "Child", ids[3])
	lib.AddSmartlist("", "Smart", func(tr *library.Track) bool { return tr.Genre == "House" })

	cfg := Config{Library: lib, Name: "Test Host", DiscoveryPort: -1}
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	grpcLn, _ := net.Listen("tcp4", "127.0.0.1:0")
	httpLn, _ := net.Listen("tcp4", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	go srv.ServeListeners(ctx, grpcLn, httpLn)
	<-srv.Ready()
	c, err := client.Dial(grpcLn.Addr().String(), client.Options{
		DeviceID: "0b1e5eaa-5c11-4e4a-9d00-c0ffee000001", DeviceName: "test", HTTPPort: httpLn.Addr().(*net.TCPAddr).Port,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{lib: lib, srv: srv, c: c, httpBase: "http://" + httpLn.Addr().String(), ids: ids, cancel: cancel}
	t.Cleanup(func() { c.Close(); cancel() })
	return f
}

func requireStatus(t *testing.T, err error, code codes.Code, msg string) {
	t.Helper()
	st, _ := status.FromError(err)
	if st.Code() != code || st.Message() != msg {
		t.Fatalf("status = %v %q, want %v %q", st.Code(), st.Message(), code, msg)
	}
}

func TestGetLibraryTree(t *testing.T) {
	f := start(t, nil)
	lists, err := f.c.Playlists(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 2 || lists[0].Title != "Parent" || lists[0].TrackCount != 0 || len(lists[0].Playlists) != 1 ||
		lists[1].ListType != enginelibraryv1.ListType_LIST_TYPE_SMART {
		t.Fatalf("tree = %v", lists)
	}
	if _, err := f.c.Playlists(context.Background(), dbID); err != nil {
		t.Errorf("library_id = database uuid rejected: %v", err)
	}
	_, err = f.c.Playlists(context.Background(), "garbage")
	requireStatus(t, err, codes.Aborted, "Database connection error")
}

func collect(t *testing.T, f *fixture, req *enginelibraryv1.GetTracksRequest) ([][]string, error) {
	stream, err := f.c.Library.GetTracks(context.Background(), req)
	if err != nil {
		return nil, err
	}
	var pages [][]string
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			return pages, nil
		}
		if err != nil {
			return pages, err
		}
		var titles []string
		for _, tr := range msg.Tracks {
			titles = append(titles, tr.Metadata.Title)
		}
		pages = append(pages, titles)
	}
}

func TestGetTracksPagingAndLists(t *testing.T) {
	f := start(t, nil)
	pages, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PageSize: 2, Sort: []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_TITLE}}})
	if err != nil {
		t.Fatal(err)
	}
	// ASCII-uppercase ordering: ALPHA, BETA, DELTA, GAMMA, then "ÉPSILON" (non-ASCII sorts last).
	want := [][]string{{"Alpha", "beta"}, {"delta", "Gamma"}, {"Épsilon"}}
	if len(pages) != 3 || strings.Join(pages[0], ",") != "Alpha,beta" || strings.Join(pages[1], ",") != "delta,Gamma" || pages[2][0] != "Épsilon" {
		t.Fatalf("pages = %v, want %v", pages, want)
	}
	// Playlist order, then the child's tracks.
	pages, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "1", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY,
		Sort: []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST}}})
	if err != nil || len(pages) != 1 || strings.Join(pages[0], ",") != "beta,Alpha,delta" {
		t.Fatalf("playlist pages = %v (%v)", pages, err)
	}
	// Smartlist (House) sorted by ORDER_PLAYLIST = BPM.
	lists, _ := f.c.Playlists(context.Background(), "")
	pages, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: lists[1].Id, PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_SMART,
		Sort: []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST}}})
	if err != nil || len(pages) != 1 || strings.Join(pages[0], ",") != "Gamma,Alpha" {
		t.Fatalf("smartlist pages = %v (%v)", pages, err)
	}
	if pages, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "999", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY}); err != nil || len(pages) != 0 {
		t.Errorf("unknown playlist: %v %v, want an empty OK stream", pages, err)
	}
	_, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PageSize: 0})
	requireStatus(t, err, codes.Aborted, "Invalid page size")
	// Live run 2 (tracks/playlist/id-abc): a PLAY id without digits is
	// ABORTED, not UNIMPLEMENTED as the static analysis had predicted.
	_, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "abc", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")
	_, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "nope", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_SMART})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")
	_, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PlaylistId: "-1", PageSize: 25, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")
}

func TestGetTrack(t *testing.T) {
	f := start(t, nil)
	resp, err := f.c.Track(context.Background(), "", f.ids[0].String())
	if err != nil {
		t.Fatal(err)
	}
	blob := resp.GetBlob().GetUrl()
	if !strings.HasPrefix(blob.GetUrl(), "<") || !strings.HasSuffix(blob.GetUrl(), "Alpha.wav>") || blob.GetFileSize() != 1000 {
		t.Errorf("blob = %v", blob)
	}
	md := resp.GetMetadata()
	if md.GetKey() != "8A" || md.GetBpm() != 124 || md.GetDateAdded().GetSeconds() != 1700000000 || md.GetComposer() != "" {
		t.Errorf("metadata = %v", md)
	}
	pd := resp.GetPerformanceData()
	if pd.GetId() != "" || len(pd.GetQuickCues()) != 1 || pd.GetQuickCues()[2].GetName() != "Drop" || pd.GetMainCue().GetPosition() != 22050 || pd.GetBpm() != 124.4 {
		t.Errorf("performance data = %v", pd)
	}
	other, _ := f.c.Track(context.Background(), "", f.ids[2].String())
	if other.GetMetadata().GetKey() != "8B" || other.GetMetadata().Bpm != nil {
		t.Errorf("unknown key/bpm rendered as %q / %v; Engine DJ sends 8B and no bpm", other.GetMetadata().GetKey(), other.GetMetadata().Bpm)
	}
	_, err = f.c.Track(context.Background(), "", "not an id")
	requireStatus(t, err, codes.Aborted, "Track id error")
	_, err = f.c.Track(context.Background(), "", "99 "+dbID)
	requireStatus(t, err, codes.Aborted, "Could not locate track")
}

func TestSearchAndFilters(t *testing.T) {
	f := start(t, nil)
	ctx := context.Background()
	text := "ann"
	tracks, err := f.c.Search(ctx, &enginelibraryv1.SearchTracksRequest{Query: &text, PageSize: 20,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_ARTIST}})
	if err != nil || len(tracks) != 2 {
		t.Fatalf("search ann: %d tracks, %v", len(tracks), err)
	}
	_, err = f.c.Search(ctx, &enginelibraryv1.SearchTracksRequest{Query: &text, PageSize: 20})
	requireStatus(t, err, codes.Aborted, "Query fields is empty")
	n := "124"
	_, err = f.c.Search(ctx, &enginelibraryv1.SearchTracksRequest{Query: &n, PageSize: 20,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM}})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")

	resp, err := f.c.Library.GetSearchFilters(ctx, &enginelibraryv1.GetSearchFiltersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var genres, keys []string
	for _, v := range resp.GetSearchFilters().GetGenres() {
		genres = append(genres, v.GetValue())
	}
	for _, v := range resp.GetSearchFilters().GetKeys() {
		keys = append(keys, v.GetValue())
	}
	// Camelot order: A before B within a number (1A, 1B, 2A … as Engine DJ lists them).
	if strings.Join(genres, "|") != "|House|Techno" || strings.Join(keys, "|") != "|7A|8A|8B|10A" {
		t.Errorf("genres %q keys %q", genres, keys)
	}
}

func TestSearchBPMWhenAllowed(t *testing.T) {
	f := start(t, func(c *Config) { c.Compat.AllowBPMSearch = true })
	n := "124"
	tracks, err := f.c.Search(context.Background(), &enginelibraryv1.SearchTracksRequest{Query: &n, PageSize: 20,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM}})
	if err != nil || len(tracks) != 1 || tracks[0].Metadata.Title != "Alpha" {
		t.Fatalf("bpm search: %v %v", tracks, err)
	}
}

func TestUnimplementedMethodsHaveEmptyMessages(t *testing.T) {
	f := start(t, nil)
	ctx := context.Background()
	_, err := f.c.Library.GetLibraries(ctx, &enginelibraryv1.GetLibrariesRequest{})
	requireStatus(t, err, codes.Unimplemented, "")
	_, err = f.c.Library.GetCredentials(ctx, &enginelibraryv1.GetCredentialsRequest{})
	requireStatus(t, err, codes.Unimplemented, "")
	_, err = f.c.Library.GetHistorySessions(ctx, &enginelibraryv1.GetHistorySessionsRequest{})
	requireStatus(t, err, codes.Unimplemented, "")
	_, err = f.c.Library.GetHistoryPlayedTracks(ctx, &enginelibraryv1.GetHistoryPlayedTracksRequest{})
	requireStatus(t, err, codes.Unimplemented, "")
	err = f.c.Conn().Invoke(ctx, "/no.such.Service/Method", &enginelibraryv1.GetLibraryRequest{}, &enginelibraryv1.GetLibraryResponse{})
	requireStatus(t, err, codes.Unimplemented, "")
}

func openStream(t *testing.T, f *fixture, device string) (enginelibraryv1.EngineLibraryService_EventStreamClient, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := f.c.Library.EventStream(ctx, &enginelibraryv1.EventStreamRequest{DeviceId: device})
	if err != nil {
		t.Fatal(err)
	}
	return stream, cancel
}

func nextEvents(t *testing.T, stream enginelibraryv1.EngineLibraryService_EventStreamClient) []*enginelibraryv1.Event {
	t.Helper()
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return msg.Event
}

func TestEventStreamLifecycle(t *testing.T) {
	f := start(t, nil)
	a, cancelA := openStream(t, f, "device-a")
	defer cancelA()
	first := nextEvents(t, a)
	wire, _ := proto.Marshal(&enginelibraryv1.EventStreamResponse{Event: first})
	if len(first) != 2 || first[0].GetPlaylistHierarchyChanged() == nil || first[1].GetPlaylistsContentChanged() == nil ||
		string(wire) != "\x0a\x02\x1a\x00\x0a\x02\x22\x00" {
		t.Fatalf("stream-start message = %x", wire)
	}
	dup, cancelDup := openStream(t, f, "device-a")
	defer cancelDup()
	_, err := dup.Recv()
	requireStatus(t, err, codes.Aborted, "Device id was already registered")
	empty, cancelEmpty := openStream(t, f, "")
	defer cancelEmpty()
	_, err = empty.Recv()
	requireStatus(t, err, codes.Aborted, "Device id was empty")

	// Library edits reach the stream; Resync sends the stream-start pair.
	f.lib.RenamePlaylist("1", "Renamed")
	if ev := nextEvents(t, a); len(ev) != 1 || ev[0].GetPlaylistHierarchyChanged() == nil {
		t.Fatalf("after rename: %v", ev)
	}
	f.srv.Resync()
	if ev := nextEvents(t, a); len(ev) != 2 {
		t.Fatalf("after Resync: %v", ev)
	}
}

func TestPutEventsWriteBack(t *testing.T) {
	f := start(t, nil)
	writer, cancelW := openStream(t, f, "writer")
	defer cancelW()
	other, cancelO := openStream(t, f, "other")
	defer cancelO()
	nextEvents(t, writer)
	nextEvents(t, other)

	ev := &enginelibraryv1.Event{DeviceId: "writer", Data: &enginelibraryv1.Event_TrackMetadataChanged{TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{
		TrackMetadata: []*enginelibraryv1.TrackMetadata{{Id: f.ids[1].String(), Bpm: proto.Float64(131), Key: "1", Title: "ignored"}}}}}
	if _, err := f.c.Library.PutEvents(context.Background(), &enginelibraryv1.PutEventsRequest{Events: []*enginelibraryv1.Event{ev}}); err != nil {
		t.Fatal(err)
	}
	tr, _ := f.lib.Track(context.Background(), f.ids[1])
	if *tr.BPM != 131 || tr.Key != 1 || tr.Title != "beta" {
		t.Fatalf("after PutEvents: bpm %v key %v title %q (only bpm/key may change)", *tr.BPM, tr.Key, tr.Title)
	}
	// Engine DJ (observed): the writer gets one copy, everyone else two.
	if got := nextEvents(t, other); got[0].GetTrackMetadataChanged().GetTrackMetadata()[0].GetKey() != "8A" {
		t.Fatalf("other device got %v", got)
	}
	countWithin := func(stream enginelibraryv1.EngineLibraryService_EventStreamClient) int {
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
	if extra := countWithin(other); extra != 1 {
		t.Errorf("other device received %d more copies, want 1 (two in total)", extra)
	}
	if mine := countWithin(writer); mine != 1 {
		t.Errorf("writer received %d copies, want 1", mine)
	}

	_, err := f.c.Library.PutEvents(context.Background(), &enginelibraryv1.PutEventsRequest{})
	requireStatus(t, err, codes.Aborted, "Request had no events")
	_, err = f.c.Library.PutEvents(context.Background(), &enginelibraryv1.PutEventsRequest{Events: []*enginelibraryv1.Event{{Data: &enginelibraryv1.Event_PlaylistHierarchyChanged{}}}})
	requireStatus(t, err, codes.Aborted, "Invalid event type")
}

type blockingPolicy struct {
	mu      sync.Mutex
	started chan string
}

func (b *blockingPolicy) Decide(ctx context.Context, req TrustRequest) TrustDecision {
	b.started <- req.DeviceName
	<-ctx.Done()
	return Grant
}

func TestCreateTrust(t *testing.T) {
	f := start(t, nil)
	out, err := f.c.RequestTrust(context.Background())
	if err != nil || !out.Granted {
		t.Fatalf("AcceptAll: %+v %v", out, err)
	}
	f = start(t, func(c *Config) { c.Trust = DenyAll })
	if out, err := f.c.RequestTrust(context.Background()); err != nil || !out.Denied {
		t.Fatalf("DenyAll: %+v %v", out, err)
	}

	policy := &blockingPolicy{started: make(chan string, 2)}
	f = start(t, func(c *Config) { c.Trust = policy })
	firstErr := make(chan error, 1)
	go func() {
		_, err := f.c.Trust.CreateTrust(context.Background(), &networktrustv1.CreateTrustRequest{Ed25519Pk: "same", DeviceName: "first"})
		firstErr <- err
	}()
	<-policy.started
	go f.c.Trust.CreateTrust(context.Background(), &networktrustv1.CreateTrustRequest{Ed25519Pk: "same", DeviceName: "second"})
	select {
	case err := <-firstErr:
		requireStatus(t, err, codes.Canceled, "")
	case <-time.After(3 * time.Second):
		t.Fatal("a newer request from the same device did not cancel the pending one")
	}
}

func TestHTTPFileServer(t *testing.T) {
	f := start(t, nil)
	get := func(method, path string, header map[string]string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, f.httpBase+path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	resp, body := get("GET", "/ping", nil)
	if resp.StatusCode != 200 || body != "" || resp.Header.Get("Content-Type") != "text/html" || resp.Header.Get("Date") != "" ||
		resp.Header.Get("Keep-Alive") != "timeout=5, max=5" {
		t.Errorf("/ping: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	track, _ := f.c.Track(context.Background(), "", f.ids[0].String())
	path := client.DownloadPath(track.GetBlob().GetUrl().GetUrl())
	resp, body = get("GET", path, map[string]string{"User-Agent": client.EngineOSUserAgent})
	if resp.StatusCode != 200 || len(body) != 1000 || resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("Accept-Ranges") != "" {
		t.Errorf("download: %d len %d %v", resp.StatusCode, len(body), resp.Header)
	}
	resp, _ = get("HEAD", path, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Accept-Ranges") != "bytes" || resp.ContentLength != 1000 {
		t.Errorf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
	resp, body = get("GET", path, map[string]string{"Range": "bytes=10-19"})
	if resp.StatusCode != 206 || len(body) != 10 || resp.Header.Get("Content-Range") != "bytes 10-19/1000" {
		t.Errorf("range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = get("GET", "/download/%3CC%3A%2FWindows%2Fwin.ini%3E", nil)
	if resp.StatusCode != 403 || body != "Error Status:403\x00" {
		t.Errorf("foreign path: %d %q", resp.StatusCode, body)
	}
	resp, body = get("GET", "/nope", nil)
	if resp.StatusCode != 404 || body != "Error Status:404\x00" {
		t.Errorf("unknown route: %d %q", resp.StatusCode, body)
	}
}

func TestHTTPClosesAfterFiveRequests(t *testing.T) {
	f := start(t, nil)
	conn, err := net.Dial("tcp4", strings.TrimPrefix(f.httpBase, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	for i := 1; i <= 5; i++ {
		io.WriteString(conn, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close()
		// ReadResponse consumes "Connection: close" into resp.Close.
		if resp.Close != (i == 5) {
			t.Fatalf("request %d: close=%v keep-alive=%q", i, resp.Close, resp.Header.Get("Keep-Alive"))
		}
	}
}

// Engine OS pings every ~2 s; the server must never answer GOAWAY
// too_many_pings (the bug the first probe had against an SC LIVE 4).
func TestToleratesFrequentPings(t *testing.T) {
	f := start(t, nil)
	grpcAddr, _ := f.srv.Addrs()
	conn, err := net.Dial("tcp4", grpcAddr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, http2.ClientPreface)
	fr := http2.NewFramer(conn, conn)
	fr.WriteSettings()
	goaway := make(chan *http2.GoAwayFrame, 1)
	go func() {
		for {
			frame, err := fr.ReadFrame()
			if err != nil {
				return
			}
			if g, ok := frame.(*http2.GoAwayFrame); ok {
				goaway <- g
				return
			}
		}
	}()
	for i := 0; i < 20; i++ {
		fr.WritePing(false, [8]byte{byte(i)})
		time.Sleep(25 * time.Millisecond)
	}
	select {
	case g := <-goaway:
		t.Fatalf("server sent GOAWAY %v %q", g.ErrCode, g.DebugData())
	case <-time.After(200 * time.Millisecond):
	}
}
