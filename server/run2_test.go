package server

import (
	"context"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"enginedj-eaas/client"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
	"enginedj-eaas/perfdata"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

// These tests pin server behaviour that live run 2 (Engine DJ 5.1.0,
// re/findings/20) established and that the earlier static analysis had
// wrong or left open.

func TestListSelection(t *testing.T) {
	play, unspec, smart := enginelibraryv1.ListType_LIST_TYPE_PLAY, enginelibraryv1.ListType_LIST_TYPE_UNSPECIFIED, enginelibraryv1.ListType_LIST_TYPE_SMART
	for _, tc := range []struct {
		id   string
		lt   enginelibraryv1.ListType
		kind library.ListType
		want string
		fail bool
	}{
		{"", play, library.PlayList, "", false},
		{"0", play, library.PlayList, "", false},
		{"1", play, library.PlayList, "1", false},
		{"1abc", play, library.PlayList, "1", false},
		{" 1", play, library.PlayList, "1", false},
		{"+1", play, library.PlayList, "1", false},
		{"01", play, library.PlayList, "1", false},
		{"1.5", play, library.PlayList, "1", false},
		{"4294967297", play, library.PlayList, "1", false},
		{"abc", play, 0, "", true},
		{"-1", play, 0, "", true},
		{"9223372036854775808", play, 0, "", true},
		{"1", unspec, library.PlayList, "1", false},
		{"abc", unspec, library.SmartList, "abc", false},
		{"", unspec, library.PlayList, "", false},
		{"1", smart, library.SmartList, "1", false},
		{"1", enginelibraryv1.ListType(3), library.PlayList, "1", false},
	} {
		kind, id, err := listSelection(tc.id, tc.lt)
		if (err != nil) != tc.fail || (!tc.fail && (kind != tc.kind || id != tc.want)) {
			t.Errorf("listSelection(%q, %v) = %v %q %v", tc.id, tc.lt, kind, id, err)
		}
	}
}

// querying answers GetTracks itself (TrackQuerier) and checks media
// existence without opening files (MediaStater).
type querying struct {
	*memory.Library
	mu      sync.Mutex
	queries []library.ListQuery
}

func (q *querying) QueryTracks(ctx context.Context, lq library.ListQuery) ([]*library.Track, error) {
	q.mu.Lock()
	q.queries = append(q.queries, lq)
	q.mu.Unlock()
	if lq.Type == library.SmartList {
		return nil, library.ErrNotFound
	}
	all, err := q.Library.Tracks(ctx)
	if err != nil {
		return nil, err
	}
	// A fixed order the server must keep: reverse insertion, with a duplicate.
	out := []*library.Track{}
	for i := len(all) - 1; i >= 0; i-- {
		out = append(out, all[i])
	}
	return append(out, all[0]), nil
}

func (q *querying) StatMedia(_ context.Context, path string) (int64, error) {
	if strings.HasSuffix(path, "Alpha.wav") {
		return 0, nil // exists but is empty
	}
	return 0, library.ErrNotFound
}

func TestTrackQuerierAndMediaStater(t *testing.T) {
	var q *querying
	f := start(t, func(c *Config) {
		q = &querying{Library: c.Library.(*memory.Library)}
		c.Library = q
	})
	pages, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PageSize: 3, PlaylistId: "4294967297", ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY,
		Sort: []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_TITLE}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(append(pages[0], pages[1]...), ","); got != "Épsilon,delta,Gamma,beta,Alpha" {
		t.Errorf("order %q: the server must keep the backend's order and drop duplicates", got)
	}
	q.mu.Lock()
	if lq := q.queries[0]; lq.Type != library.PlayList || lq.ID != "1" || len(lq.Sorts) != 1 {
		t.Errorf("query %+v", lq)
	}
	q.mu.Unlock()
	_, err = collect(t, f, &enginelibraryv1.GetTracksRequest{PageSize: 3, PlaylistId: "x", ListType: enginelibraryv1.ListType_LIST_TYPE_SMART})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")

	resp, err := f.c.Track(context.Background(), "", f.ids[0].String())
	if err != nil || resp.GetBlob().GetUrl().GetFileSize() != 0 {
		t.Errorf("empty media: %v %v (Engine DJ answers an existing empty file)", resp, err)
	}
	_, err = f.c.Track(context.Background(), "", f.ids[1].String())
	requireStatus(t, err, codes.Aborted, "Could not locate track")
}

