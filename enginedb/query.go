package enginedb

import (
	"strconv"
	"strings"

	"enginedj-eaas/library"
)

// trackQuery is Engine DJ's librarian TrackQuery as the EAAS calls use it
// on a single database (library_id "" with one Engine library, or its
// uuid). Its SQL is built the way Engine DJ builds it (reports 04, 06, 16
// and 18 §3.2) and run unchanged, so membership, NULL handling, LIKE
// semantics and — because there is no tie-breaker — the order of equal sort
// keys come from SQLite itself, as in Engine DJ.
type trackQuery struct {
	listID int64  // playlist id, 0 = no playlist
	smart  bool   // a smartlist: ORDER_PLAYLIST sorts by BPM
	rules  string // Smartlist.rules, "" = none
	stems  bool   // the rules text mentions "stems"

	words  []string // search tokens; nil = no search block
	search bool     // a search block is wanted (fields given)
	fields []library.Column

	filters []library.Filter
	sorts   []library.Sort

	zone string // registered time zone key for DATE_ADDED (see localtime.go)
}

const combinedBPM = "CAST(COALESCE(bpmAnalyzed, bpm) + 0.5 AS int)"

const camelotOrder = "CASE key WHEN -1 THEN NULL ELSE (key + 15 - 2 *(key % 2)) % 24 END"

// orderExpr is the ORDER BY expression of a sort column (FUN_140dfa4b0).
func (q *trackQuery) orderExpr(c library.Column) string {
	switch c {
	case library.ColumnTitle:
		return "UPPER(title)"
	case library.ColumnArtist:
		return "UPPER(artist)"
	case library.ColumnAlbum:
		return "UPPER(album)"
	case library.ColumnGenre:
		return "UPPER(genre)"
	case library.ColumnComment:
		return "UPPER(comment)"
	case library.ColumnLabel:
		return "UPPER(label)"
	case library.ColumnFilename:
		return "UPPER(filename)"
	case library.ColumnBPM:
		return combinedBPM
	case library.ColumnKey:
		return camelotOrder
	case library.ColumnLength:
		return "length"
	case library.ColumnRating:
		return "rating"
	case library.ColumnYear:
		return "year"
	case library.ColumnDateAdded:
		return "dateAdded"
	case library.ColumnPlaylistOrder:
		if q.smart {
			return combinedBPM // smartlists: trackNumber is rewritten to combinedBPM
		}
		return "trackNumber" // fails without a playlist, as in Engine DJ
	}
	return ""
}

// wantsTrackNumbers reports whether the ordered playlist CTE is needed.
func (q *trackQuery) wantsTrackNumbers() bool {
	for _, s := range q.sorts {
		if s.Column == library.ColumnPlaylistOrder {
			return true
		}
	}
	return false
}

// binder numbers bound values ?1, ?2 … in the order they are added.
type binder struct{ values []any }

func (b *binder) bind(v any) string {
	b.values = append(b.values, v)
	return "?" + strconv.Itoa(len(b.values))
}

// searchPredicate is one field's test of a token (FUN_140dfab30); ph is
// the token's placeholder.
func searchPredicate(c library.Column, ph, token, zone string) string {
	switch c {
	case library.ColumnTitle:
		return "title LIKE " + ph
	case library.ColumnArtist:
		return "artist LIKE " + ph
	case library.ColumnAlbum:
		return "album LIKE " + ph
	case library.ColumnLength:
		return "strftime('%M:%S', CAST(MAX(1,length)/86400.0 AS DATATIME)) LIKE " + ph
	case library.ColumnComment:
		return "comment LIKE " + ph
	case library.ColumnBPM:
		return "combinedBPM LIKE " + ph // only a select alias: fails on one database
	case library.ColumnGenre:
		return "genre LIKE " + ph
	case library.ColumnLabel:
		return "label LIKE " + ph
	case library.ColumnYear:
		return "year LIKE " + ph
	case library.ColumnDateAdded:
		// Engine DJ: strftime( '%d/%m/%Y' , datetime(dateAdded, 'unixepoch', 'localtime'))
		return localDayFunc + "(dateAdded, '" + zone + "') LIKE " + ph
	case library.ColumnFilename:
		return "filename LIKE " + ph
	case library.ColumnKey:
		// Camelot names containing the token (Qt case-insensitive indexOf),
		// inlined as numbers.
		var hits []string
		for i := 0; i < 24; i++ {
			if strings.Contains(strings.ToUpper(library.Key(i).Camelot()), strings.ToUpper(token)) {
				hits = append(hits, "key = "+strconv.Itoa(i))
			}
		}
		if len(hits) == 0 {
			return "FALSE"
		}
		return strings.Join(hits, " OR \n")
	}
	return ""
}

func filterColumn(c library.Column) (nullTest, expr string) {
	switch c {
	case library.ColumnGenre:
		return "genre", "genre"
	case library.ColumnArtist:
		return "artist", "artist"
	case library.ColumnAlbum:
		return "album", "album"
	case library.ColumnBPM:
		return "COALESCE(bpmAnalyzed, bpm)", combinedBPM
	case library.ColumnKey:
		return "key", "key"
	}
	return "", ""
}

