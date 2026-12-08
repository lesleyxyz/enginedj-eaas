package server

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"
	"enginedj-eaas/perfdata"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// sortColumns maps SortField to library columns (Engine DJ's fixed table;
// UNSPECIFIED is dropped).
var sortColumns = map[enginelibraryv1.SortField]library.Column{
	enginelibraryv1.SortField_SORT_FIELD_TITLE:          library.ColumnTitle,
	enginelibraryv1.SortField_SORT_FIELD_ARTIST:         library.ColumnArtist,
	enginelibraryv1.SortField_SORT_FIELD_ALBUM:          library.ColumnAlbum,
	enginelibraryv1.SortField_SORT_FIELD_BPM:            library.ColumnBPM,
	enginelibraryv1.SortField_SORT_FIELD_GENRE:          library.ColumnGenre,
	enginelibraryv1.SortField_SORT_FIELD_COMMENT:        library.ColumnComment,
	enginelibraryv1.SortField_SORT_FIELD_LABEL:          library.ColumnLabel,
	enginelibraryv1.SortField_SORT_FIELD_LENGTH:         library.ColumnLength,
	enginelibraryv1.SortField_SORT_FIELD_KEY:            library.ColumnKey,
	enginelibraryv1.SortField_SORT_FIELD_RATING:         library.ColumnRating,
	enginelibraryv1.SortField_SORT_FIELD_YEAR:           library.ColumnYear,
	enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST: library.ColumnPlaylistOrder,
	enginelibraryv1.SortField_SORT_FIELD_DATE_ADDED:     library.ColumnDateAdded,
}

var filterColumns = map[enginelibraryv1.SearchFilterField]library.Column{
	enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_GENRE:  library.ColumnGenre,
	enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_ARTIST: library.ColumnArtist,
	enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_ALBUM:  library.ColumnAlbum,
	enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_BPM:    library.ColumnBPM,
	enginelibraryv1.SearchFilterField_SEARCH_FILTER_FIELD_KEY:    library.ColumnKey,
}

var queryColumns = map[enginelibraryv1.SearchQueryField]library.Column{
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_TITLE:      library.ColumnTitle,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_ARTIST:     library.ColumnArtist,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_ALBUM:      library.ColumnAlbum,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_LENGTH:     library.ColumnLength,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_KEY:        library.ColumnKey,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_COMMENT:    library.ColumnComment,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_BPM:        library.ColumnBPM,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_GENRE:      library.ColumnGenre,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_LABEL:      library.ColumnLabel,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_YEAR:       library.ColumnYear,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_DATE_ADDED: library.ColumnDateAdded,
	enginelibraryv1.SearchQueryField_SEARCH_QUERY_FIELD_FILENAME:   library.ColumnFilename,
}

func toSorts(in []*enginelibraryv1.Sort) []library.Sort {
	var out []library.Sort
	for _, s := range in {
		if col, ok := sortColumns[s.GetField()]; ok {
			out = append(out, library.Sort{Column: col, Descending: s.GetDirection() == enginelibraryv1.SortDirection_SORT_DIRECTION_DESC})
		}
	}
	return out
}

func toFilters(in []*enginelibraryv1.SearchFilter, c Compat) []library.Filter {
	var out []library.Filter
	for _, f := range in {
		col, ok := filterColumns[f.GetField()]
		if !ok || len(f.GetValue()) == 0 {
			continue
		}
		values := f.GetValue()
		if col == library.ColumnKey && c.FixPlayerFilters {
			// Players send the Camelot names GetSearchFilters listed; Engine
			// DJ only matches key numbers.
			values = make([]string, len(f.GetValue()))
			for i, v := range f.GetValue() {
				values[i] = v
				if k, ok := library.KeyFromCamelot(v); ok {
					values[i] = strconv.Itoa(int(k))
				}
			}
		}
		out = append(out, library.Filter{Column: col, Values: values})
	}
	return out
}

func toQueryColumns(in []enginelibraryv1.SearchQueryField) []library.Column {
	var out []library.Column
	for _, f := range in {
		if col, ok := queryColumns[f]; ok {
			out = append(out, col)
		}
	}
	return out
}

// trackMetadata renders a track as Engine DJ does: Camelot key ("8B" for an
// unknown key), integer-rounded BPM (omitted when unknown), date_added always
// present (seconds -1 when unknown), composer/remixer never set.
func trackMetadata(t *library.Track, c Compat) *enginelibraryv1.TrackMetadata {
	md := &enginelibraryv1.TrackMetadata{
		Id:            t.ID.String(),
		Title:         t.Title,
		Artist:        t.Artist,
		Album:         t.Album,
		Key:           keyName(t.Key, c),
		Rating:        uint32(max(0, t.Rating)),
		Year:          uint32(max(0, t.Year)),
		Genre:         t.Genre,
		Comment:       t.Comment,
		Label:         t.Label,
		LengthSeconds: uint32(max(0, t.Length)),
	}
	if b, ok := t.RoundedBPM(); ok && b >= 0 {
		// Engine DJ sends the rounded BPM only when it is not negative.
		md.Bpm = proto.Float64(float64(b))
	}
	if t.DateAdded.IsZero() {
		md.DateAdded = &timestamppb.Timestamp{Seconds: -1}
	} else {
		md.DateAdded = timestamppb.New(t.DateAdded.Truncate(time.Second))
	}
	return md
}