func TestRun2RequestQuirks(t *testing.T) {
	f := start(t, nil)
	ctx := context.Background()
	order := []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST}}
	_, err := collect(t, f, &enginelibraryv1.GetTracksRequest{PageSize: 5, Sort: order})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")
	text := ""
	_, err = f.c.Search(ctx, &enginelibraryv1.SearchTracksRequest{Query: &text, PageSize: 5, Sort: order,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_TITLE}})
	requireStatus(t, err, codes.Aborted, "Unable to read tracks")

	_, err = f.c.Playlists(ctx, strings.ToUpper(dbID))
	requireStatus(t, err, codes.Aborted, "Database connection error")

	// GetTrack finds the id anywhere in the text and keeps the uuid's case.
	for _, id := range []string{"-" + f.ids[0].String(), "x" + f.ids[0].String() + " ", "0" + f.ids[0].String()} {
		if _, err := f.c.Track(ctx, "", id); err != nil {
			t.Errorf("GetTrack(%q): %v", id, err)
		}
	}
	_, err = f.c.Track(ctx, "", "1 "+strings.ToUpper(dbID))
	requireStatus(t, err, codes.Aborted, "Could not locate track")
	_, err = f.c.Track(ctx, "", "18446744073709551616 "+dbID)
	requireStatus(t, err, codes.Aborted, "Could not locate track")
	_, err = f.c.Track(ctx, "", "1  "+dbID)
	requireStatus(t, err, codes.Aborted, "Track id error")
}

func TestRun2PutEventsQuirks(t *testing.T) {
	f := start(t, nil)
	ctx := context.Background()
	put := func(lib string, ev *enginelibraryv1.Event) error {
		_, err := f.c.Library.PutEvents(ctx, &enginelibraryv1.PutEventsRequest{LibraryId: lib, Events: []*enginelibraryv1.Event{ev}})
		return err
	}
	meta := func(md *enginelibraryv1.TrackMetadata) *enginelibraryv1.Event {
		return &enginelibraryv1.Event{DeviceId: "d", Data: &enginelibraryv1.Event_TrackMetadataChanged{
			TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{TrackMetadata: []*enginelibraryv1.TrackMetadata{md}}}}
	}
	err := put("garbage", meta(&enginelibraryv1.TrackMetadata{Id: f.ids[1].String(), Bpm: proto.Float64(99)}))
	requireStatus(t, err, codes.Aborted, "Database connection error")
	if tr, _ := f.lib.Track(ctx, f.ids[1]); *tr.BPM == 99 {
		t.Error("a write with a foreign library_id was applied")
	}

	if err := put("", meta(&enginelibraryv1.TrackMetadata{Id: f.ids[1].String(), Key: "-1"})); err != nil {
		t.Fatal(err)
	}
	if resp, _ := f.c.Track(ctx, "", f.ids[1].String()); resp.GetMetadata().GetKey() != "" {
		t.Errorf(`key "-1" is sent as %q; Engine DJ stores -1 and sends ""`, resp.GetMetadata().GetKey())
	}

	slot9 := &enginelibraryv1.Event{DeviceId: "d", Data: &enginelibraryv1.Event_TrackPerformanceDataChanged{
		TrackPerformanceDataChanged: &enginelibraryv1.EventTrackPerformanceDataChanged{TrackPerformanceData: []*enginelibraryv1.TrackPerformanceData{{
			Id: f.ids[0].String(), QuickCues: map[uint32]*enginelibraryv1.QuickCue{9: {Name: "x", Position: 1}}}}}}}
	requireStatus(t, put("", slot9), codes.Unimplemented, "")
	if resp, _ := f.c.Track(ctx, "", f.ids[0].String()); resp.GetPerformanceData().GetQuickCues()[2].GetName() != "Drop" {
		t.Error("the failed write changed the cues")
	}
}

func TestRun2Rendering(t *testing.T) {
	neg, analysed := -5.0, 120.0
	md := trackMetadata(&library.Track{Key: library.UnnamedKey, BPM: &neg}, Compat{})
	if md.Bpm != nil || md.Key != "" {
		t.Errorf("negative BPM / key -1 rendered as %v %q; Engine DJ omits the BPM and sends \"\"", md.Bpm, md.Key)
	}
	if md := trackMetadata(&library.Track{Key: library.NoKey}, Compat{}); md.Key != "8B" {
		t.Errorf("NULL key rendered %q, want 8B", md.Key)
	}
	loops := perfdata.EmptyLoops(8)
	loops[1] = perfdata.Loop{Name: "ok", Start: 1, End: 2, StartSet: true, EndSet: true}
	loops[2] = perfdata.Loop{Name: "inf", Start: 1, End: math.Inf(1), StartSet: true, EndSet: true}
	pd := performanceData(&library.PerformanceData{Loops: perfdata.EncodeLoops(loops), HasInitialImportSource: true, BPM: &analysed})
	if len(pd.Loops) != 1 || pd.Loops[1] == nil {
		t.Errorf("loops %v: a non-finite loop point is not sent", pd.Loops)
	}
	if pd.InitialImportSource == nil || *pd.InitialImportSource != enginelibraryv1.InitialImportSource_INITIAL_IMPORT_SOURCE_UNSPECIFIED {
		t.Errorf("initial_import_source %v, want UNSPECIFIED present", pd.InitialImportSource)
	}
	nine := perfdata.EmptyQuickCues(9).Encode()
	if checkPerformanceBlobs(&library.PerformanceData{QuickCues: nine}) == nil {
		t.Error("nine quick-cue slots accepted (Engine DJ: UNIMPLEMENTED)")
	}
	if checkPerformanceBlobs(&library.PerformanceData{QuickCues: perfdata.EmptyQuickCues(8).Encode(), Loops: perfdata.EncodeLoops(loops)}) != nil {
		t.Error("valid blobs rejected")
	}
}