// where builds the WHERE clause: search block, smartlist rules, filters
// (FUN_140e06a00); binds are numbered tokens first, then filter values, then
// rule values.
func (q *trackQuery) where(b *binder) (string, error) {
	var blocks []string
	if q.search && len(q.words) > 0 {
		var groups []string
		for _, w := range q.words {
			ph := ""
			if !(len(q.fields) == 1 && q.fields[0] == library.ColumnKey) {
				ph = b.bind("%" + w + "%")
			}
			var preds []string
			for _, f := range q.fields {
				if p := searchPredicate(f, ph, w, q.zone); p != "" {
					preds = append(preds, p)
				}
			}
			if len(preds) == 0 {
				preds = []string{"FALSE"}
			}
			groups = append(groups, "("+strings.Join(preds, " OR ")+")")
		}
		blocks = append(blocks, strings.Join(groups, " AND \n"))
	}

	// Filters: merged per column in first-seen order, values bound as text,
	// "" becomes the literal NULL plus an IS NULL test.
	merged := map[library.Column][]string{}
	var order []library.Column
	for _, f := range q.filters {
		if len(f.Values) == 0 {
			continue
		}
		if _, ok := merged[f.Column]; !ok {
			order = append(order, f.Column)
		}
		merged[f.Column] = append(merged[f.Column], f.Values...)
	}
	var conds []string
	for _, c := range order {
		nullTest, expr := filterColumn(c)
		if expr == "" {
			continue
		}
		var phs []string
		hasNull := false
		for _, v := range merged[c] {
			if v == "" {
				hasNull = true
				phs = append(phs, "NULL")
				continue
			}
			phs = append(phs, b.bind(v))
		}
		cond := "(" + expr + " in (" + strings.Join(phs, ", ") + " ) )"
		if hasNull {
			cond = "(" + nullTest + " IS NULL OR " + expr + " in (" + strings.Join(phs, ", ") + " ) )"
		}
		conds = append(conds, cond)
	}

	if q.smart {
		frag, binds, err := compileRules(q.rules)
		if err != nil {
			return "", err
		}
		frag = numberPlaceholders(frag, len(b.values))
		b.values = append(b.values, binds...)
		blocks = append(blocks, frag)
	}
	if len(conds) > 0 {
		blocks = append(blocks, strings.Join(conds, " AND \n"))
	}
	if len(blocks) == 0 {
		return "", nil
	}
	parts := make([]string, len(blocks))
	for i, blk := range blocks {
		parts[i] = "( \n" + blk + "\n) \n"
	}
	return "WHERE \n" + strings.Join(parts, " AND \n"), nil
}

// sql returns the statement selecting cols (DISTINCT) with the query's
// playlist joins, WHERE and ORDER BY, and its binds.
func (q *trackQuery) sql(cols string, sorts []library.Sort) (string, []any, error) {
	var b binder
	where, err := q.where(&b)
	if err != nil {
		return "", nil, err
	}
	var s strings.Builder
	var ctes []string
	join := ""
	if q.listID != 0 {
		id := strconv.FormatInt(q.listID, 10)
		if q.wantsTrackNumbers() {
			ctes = append(ctes, "PlaylistOrder AS ( SELECT id as entityId, nextEntityId, 1 AS reverseOrder, trackId, databaseUuid, membershipReference "+
				"FROM PlaylistEntity WHERE nextEntityId = 0 and listId = "+id+" "+
				"UNION ALL SELECT c.id, c.nextEntityId, l.reverseOrder + 1, c.trackId, c.databaseUuid, c.membershipReference "+
				"FROM PlaylistEntity c JOIN PlaylistOrder l on c.nextEntityId = l.entityId ) ",
				"TrackNumbers AS ( SELECT entityId, trackId, databaseUuid, ROW_NUMBER() OVER (ORDER BY reverseOrder DESC) AS trackNumber, "+
					"(main.track.id) AS validId FROM PlaylistOrder "+
					"LEFT JOIN main.track on (PlaylistOrder.trackId, PlaylistOrder.databaseUuid) = (main.Track.originTrackId, main.Track.originDatabaseUuid) "+
					"WHERE validId IS NOT NULL ) ")
			join = "JOIN TrackNumbers ON (TrackNumbers.databaseUuid, TrackNumbers.trackId) = (originDatabaseUuid, originTrackId) \n"
		} else {
			ctes = append(ctes, "PlaylistTracks AS ( SELECT id as entityId, trackId, databaseUuid FROM PlaylistEntity WHERE listId = "+id+" ) ")
			join = "INNER JOIN PlaylistTracks ON (PlaylistTracks.databaseUuid, PlaylistTracks.trackId) = (originDatabaseUuid, originTrackId) \n"
		}
	}
	if q.stems {
		ctes = append(ctes, "mainStemsInfo AS (SELECT id, 0 AS stemsStatus FROM main.Track ORDER BY id) ")
		join += "JOIN mainStemsInfo USING(id)\n"
	}
	if len(ctes) > 0 {
		s.WriteString("WITH \n" + strings.Join(ctes, " , \n") + "\n")
	}
	s.WriteString("SELECT DISTINCT " + cols + "\n FROM main.Track \n" + join + where)
	var items []string
	for _, so := range sorts {
		expr := q.orderExpr(so.Column)
		if expr == "" {
			continue
		}
		dir := " ASC "
		if so.Descending {
			dir = " DESC "
		}
		items = append(items, expr+" "+dir)
	}
	if len(items) > 0 {
		s.WriteString("ORDER BY \n" + strings.Join(items, ", \n") + "\n")
	}
	return s.String(), b.values, nil
}

// splitWords tokenises a query like std::istream >> std::string in the C
// locale: runs of ' ', \t, \n, \v, \f, \r separate words.
func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r'
	})
}
