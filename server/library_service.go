package server

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Statuses and messages Engine DJ 5.1.0 answers with (all data and
// validation errors are ABORTED).
var (
	errDatabaseConnection = status.Error(codes.Aborted, "Database connection error")
	errInvalidPageSize    = status.Error(codes.Aborted, "Invalid page size")
	errUnableToReadTracks = status.Error(codes.Aborted, "Unable to read tracks")
	errQueryFieldsEmpty   = status.Error(codes.Aborted, "Query fields is empty")
	errTrackID            = status.Error(codes.Aborted, "Track id error")
	errCouldNotLocate     = status.Error(codes.Aborted, "Could not locate track")
	errNoEvents           = status.Error(codes.Aborted, "Request had no events")
	errInvalidEventType   = status.Error(codes.Aborted, "Invalid event type")
	errDataError          = status.Error(codes.Aborted, "Data error")
	errWriteFailed        = status.Error(codes.Aborted, "TrackWriterHandler write failed")
	errEventWriteFailed   = status.Error(codes.Aborted, "Write to event stream failed")
	// Engine DJ registers no handler for GetLibraries, GetCredentials and the
	// history calls: gRPC answers UNIMPLEMENTED with an empty message.
	errUnimplemented = status.Error(codes.Unimplemented, "")
)

type libraryService struct {
	enginelibraryv1.UnimplementedEngineLibraryServiceServer
	srv *Server
}

func (s *libraryService) lib() library.Library { return s.srv.cfg.Library }

// libraryOK reports whether library_id selects this library: "" (all
// libraries, what every client sends) or the database UUID exactly as
// stored (Engine DJ compares case-sensitively: an upper-case variant is a
// "Database connection error", live run 2).
func (s *libraryService) libraryOK(ctx context.Context, id string) bool {
	if id == "" {
		return true
	}
	info, err := s.lib().Info(ctx)
	return err == nil && len(id) == 36 && id == info.ID
}

func (s *libraryService) GetLibraries(context.Context, *enginelibraryv1.GetLibrariesRequest) (*enginelibraryv1.GetLibrariesResponse, error) {
	return nil, errUnimplemented
}

func (s *libraryService) GetCredentials(context.Context, *enginelibraryv1.GetCredentialsRequest) (*enginelibraryv1.GetCredentialsResponse, error) {
	return nil, errUnimplemented
}

func (s *libraryService) GetHistorySessions(context.Context, *enginelibraryv1.GetHistorySessionsRequest) (*enginelibraryv1.GetHistorySessionsResponse, error) {
	return nil, errUnimplemented
}

func (s *libraryService) GetHistoryPlayedTracks(context.Context, *enginelibraryv1.GetHistoryPlayedTracksRequest) (*enginelibraryv1.GetHistoryPlayedTracksResponse, error) {
	return nil, errUnimplemented
}

// GetLibrary returns the playlist tree; track_count is always 0.
func (s *libraryService) GetLibrary(ctx context.Context, req *enginelibraryv1.GetLibraryRequest) (*enginelibraryv1.GetLibraryResponse, error) {
	if !s.libraryOK(ctx, req.GetLibraryId()) {
		return nil, errDatabaseConnection
	}
	lists, err := s.lib().Playlists(ctx)
	if err != nil {
		return nil, errDatabaseConnection
	}
	return &enginelibraryv1.GetLibraryResponse{Playlists: playlistTree(lists)}, nil
}

func playlistTree(lists []*library.Playlist) []*enginelibraryv1.PlaylistMetadata {
	var out []*enginelibraryv1.PlaylistMetadata
	for _, p := range lists {
		listType := enginelibraryv1.ListType_LIST_TYPE_PLAY
		if p.Type == library.SmartList {
			listType = enginelibraryv1.ListType_LIST_TYPE_SMART
		}
		out = append(out, &enginelibraryv1.PlaylistMetadata{
			Id: p.ID, Title: p.Title, ListType: listType, Playlists: playlistTree(p.Children),
		})
	}
	return out
}

// GetTracks streams a list in batches of page_size until it is exhausted.
func (s *libraryService) GetTracks(req *enginelibraryv1.GetTracksRequest, stream grpc.ServerStreamingServer[enginelibraryv1.GetTracksResponse]) error {
	ctx := stream.Context()
	if req.GetPageSize() == 0 {
		return errInvalidPageSize
	}
	if !s.libraryOK(ctx, req.GetLibraryId()) {
		return errUnableToReadTracks
	}
	kind, id, err := listSelection(req.GetPlaylistId(), req.GetListType())
	if err != nil {
		return err
	}
	filters, sorts := toFilters(req.GetFilters(), s.srv.cfg.Compat), toSorts(req.GetSort())
	if kind == library.PlayList && id == "" && hasPlaylistOrder(sorts) {
		// The collection has no playlist order: Engine DJ's SQL fails
		// ("no such column: trackNumber").
		return errUnableToReadTracks
	}
	var result []*library.Track
	if querier, ok := s.lib().(library.TrackQuerier); ok {
		tracks, err := querier.QueryTracks(ctx, library.ListQuery{Type: kind, ID: id, Filters: filters, Sorts: sorts})
		if err != nil {
			return errUnableToReadTracks
		}
		result, _ = distinct(tracks)
	} else {
		members, order, err := s.resolveList(ctx, kind, id)
		if err != nil {
			return err
		}
		result = library.Select(members, library.Selection{Filters: filters, Sorts: sorts, Order: order})
	}
	return sendPages(ctx, s.lib(), s.srv.cfg.Compat, result, int(req.GetPageSize()), func(page []*enginelibraryv1.ListTrack) error {
		return stream.Send(&enginelibraryv1.GetTracksResponse{Tracks: page})
	})
}

// listSelection interprets playlist_id and list_type the way Engine DJ
// 5.1.0 does (live run 2). PLAY ids are parsed with std::stoll (leading
// space, a sign and trailing text are accepted: " 1", "+1", "1abc" and "1.5"
// all name playlist 1; no digits or out of int64 range: ABORTED "Unable to
// read tracks") and reduced to 32 bits ("4294967297" is playlist 1); 0 is the
// collection and negative ids fail. UNSPECIFIED (and unknown list types) take
// "" as the collection, a whole number as a playlist and anything else as a
// smartlist id; SMART ids are smartlist ids as given.
func listSelection(playlistID string, listType enginelibraryv1.ListType) (library.ListType, string, error) {
	if listType > enginelibraryv1.ListType_LIST_TYPE_SMART {
		listType = enginelibraryv1.ListType_LIST_TYPE_UNSPECIFIED
	}
	var n int64
	switch listType {
	case enginelibraryv1.ListType_LIST_TYPE_SMART:
		return library.SmartList, playlistID, nil
	case enginelibraryv1.ListType_LIST_TYPE_PLAY:
		if playlistID == "" {
			return library.PlayList, "", nil
		}
		v, err := stoll(playlistID)
		if err != nil {
			return 0, "", errUnableToReadTracks
		}
		n = v
	default:
		if playlistID == "" {
			return library.PlayList, "", nil
		}
		v, err := strconv.ParseInt(strings.TrimSpace(playlistID), 10, 64)
		if err != nil {
			return library.SmartList, playlistID, nil
		}
		n = v
	}
	list := int32(n) // Engine DJ keeps the low 32 bits of the list id
	switch {
	case list < 0:
		return 0, "", errUnableToReadTracks
	case list == 0:
		return library.PlayList, "", nil
	}
	return library.PlayList, strconv.FormatInt(int64(list), 10), nil
}

// stoll parses like C++ std::stoll in base 10: leading white space, an
// optional sign, at least one digit; trailing text is ignored.
func stoll(s string) (int64, error) {
	i := 0
	for i < len(s) && isCSpace(s[i]) {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == digits {
		return 0, strconv.ErrSyntax
	}
	return strconv.ParseInt(s[start:i], 10, 64)
}

// isCSpace is isspace in the C locale.
func isCSpace(c byte) bool { return c == ' ' || (c >= 9 && c <= 13) }

func hasPlaylistOrder(sorts []library.Sort) bool {
	for _, so := range sorts {
		if so.Column == library.ColumnPlaylistOrder {
			return true
		}
	}
	return false
}

// resolveList picks the tracks of the collection (PlayList ""), a
// playlist or a smartlist for backends without library.TrackQuerier.
func (s *libraryService) resolveList(ctx context.Context, kind library.ListType, id string) ([]*library.Track, map[library.TrackID]int, error) {
	lister, _ := s.lib().(library.TrackLister)
	listed := func(kind library.ListType, id string) ([]*library.Track, map[library.TrackID]int, error) {
		tracks, err := lister.ListTracks(ctx, kind, id)
		if err != nil {
			return nil, nil, errUnableToReadTracks
		}
		members, order := distinct(tracks)
		return members, order, nil
	}
	collection := func() ([]*library.Track, error) {
		all, err := s.lib().Tracks(ctx)
		if err != nil {
			return nil, errUnableToReadTracks
		}
		return all, nil
	}
	if kind == library.PlayList && id == "" {
		if lister != nil {
			members, _, err := listed(library.PlayList, "")
			return members, nil, err
		}
		all, err := collection()
		return all, nil, err
	}
	if kind == library.PlayList {
		if lister != nil {
			return listed(library.PlayList, id)
		}
		ids, err := s.lib().PlaylistTracks(ctx, id)
		if err != nil {
			return nil, nil, errUnableToReadTracks
		}
		all, err := collection()
		if err != nil {
			return nil, nil, err
		}
		members, order := pick(ctx, s.lib(), all, ids)
		return members, order, nil
	}
	if lister != nil {
		members, _, err := listed(library.SmartList, id)
		return members, nil, err // ORDER_PLAYLIST sorts smartlists by BPM
	}
	ids, err := s.lib().SmartlistTracks(ctx, id)
	if err != nil {
		return nil, nil, errUnableToReadTracks
	}
	all, err := collection()
	if err != nil {
		return nil, nil, err
	}
	members, _ := pick(ctx, s.lib(), all, ids)
	return members, nil, nil // ORDER_PLAYLIST sorts smartlists by BPM
}

// distinct drops repeated tracks (Engine DJ selects DISTINCT) and returns
// each track's position.
func distinct(tracks []*library.Track) ([]*library.Track, map[library.TrackID]int) {
	order := make(map[library.TrackID]int, len(tracks))
	members := make([]*library.Track, 0, len(tracks))
	for _, t := range tracks {
		if t == nil {
			continue
		}
		if _, dup := order[t.ID]; dup {
			continue
		}
		order[t.ID] = len(members)
		members = append(members, t)
	}
	return members, order
}

// pick returns the tracks with the given ids in order, each once (Engine DJ
// selects DISTINCT), plus each track's position. Ids outside the collection
// are looked up with Library.Track (virtual tracks a backend computes on
// demand); ids that do not resolve are skipped like Engine DJ's dangling
// playlist entries.
func pick(ctx context.Context, lib library.Library, all []*library.Track, ids []library.TrackID) ([]*library.Track, map[library.TrackID]int) {
	byID := make(map[library.TrackID]*library.Track, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}
	order := make(map[library.TrackID]int, len(ids))
	members := make([]*library.Track, 0, len(ids))
	for _, id := range ids {
		t, ok := byID[id]
		if !ok {
			if t, _ = lib.Track(ctx, id); t == nil {
				continue
			}
		}
		if _, dup := order[id]; dup {
			continue
		}
		order[id] = len(members)
		members = append(members, t)
	}
	return members, order
}

// sendPages streams tracks in pages of pageSize; nothing is sent for an
// empty result (the call ends OK without messages).
func sendPages(ctx context.Context, lib library.Library, c Compat, tracks []*library.Track, pageSize int, send func([]*enginelibraryv1.ListTrack) error) error {
	for start := 0; start < len(tracks); start += pageSize {
		if ctx.Err() != nil {
			return status.Error(codes.Canceled, "")
		}
		end := min(start+pageSize, len(tracks))
		page := make([]*enginelibraryv1.ListTrack, 0, end-start)
		for _, t := range tracks[start:end] {
			page = append(page, listTrack(ctx, lib, t, c))
		}
		if err := send(page); err != nil {
			if ctx.Err() != nil {
				return status.Error(codes.Canceled, "")
			}
			return errWriteFailed
		}
	}
	return nil
}

// SearchTracks streams search results like GetTracks.
func (s *libraryService) SearchTracks(req *enginelibraryv1.SearchTracksRequest, stream grpc.ServerStreamingServer[enginelibraryv1.SearchTracksResponse]) error {
	ctx := stream.Context()
	if req.GetPageSize() == 0 {
		return errInvalidPageSize
	}
	if len(req.GetQueryFields()) == 0 {
		return errQueryFieldsEmpty
	}
	if !s.libraryOK(ctx, req.GetLibraryId()) {
		return errUnableToReadTracks
	}
	query := library.SearchQuery{
		Text:    req.GetQuery(),
		Fields:  toQueryColumns(req.GetQueryFields()),
		Filters: toFilters(req.GetFilters(), s.srv.cfg.Compat),
		Sorts:   toSorts(req.GetSort()),
	}
	if hasPlaylistOrder(query.Sorts) {
		// A search has no playlist order: Engine DJ's SQL fails (live run 2).
		return errUnableToReadTracks
	}
	if searcher, ok := s.lib().(library.Searcher); ok {
		result, err := searcher.SearchTracks(ctx, query)
		if err != nil {
			return errUnableToReadTracks
		}
		return sendPages(ctx, s.lib(), s.srv.cfg.Compat, result, int(req.GetPageSize()), func(page []*enginelibraryv1.ListTrack) error {
			return stream.Send(&enginelibraryv1.SearchTracksResponse{Tracks: page})
		})
	}
	if !s.srv.cfg.Compat.AllowBPMSearch && strings.TrimSpace(req.GetQuery()) != "" {
		for _, f := range req.GetQueryFields() {
			if f == enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM {
				return errUnableToReadTracks // Engine DJ: "no such column: combinedBPM"
			}
		}
	}
	all, err := s.lib().Tracks(ctx)
	if err != nil {
		return errUnableToReadTracks
	}
	result := library.Search(all, query)
	return sendPages(ctx, s.lib(), s.srv.cfg.Compat, result, int(req.GetPageSize()), func(page []*enginelibraryv1.ListTrack) error {
		return stream.Send(&enginelibraryv1.SearchTracksResponse{Tracks: page})
	})
}

// GetSearchFilters returns the distinct genres, artists, albums, BPMs and
// keys of the tracks matching the optional query.
func (s *libraryService) GetSearchFilters(ctx context.Context, req *enginelibraryv1.GetSearchFiltersRequest) (*enginelibraryv1.GetSearchFiltersResponse, error) {
	if !s.libraryOK(ctx, req.GetLibraryId()) {
		return nil, errDatabaseConnection
	}
	opts := &enginelibraryv1.SearchFilterOptions{}
	query := library.SearchQuery{Text: req.GetQuery(), Fields: toQueryColumns(req.GetQueryFields())}
	var o library.FilterOptions
	if provider, ok := s.lib().(library.FilterProvider); ok {
		var err error
		if o, err = provider.SearchFilters(ctx, query); err != nil {
			return nil, errDatabaseConnection
		}
	} else {
		if len(req.GetQueryFields()) == 0 && strings.TrimSpace(req.GetQuery()) != "" {
			return &enginelibraryv1.GetSearchFiltersResponse{SearchFilters: opts}, nil
		}
		if !s.srv.cfg.Compat.AllowBPMSearch && strings.TrimSpace(req.GetQuery()) != "" &&
			slices.Contains(req.GetQueryFields(), enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM) {
			// Engine DJ's genre query fails ("no such column: combinedBPM")
			// and the caught error is reported like a connection failure
			// (live run 2, filters/bpm-field).
			return nil, errDatabaseConnection
		}
		all, err := s.lib().Tracks(ctx)
		if err != nil {
			return nil, errDatabaseConnection
		}
		o = library.Options(all, query)
	}
	values := func(in []string) []*enginelibraryv1.SearchFilterValue {
		out := make([]*enginelibraryv1.SearchFilterValue, len(in))
		for i, v := range in {
			out[i] = &enginelibraryv1.SearchFilterValue{Value: v}
		}
		return out
	}
	if s.srv.cfg.Compat.FixPlayerFilters {
		// Players list an empty BPM as "No Bpm" and fail to open it.
		o.BPMs = slices.DeleteFunc(slices.Clone(o.BPMs), func(v string) bool { return v == "" })
	}
	opts.Genres, opts.Artists, opts.Albums, opts.Bpms, opts.Keys = values(o.Genres), values(o.Artists), values(o.Albums), values(o.BPMs), values(o.Keys)
	return &enginelibraryv1.GetSearchFiltersResponse{SearchFilters: opts}, nil
}

// GetTrack returns where to download a track plus its performance data and
// metadata. The file must exist, as Engine DJ checks before answering.
func (s *libraryService) GetTrack(ctx context.Context, req *enginelibraryv1.GetTrackRequest) (*enginelibraryv1.GetTrackResponse, error) {
	id, err := library.FindTrackID(req.GetTrackId())
	switch {
	case errors.Is(err, library.ErrTrackNumberRange):
		// Engine DJ 5.1.0 crashes here (std::stoul out_of_range); answer as
		// for any track that is not there.
		return nil, errCouldNotLocate
	case err != nil:
		return nil, errTrackID
	}
	if !s.libraryOK(ctx, req.GetLibraryId()) {
		return nil, errDatabaseConnection
	}
	t, err := s.lib().Track(ctx, id)
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			return nil, errCouldNotLocate
		}
		return nil, errDatabaseConnection
	}
	size, err := s.mediaSize(ctx, t.Media.Path)
	if err != nil {
		return nil, errCouldNotLocate
	}
	perf, err := s.lib().PerformanceData(ctx, id)
	if err != nil && !errors.Is(err, library.ErrNotFound) {
		return nil, errDatabaseConnection
	}
	if err := checkPerformanceBlobs(perf); err != nil {
		// Engine DJ's blob parsers throw on a slot count other than 8; the
		// exception escapes to gRPC: UNIMPLEMENTED "" (live run 2, track 47).
		return nil, errUnimplemented
	}
	if obs, ok := s.lib().(library.LoadObserver); ok {
		go obs.TrackLoading(context.WithoutCancel(ctx), id)
	}
	pd := performanceData(perf)
	if pd.Bpm == nil && t.BPM != nil {
		// Engine DJ reads the tempo from the track row, so it is sent even
		// when the backend has no performance data for the track.
		pd.Bpm = proto.Float64(*t.BPM)
	}
	return &enginelibraryv1.GetTrackResponse{
		Blob: &enginelibraryv1.TrackBlob{Type: &enginelibraryv1.TrackBlob_Url{Url: &enginelibraryv1.TrackBlobUrl{
			Url: "<" + t.Media.Path + ">", FileSize: fileSize(size),
		}}},
		PerformanceData: pd,
		Metadata:        trackMetadata(t, s.srv.cfg.Compat),
	}, nil
}