func TestHTTPRangesLikeCppHttplib(t *testing.T) {
	f := start(t, nil)
	track, _ := f.c.Track(context.Background(), "", f.ids[0].String())
	path := client.DownloadPath(track.GetBlob().GetUrl().GetUrl()) // 1000 bytes
	do := func(method, path, rng string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, f.httpBase+path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	for _, tc := range []struct {
		rng, contentRange string
		status, length    int
	}{
		{"bytes=0-999999999", "bytes 0-999999999/1000", 206, 1000}, // not clamped
		{"bytes=-100", "bytes 900-999/1000", 206, 100},
		{"bytes=999999-", "bytes 999999-999/1000", 416, 0}, // empty body, no error page
		{"bytes=5-2", "", 416, 17},                         // error page
		{"items=0-1", "", 416, 17},
	} {
		resp, body := do("GET", path, tc.rng)
		if resp.StatusCode != tc.status || len(body) != tc.length || resp.Header.Get("Content-Range") != tc.contentRange {
			t.Errorf("%s: %d len %d %q", tc.rng, resp.StatusCode, len(body), resp.Header.Get("Content-Range"))
		}
	}
	resp, body := do("GET", path, "bytes=0-9,20-29")
	ct := resp.Header.Get("Content-Type")
	boundary := strings.TrimPrefix(ct, "multipart/byteranges; boundary=")
	if resp.StatusCode != 206 || !strings.HasPrefix(boundary, "--cpp-httplib-multipart-data-") || len(boundary) != 45 ||
		!strings.HasSuffix(body, "--"+boundary+"--\r\n") || !strings.Contains(body, "Content-Range: bytes 20-29/1000\r\n") {
		t.Errorf("multipart: %d %q %q", resp.StatusCode, ct, body)
	}
	resp, body = do("HEAD", path, "bytes=0-99")
	if resp.StatusCode != 206 || resp.ContentLength != 100 || body != "" || resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf("HEAD with Range: %d %d %v", resp.StatusCode, resp.ContentLength, resp.Header)
	}
	resp, _ = do("HEAD", "/ping", "")
	if resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf("HEAD /ping headers %v; cpp-httplib adds Accept-Ranges to every HEAD", resp.Header)
	}
}

// Engine DJ only checks that a library track's file exists before handing
// out its URL; the memory backend has no MediaStater, so an empty file is
// still "Could not locate track" there.
func TestEmptyMediaWithoutStater(t *testing.T) {
	dir := t.TempDir()
	lib := memory.New("x", dbID)
	file := filepath.Join(dir, "empty.wav")
	os.WriteFile(file, nil, 0o644)
	id, _ := lib.AddTrack(library.Track{Title: "Empty", Key: library.NoKey}, memory.Media{File: file}, nil, nil)
	f := start(t, func(c *Config) { c.Library = lib })
	_, err := f.c.Track(context.Background(), "", id.String())
	requireStatus(t, err, codes.Aborted, "Could not locate track")
}

func TestRun2SearchFiltersBPMAndTrackTempo(t *testing.T) {
	f := start(t, nil)
	ctx := context.Background()
	q := "120"
	_, err := f.c.Library.GetSearchFilters(ctx, &enginelibraryv1.GetSearchFiltersRequest{Query: &q,
		QueryFields: []enginelibraryv1.SearchQueryField{enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM}})
	requireStatus(t, err, codes.Aborted, "Database connection error")
	// Track 2 ("beta", 128.6 BPM) has no performance data in the fixture;
	// Engine DJ still sends its tempo in performance_data.
	resp, err := f.c.Track(ctx, "", f.ids[1].String())
	if err != nil || resp.GetPerformanceData().GetBpm() != 128.6 {
		t.Errorf("performance_data.bpm = %v (%v), want 128.6", resp.GetPerformanceData().Bpm, err)
	}
}

func TestActiveOnLoadMaskLikeEngineDJ(t *testing.T) {
	loops := map[uint32]*enginelibraryv1.Loop{
		1: {ActiveOnLoad: true}, 9: {ActiveOnLoad: true}, 40: {ActiveOnLoad: true}, 31: {ActiveOnLoad: true}, 2: {},
	}
	got := performanceUpdate(&enginelibraryv1.TrackPerformanceData{Loops: loops}).ActiveOnLoadLoops
	bits := uint32(1)<<1 | 1<<9 | 1<<8 | 1<<31 // key 40 -> bit 8; bit 31 makes it negative
	want := int64(int32(bits))
	if got != want || got >= 0 {
		t.Errorf("mask %d (%#x), want %d", got, uint32(got), want)
	}
}