// listTrack builds a ListTrack with preview artwork when the backend has it.
func listTrack(ctx context.Context, lib library.Library, t *library.Track, c Compat) *enginelibraryv1.ListTrack {
	lt := &enginelibraryv1.ListTrack{Metadata: trackMetadata(t, c)}
	if len(t.Artwork) > 0 {
		lt.PreviewArtwork = t.Artwork
	} else if t.ArtworkID != "" {
		if art, err := lib.Artwork(ctx, t.ArtworkID); err == nil {
			lt.PreviewArtwork = art
		}
	}
	return lt
}

// performanceData renders library blobs the way Engine DJ's GetTrack does:
// raw qCompress blobs for beat grid and overviews, only set cue/loop slots,
// main cue only when quick-cue data exists, id left empty.
func performanceData(p *library.PerformanceData) *enginelibraryv1.TrackPerformanceData {
	out := &enginelibraryv1.TrackPerformanceData{}
	if p == nil {
		return out
	}
	out.BeatGrid = p.BeatGrid
	out.OverviewWaveform = p.OverviewWaveform
	if len(p.OverviewWaveformRGB) > 0 {
		out.OverviewWaveformRgb = p.OverviewWaveformRGB
	}
	if len(p.QuickCues) > 0 {
		if q, err := perfdata.DecodeQuickCues(p.QuickCues); err == nil {
			out.QuickCues, out.MainCue = perfdata.QuickCuesToProto(q)
			if len(out.QuickCues) == 0 {
				out.QuickCues = nil
			}
		}
	}
	if len(p.Loops) > 0 {
		if loops, err := perfdata.DecodeLoops(p.Loops); err == nil {
			out.Loops = loopsWithActiveMask(loops, p.ActiveOnLoadLoops)
		}
	}
	if p.BPM != nil {
		out.Bpm = proto.Float64(*p.BPM)
	}
	if p.InitialImportSource > 0 || p.HasInitialImportSource {
		src := enginelibraryv1.InitialImportSource(p.InitialImportSource)
		out.InitialImportSource = &src
	}
	return out
}

func loopsWithActiveMask(loops []perfdata.Loop, mask int64) map[uint32]*enginelibraryv1.Loop {
	out := perfdata.LoopsToProto(loops, -1)
	for slot, l := range out {
		// Engine DJ's LoopData::isValid also requires finite loop points.
		if math.IsInf(l.GetLoopIn(), 0) || math.IsNaN(l.GetLoopIn()) || math.IsInf(l.GetLoopOut(), 0) || math.IsNaN(l.GetLoopOut()) {
			delete(out, slot)
		}
	}
	for slot, l := range out {
		l.ActiveOnLoad = mask>>slot&1 == 1
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// checkPerformanceBlobs fails where Engine DJ's GetTrack throws: quick
// cues or loops that do not hold exactly eight slots ("Wrong number of
// quick cues / loop regions in database") or cannot be parsed.
func checkPerformanceBlobs(p *library.PerformanceData) error {
	if p == nil {
		return nil
	}
	if len(p.QuickCues) > 0 {
		q, err := perfdata.DecodeQuickCues(p.QuickCues)
		if err != nil {
			return err
		}
		if len(q.Cues) != 8 {
			return fmt.Errorf("server: %d quick cue slots", len(q.Cues))
		}
	}
	if len(p.Loops) > 0 {
		loops, err := perfdata.DecodeLoops(p.Loops)
		if err != nil {
			return err
		}
		if len(loops) != 8 {
			return fmt.Errorf("server: %d loop slots", len(loops))
		}
	}
	return nil
}

// performanceUpdate converts a PutEvents TrackPerformanceData into blobs with
// Engine DJ's rules: eight cue slots (plus main cue) and eight loop slots are
// always rewritten; the active-on-load mask comes from the loop flags.
func performanceUpdate(pd *enginelibraryv1.TrackPerformanceData) library.PerformanceUpdate {
	u := library.PerformanceUpdate{
		BeatGrid:            pd.GetBeatGrid(),
		OverviewWaveform:    pd.GetOverviewWaveform(),
		OverviewWaveformRGB: pd.GetOverviewWaveformRgb(),
		QuickCues:           perfdata.QuickCuesFromProto(pd.GetQuickCues(), pd.GetMainCue(), 8).Encode(),
		Loops:               perfdata.EncodeLoops(perfdata.LoopsFromProto(pd.GetLoops(), 8)),
	}
	// Engine DJ ORs 1 << (key & 31) into a 32-bit mask for every loop entry,
	// keys >= 8 included (report 13): key 40 sets bit 8, bit 31 is the sign.
	var mask int32
	for slot, l := range pd.GetLoops() {
		if l.GetActiveOnLoad() {
			mask |= int32(uint32(1) << (slot & 31))
		}
	}
	u.ActiveOnLoadLoops = int64(mask)
	return u
}

func fileSize(n int64) uint32 {
	if n < 0 || n > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

// keyName renders a key the way Engine DJ does (Camelot; an unknown key is
// "8B") unless Compat.BlankUnknownKey asks for an empty key.
func keyName(k library.Key, c Compat) string {
	if k == library.NoKey && c.BlankUnknownKey {
		return ""
	}
	return k.Camelot()
}
