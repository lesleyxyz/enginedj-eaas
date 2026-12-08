package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	networktrustv1 "enginedj-eaas/gen/networktrust/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The probe library deliberately varies representations between tracks
// (key "8A" vs "Am", rating 80 vs 4) so a client's display shows which
// conventions it understands.
const probeLibraryID = "6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5"

type probeTrack struct {
	n       int
	title   string
	artist  string
	album   string
	genre   string
	key     string
	rating  uint32
	bpm     float64
	year    uint32
	file    string // served file on disk
	winPath string // path reported in TrackBlobUrl.url, wrapped in <>
	art     []byte
}

func (t *probeTrack) id() string { return fmt.Sprintf("%d %s", t.n, probeLibraryID) }

type probePlaylist struct {
	id       string
	title    string
	tracks   []int
	children []*probePlaylist
	listType enginelibraryv1.ListType
}

type probeLibrary struct {
	tracks    []*probeTrack
	playlists []*probePlaylist
}

func newProbeLibrary(dir string) (*probeLibrary, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	specs := []struct {
		title, artist, key, genre string
		bpm                       float64
		rating                    uint32
		tint                      color.RGBA
	}{
		{"Probe Beat 120", "EAAS Probe", "8A", "Techno", 120, 80, color.RGBA{0xd0, 0x30, 0x30, 0xff}},
		{"Probe Beat 128", "EAAS Probe", "Am", "House", 128, 4, color.RGBA{0x30, 0x60, 0xd0, 0xff}},
	}
	lib := &probeLibrary{}
	for i, spec := range specs {
		// A new generation gets fresh ids, titles and paths so clients cannot
		// reuse anything they cached from an earlier probe run.
		if *flagGeneration > 1 {
			spec.title = fmt.Sprintf("%s g%d", spec.title, *flagGeneration)
		}
		file := filepath.Join(dir, spec.title+".wav")
		if _, err := os.Stat(file); err != nil {
			if err := os.WriteFile(file, clickTrackWAV(spec.bpm, 30), 0o644); err != nil {
				return nil, err
			}
		}
		abs, _ := filepath.Abs(file)
		lib.tracks = append(lib.tracks, &probeTrack{
			n: (*flagGeneration-1)*10 + i + 1, title: spec.title, artist: spec.artist, album: "Probe Album", genre: spec.genre,
			key: spec.key, rating: spec.rating, bpm: spec.bpm, year: 2026,
			file: abs, winPath: `<C:\EAASProbe\` + spec.title + `.wav>`, art: coverJPEG(spec.tint),
		})
	}
	lib.playlists = []*probePlaylist{
		{id: "1", title: "Probe Playlist", tracks: []int{1, 2}, listType: enginelibraryv1.ListType_LIST_TYPE_PLAY,
			children: []*probePlaylist{{id: "2", title: "Probe Child", tracks: []int{2}, listType: enginelibraryv1.ListType_LIST_TYPE_PLAY}}},
		{id: "3", title: "Probe Smartlist", tracks: []int{1}, listType: enginelibraryv1.ListType_LIST_TYPE_SMART},
	}
	return lib, nil
}

func (l *probeLibrary) track(id string) *probeTrack {
	for _, t := range l.tracks {
		if t.id() == id || fmt.Sprint(t.n) == id {
			return t
		}
	}
	return nil
}

// trackForDownload resolves "/download/<...>" (escaped or not) to a track.
func (l *probeLibrary) trackForDownload(rest string) *probeTrack {
	if unescaped, err := url.PathUnescape(rest); err == nil {
		rest = unescaped
	}
	for _, t := range l.tracks {
		if rest == t.winPath || strings.Contains(rest, t.title) {
			return t
		}
	}
	return nil
}

func (l *probeLibrary) findPlaylist(id string, list []*probePlaylist) *probePlaylist {
	for _, p := range list {
		if p.id == id {
			return p
		}
		if found := l.findPlaylist(id, p.children); found != nil {
			return found
		}
	}
	return nil
}

func (t *probeTrack) metadata() *enginelibraryv1.TrackMetadata {
	return &enginelibraryv1.TrackMetadata{
		Id: t.id(), Title: t.title, Artist: t.artist, Album: t.album, Genre: t.genre,
		Key: t.key, Rating: t.rating, Year: t.year, LengthSeconds: 30,
		Comment: "eaas-probe", Label: "Probe Label", Composer: "Probe Composer", Remixer: "Probe Remixer",
		Bpm: proto.Float64(t.bpm), DateAdded: timestamppb.New(time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)),
	}
}

func playlistProto(p *probePlaylist) *enginelibraryv1.PlaylistMetadata {
	out := &enginelibraryv1.PlaylistMetadata{Id: p.id, Title: p.title, TrackCount: uint32(len(p.tracks)), ListType: p.listType}
	for _, child := range p.children {
		out.Playlists = append(out.Playlists, playlistProto(child))
	}
	return out
}

// ---------------------------------------------------------------- services

type trustService struct {
	networktrustv1.UnimplementedNetworkTrustServiceServer
}

func (trustService) CreateTrust(context.Context, *networktrustv1.CreateTrustRequest) (*networktrustv1.CreateTrustResponse, error) {
	return &networktrustv1.CreateTrustResponse{
		Response: &networktrustv1.CreateTrustResponse_Granted{Granted: &networktrustv1.CreateTrustGranted{}},
	}, nil
}

type libraryService struct {
	enginelibraryv1.UnimplementedEngineLibraryServiceServer
	lib *probeLibrary

	mu          sync.Mutex
	subscribers map[chan *enginelibraryv1.EventStreamResponse]string // -> client device id
}

var probeService *libraryService

func registerProbeServices(server *grpc.Server, lib *probeLibrary) {
	probeService = &libraryService{lib: lib, subscribers: map[chan *enginelibraryv1.EventStreamResponse]string{}}
	networktrustv1.RegisterNetworkTrustServiceServer(server, trustService{})
	enginelibraryv1.RegisterEngineLibraryServiceServer(server, probeService)
}

// broadcast queues resp on every open EventStream and reports how many
// streams took it.
func (s *libraryService) broadcast(resp *enginelibraryv1.EventStreamResponse) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	delivered := 0
	for ch := range s.subscribers {
		select {
		case ch <- resp:
			delivered++
		default:
		}
	}
	return delivered
}

func (s *libraryService) GetLibraries(context.Context, *enginelibraryv1.GetLibrariesRequest) (*enginelibraryv1.GetLibrariesResponse, error) {
	return &enginelibraryv1.GetLibrariesResponse{Libraries: []*enginelibraryv1.Library{{
		Id: probeLibraryID, Title: *flagName, Logo: enginelibraryv1.LibraryLogo_LIBRARY_LOGO_ENGINE,
	}}}, nil
}

func (s *libraryService) GetLibrary(context.Context, *enginelibraryv1.GetLibraryRequest) (*enginelibraryv1.GetLibraryResponse, error) {
	resp := &enginelibraryv1.GetLibraryResponse{}
	for _, p := range s.lib.playlists {
		resp.Playlists = append(resp.Playlists, playlistProto(p))
	}
	return resp, nil
}

// listTracks takes 1-based positions into the library's track list.
func (s *libraryService) listTracks(positions []int) []*enginelibraryv1.ListTrack {
	var out []*enginelibraryv1.ListTrack
	for _, pos := range positions {
		t := s.lib.tracks[pos-1]
		out = append(out, &enginelibraryv1.ListTrack{Metadata: t.metadata(), PreviewArtwork: t.art})
	}
	return out
}

func (s *libraryService) allTrackIDs() []int {
	positions := make([]int, len(s.lib.tracks))
	for i := range positions {
		positions[i] = i + 1
	}
	return positions
}

func (s *libraryService) GetTracks(req *enginelibraryv1.GetTracksRequest, stream grpc.ServerStreamingServer[enginelibraryv1.GetTracksResponse]) error {
	ids := s.allTrackIDs()
	if req.PlaylistId != "" {
		p := s.lib.findPlaylist(req.PlaylistId, s.lib.playlists)
		if p == nil {
			return status.Errorf(codes.NotFound, "playlist %q not found", req.PlaylistId)
		}
		ids = p.tracks
	}
	return stream.Send(&enginelibraryv1.GetTracksResponse{Tracks: s.listTracks(ids)})
}

func (s *libraryService) SearchTracks(req *enginelibraryv1.SearchTracksRequest, stream grpc.ServerStreamingServer[enginelibraryv1.SearchTracksResponse]) error {
	query := strings.ToLower(req.GetQuery())
	var positions []int
	for i, t := range s.lib.tracks {
		if strings.Contains(strings.ToLower(t.title+" "+t.artist+" "+t.album+" "+t.genre), query) {
			positions = append(positions, i+1)
		}
	}
	return stream.Send(&enginelibraryv1.SearchTracksResponse{Tracks: s.listTracks(positions)})
}

func (s *libraryService) GetSearchFilters(context.Context, *enginelibraryv1.GetSearchFiltersRequest) (*enginelibraryv1.GetSearchFiltersResponse, error) {
	opts := &enginelibraryv1.SearchFilterOptions{}
	seen := map[string]bool{}
	add := func(list *[]*enginelibraryv1.SearchFilterValue, kind, v string) {
		if v != "" && !seen[kind+v] {
			seen[kind+v] = true
			*list = append(*list, &enginelibraryv1.SearchFilterValue{Value: v})
		}
	}
	for _, t := range s.lib.tracks {
		add(&opts.Genres, "g", t.genre)
		add(&opts.Artists, "a", t.artist)
		add(&opts.Albums, "l", t.album)
		add(&opts.Bpms, "b", fmt.Sprint(t.bpm))
		add(&opts.Keys, "k", t.key)
	}
	return &enginelibraryv1.GetSearchFiltersResponse{SearchFilters: opts}, nil
}

func (s *libraryService) GetTrack(_ context.Context, req *enginelibraryv1.GetTrackRequest) (*enginelibraryv1.GetTrackResponse, error) {
	t := s.lib.track(req.TrackId)
	if t == nil {
		return nil, status.Errorf(codes.NotFound, "track %q not found", req.TrackId)
	}
	info, err := os.Stat(t.file)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &enginelibraryv1.GetTrackResponse{
		Blob: &enginelibraryv1.TrackBlob{Type: &enginelibraryv1.TrackBlob_Url{Url: &enginelibraryv1.TrackBlobUrl{
			Url: t.winPath, FileSize: uint32(info.Size()),
		}}},
		PerformanceData: &enginelibraryv1.TrackPerformanceData{
			Id:      t.id(),
			Bpm:     proto.Float64(t.bpm),
			MainCue: &enginelibraryv1.MainCue{},
		},
		Metadata: t.metadata(),
	}, nil
}

func (s *libraryService) EventStream(req *enginelibraryv1.EventStreamRequest, stream grpc.ServerStreamingServer[enginelibraryv1.EventStreamResponse]) error {
	ch := make(chan *enginelibraryv1.EventStreamResponse, 16)
	s.mu.Lock()
	s.subscribers[ch] = req.DeviceId
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subscribers, ch)
		s.mu.Unlock()
	}()
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case resp := <-ch:
			if err := stream.Send(resp); err != nil {
				return err
			}
		}
	}
}

func (s *libraryService) PutEvents(_ context.Context, req *enginelibraryv1.PutEventsRequest) (*enginelibraryv1.PutEventsResponse, error) {
	return &enginelibraryv1.PutEventsResponse{LatestEventProcessed: uint64(len(req.Events))}, nil
}

func (s *libraryService) GetHistorySessions(context.Context, *enginelibraryv1.GetHistorySessionsRequest) (*enginelibraryv1.GetHistorySessionsResponse, error) {
	return &enginelibraryv1.GetHistorySessionsResponse{}, nil
}

func (s *libraryService) GetHistoryPlayedTracks(context.Context, *enginelibraryv1.GetHistoryPlayedTracksRequest) (*enginelibraryv1.GetHistoryPlayedTracksResponse, error) {
	return &enginelibraryv1.GetHistoryPlayedTracksResponse{}, nil
}

// ---------------------------------------------------------------- media

// clickTrackWAV renders a 44.1 kHz 16-bit stereo PCM file with a click on
// every beat (accented on the downbeat) over a quiet bass tone.
func clickTrackWAV(bpm float64, seconds int) []byte {
	const rate = 44100
	frames := rate * seconds
	var data bytes.Buffer
	beat := 60 / bpm
	for i := 0; i < frames; i++ {
		t := float64(i) / rate
		sinceBeat := math.Mod(t, beat)
		beatIndex := int(t / beat)
		v := 0.15 * math.Sin(2*math.Pi*55*t)
		if sinceBeat < 0.03 {
			freq, amp := 1000.0, 0.5
			if beatIndex%4 == 0 {
				freq, amp = 1500, 0.8
			}
			v += amp * math.Sin(2*math.Pi*freq*sinceBeat) * (1 - sinceBeat/0.03)
		}
		sample := int16(math.Max(-1, math.Min(1, v)) * 32000)
		binary.Write(&data, binary.LittleEndian, sample)
		binary.Write(&data, binary.LittleEndian, sample)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, uint32(36+data.Len()))
	out.WriteString("WAVEfmt ")
	for _, field := range []any{uint32(16), uint16(1), uint16(2), uint32(rate), uint32(rate * 4), uint16(4), uint16(16)} {
		binary.Write(&out, binary.LittleEndian, field) // []any is not a fixed-size type; write fields one by one
	}
	out.WriteString("data")
	binary.Write(&out, binary.LittleEndian, uint32(data.Len()))
	out.Write(data.Bytes())
	return out.Bytes()
}

func coverJPEG(tint color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			shade := uint8((x + y) * 255 / 400)
			img.Set(x, y, color.RGBA{tint.R/2 + shade/2, tint.G/2 + shade/2, tint.B/2 + shade/2, 0xff})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 85})
	return b.Bytes()
}