// mediaSize checks that a track's media exists and returns its size, with
// library.MediaStater when the backend has it (Engine DJ only checks
// existence, so an empty file passes), else by opening it.
func (s *libraryService) mediaSize(ctx context.Context, path string) (int64, error) {
	if st, ok := s.lib().(library.MediaStater); ok {
		return st.StatMedia(ctx, path)
	}
	f, err := s.lib().OpenMedia(ctx, path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Size(), nil
}

// PutEvents applies what a player wrote back (analysis, cues, loops) and
// tells the other players.
func (s *libraryService) PutEvents(ctx context.Context, req *enginelibraryv1.PutEventsRequest) (*enginelibraryv1.PutEventsResponse, error) {
	if len(req.GetEvents()) == 0 {
		return nil, errNoEvents
	}
	writer, _ := s.lib().(library.Writer)
	for _, e := range req.GetEvents() {
		switch d := e.GetData().(type) {
		case *enginelibraryv1.Event_TrackMetadataChanged:
			for _, md := range d.TrackMetadataChanged.GetTrackMetadata() {
				if !s.libraryOK(ctx, req.GetLibraryId()) {
					return nil, errDatabaseConnection
				}
				if err := s.applyMetadata(ctx, writer, md, e.GetDeviceId()); err != nil {
					return nil, err
				}
			}
		case *enginelibraryv1.Event_TrackPerformanceDataChanged:
			for _, pd := range d.TrackPerformanceDataChanged.GetTrackPerformanceData() {
				if !s.libraryOK(ctx, req.GetLibraryId()) {
					return nil, errDatabaseConnection
				}
				if err := s.applyPerformance(ctx, writer, pd, e.GetDeviceId()); err != nil {
					return nil, err
				}
			}
		default:
			return nil, errInvalidEventType
		}
	}
	return &enginelibraryv1.PutEventsResponse{}, nil
}

// putTrackID parses a PutEvents track id with Engine DJ's search pattern;
// ids that do not contain one are a "Data error".
func putTrackID(s string) (library.TrackID, error) {
	id, err := library.FindTrackID(s)
	switch {
	case errors.Is(err, library.ErrTrackNumberRange):
		return id, errCouldNotLocate // Engine DJ would crash (std::stoul)
	case err != nil:
		return id, errDataError
	}
	return id, nil
}

func (s *libraryService) applyMetadata(ctx context.Context, w library.Writer, md *enginelibraryv1.TrackMetadata, origin string) error {
	id, err := putTrackID(md.GetId())
	if err != nil {
		return err
	}
	update := library.AnalysisUpdate{}
	if md.Bpm != nil && md.GetBpm() > 0 {
		bpm := md.GetBpm()
		update.BPM = &bpm
	}
	if md.GetKey() != "" { // an empty key is left alone (live run 2)
		n, err := stoi(md.GetKey())
		if err != nil {
			// std::stoi throws; the gRPC reactor getter catches it and the
			// call ends UNIMPLEMENTED "" (events before this one stay applied).
			return errUnimplemented
		}
		key := library.Key(n)
		if n == -1 {
			// Engine DJ stores -1, which it sends as "" (unlike a NULL key).
			key = library.UnnamedKey
		}
		update.Key = &key
	}
	before, _ := s.lib().Track(ctx, id)
	if w != nil {
		if err := w.UpdateTrackAnalysis(ctx, id, update); err != nil {
			if errors.Is(err, library.ErrNotFound) {
				return errCouldNotLocate
			}
			return errDataError
		}
	}
	after, _ := s.lib().Track(ctx, id)
	events := s.srv.trackEvents(ctx, []library.TrackID{id})
	// Engine DJ's track save announces a change to every device (the writer
	// included) only when BPM or key really changed; the handler then tells
	// every other device. Writer: 1 event or none; others: 2 or 1.
	if !s.srv.cfg.Compat.SingleWriteEvent && analysisChanged(before, after) {
		s.srv.hub.broadcast(events, "")
	}
	s.srv.hub.broadcast(events, origin)
	return nil
}

// analysisChanged reports whether a write changed what players see of a
// track's analysis (tempo or key).
func analysisChanged(before, after *library.Track) bool {
	if before == nil || after == nil {
		return before != after
	}
	if before.Key != after.Key || (before.BPM == nil) != (after.BPM == nil) {
		return true
	}
	return before.BPM != nil && *before.BPM != *after.BPM
}

// stoi parses like C++ std::stoi: leading white space, an optional sign and
// at least one digit; anything after the digits is ignored ("8A" is 8).
func stoi(s string) (int, error) {
	i := 0
	for i < len(s) && strings.IndexByte(" \t\n\v\f\r", s[i]) >= 0 {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == digits {
		return 0, strconv.ErrSyntax
	}
	n, err := strconv.ParseInt(s[start:i], 10, 32) // std::stoi: out_of_range beyond int
	return int(n), err
}

func (s *libraryService) applyPerformance(ctx context.Context, w library.Writer, pd *enginelibraryv1.TrackPerformanceData, origin string) error {
	id, err := putTrackID(pd.GetId())
	if err != nil {
		return err
	}
	for slot := range pd.GetQuickCues() {
		if slot >= 8 {
			// Engine DJ's CueData::setLabel throws out_of_range; nothing of
			// this event is stored and the call ends UNIMPLEMENTED "" (live
			// run 2, write/perf-slot-9).
			return errUnimplemented
		}
	}
	if w != nil {
		if err := w.UpdatePerformanceData(ctx, id, performanceUpdate(pd)); err != nil {
			if errors.Is(err, library.ErrNotFound) {
				return errCouldNotLocate
			}
			return errDataError
		}
	}
	s.srv.hub.broadcast(s.srv.performanceEvents(ctx, []library.TrackID{id}), origin)
	return nil
}

// EventStream keeps a player informed about library changes. Every stream
// starts with the hierarchy/content pair; later events are coalesced while
// a write is in flight.
func (s *libraryService) EventStream(req *enginelibraryv1.EventStreamRequest, stream grpc.ServerStreamingServer[enginelibraryv1.EventStreamResponse]) error {
	sub, err := s.srv.hub.register(req.GetDeviceId())
	if err != nil {
		return err
	}
	defer s.srv.hub.unregister(sub)
	ctx := stream.Context()
	for {
		select {
		case <-ctx.Done():
			return status.Error(codes.Canceled, "")
		case err := <-sub.done:
			return err
		case <-sub.wake:
			for afterIdle := true; ; afterIdle = false {
				events := sub.take(afterIdle)
				if len(events) == 0 {
					break
				}
				if err := stream.Send(&enginelibraryv1.EventStreamResponse{Event: events}); err != nil {
					return errEventWriteFailed
				}
			}
		}
	}
}
