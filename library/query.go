package library

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Column is a track column as Engine DJ sorts, filters and searches it
// (its internal EaasTrackColumn). Servers map the enginelibrary.v1
// SortField / SearchFilterField / SearchQueryField enums onto it.
type Column int

const (
	ColumnTitle Column = iota + 1
	ColumnArtist
	ColumnAlbum
	ColumnBPM
	ColumnGenre
	ColumnComment
	ColumnLabel
	ColumnLength
	ColumnKey
	ColumnRating
	ColumnYear
	ColumnPlaylistOrder
	ColumnDateAdded
	ColumnFilename
)

// Sort is one ORDER BY term.
type Sort struct {
	Column     Column
	Descending bool
}

// Filter restricts a column to a set of values (genre, artist, album, bpm, key).
type Filter struct {
	Column Column
	Values []string
}

// Selection is a GetTracks request in library terms.
type Selection struct {
	Filters []Filter
	Sorts   []Sort
	// Order gives each track's position in the list being browsed, used by
	// ColumnPlaylistOrder. Nil for the collection and for smartlists (where
	// Engine DJ sorts ORDER_PLAYLIST by BPM instead).
	Order map[TrackID]int
}

// SearchQuery is a SearchTracks / GetSearchFilters request in library terms.
type SearchQuery struct {
	Text    string   // free text; absent and empty are equivalent
	Fields  []Column // fields the words are matched against
	Filters []Filter
	Sorts   []Sort
	// Location renders ColumnDateAdded as dd/mm/YYYY for matching; Engine DJ
	// uses the server's local time zone. Nil means time.Local.
	Location *time.Location
}

// FilterOptions is the GetSearchFilters answer.
type FilterOptions struct {
	Genres, Artists, Albums, BPMs, Keys []string
}

// Select applies a Selection the way Engine DJ 5.1.0 answers GetTracks:
//
//   - Filters: AND across columns, OR within a column, exact case-sensitive
//     comparison; filters on the same column merge; an empty value matches
//     NULL (an empty field). ColumnBPM compares the rounded integer BPM,
//     ColumnKey the decimal key index (Camelot names match nothing).
//   - Sorts: applied in order; text columns compare ASCII-uppercased;
//     ColumnBPM by rounded BPM; ColumnKey in Camelot order (1A, 1B … 12B,
//     unknown first); NULLs first when ascending; ColumnPlaylistOrder by
//     Selection.Order (BPM when Order is nil); a deterministic TrackID
//     tie-break keeps paging stable.
//
// The input slice is not modified.
func Select(tracks []*Track, sel Selection) []*Track {
	out := filterTracks(tracks, sel.Filters)
	sortTracks(out, sel.Sorts, sel.Order)
	return out
}

// Search applies a SearchQuery the way Engine DJ 5.1.0 answers SearchTracks:
// the text is split on ASCII whitespace; every word must match at least one
// of Fields (AND across words, OR across fields) using SQLite LIKE
// '%word%' semantics (ASCII case-insensitive, non-ASCII exact, % and _ are
// wildcards). Field renderings: BPM = rounded integer, LENGTH = mm:ss of
// max(1, length) mod 3600, YEAR = decimal, DATE_ADDED = dd/mm/YYYY,
// KEY = case-insensitive substring of the Camelot name. Empty text matches
// everything. Filters and Sorts behave as in Select.
func Search(tracks []*Track, q SearchQuery) []*Track {
	out := filterTracks(matchText(tracks, q), q.Filters)
	sortTracks(out, q.Sorts, nil)
	return out
}

// Options computes GetSearchFilters over the tracks Search(q) would return
// (ignoring q.Sorts): DISTINCT genres, artists and albums ordered by ASCII
// uppercase, BPMs as integer strings in numeric order, keys as Camelot names
// in Camelot order; a NULL genre, artist, album or key contributes an empty
// string, a NULL BPM nothing (Engine DJ 5.1.0, live run 2).
func Options(tracks []*Track, q SearchQuery) FilterOptions {
	matched := filterTracks(matchText(tracks, q), q.Filters)
	var opts FilterOptions
	opts.Genres = distinctText(matched, func(t *Track) string { return t.Genre })
	opts.Artists = distinctText(matched, func(t *Track) string { return t.Artist })
	opts.Albums = distinctText(matched, func(t *Track) string { return t.Album })

	bpms := map[int]bool{}
	keys := map[Key]bool{}
	for _, t := range matched {
		if b, ok := t.RoundedBPM(); ok {
			bpms[b] = true
		}
		keys[t.Key] = true
	}
	for _, b := range sortedInts(bpms) {
		opts.BPMs = append(opts.BPMs, strconv.Itoa(b))
	}
	keyList := make([]Key, 0, len(keys))
	for k := range keys {
		keyList = append(keyList, k)
	}
	sort.Slice(keyList, func(i, j int) bool {
		if c := compareKeys(keyList[i], keyList[j]); c != 0 {
			return c < 0
		}
		return keyList[i].stored() < keyList[j].stored()
	})
	for _, k := range keyList {
		if k == NoKey {
			opts.Keys = append(opts.Keys, "")
		} else {
			opts.Keys = append(opts.Keys, k.Camelot())
		}
	}
	return opts
}

// ---------------------------------------------------------------- filtering

func filterTracks(tracks []*Track, filters []Filter) []*Track {
	merged := map[Column][]string{}
	var order []Column
	for _, f := range filters {
		if len(f.Values) == 0 {
			continue
		}
		if _, seen := merged[f.Column]; !seen {
			order = append(order, f.Column)
		}
		merged[f.Column] = append(merged[f.Column], f.Values...)
	}
	out := make([]*Track, 0, len(tracks))
	for _, t := range tracks {
		ok := true
		for _, col := range order {
			if !matchesAny(t, col, merged[col]) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}

func matchesAny(t *Track, col Column, values []string) bool {
	for _, v := range values {
		switch col {
		case ColumnBPM:
			b, ok := t.RoundedBPM()
			if v == "" && !ok {
				return true
			}
			// SQLite compares the text with the integer expression after
			// numeric conversion: "120.0" matches 120, "120.5" nothing.
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && ok && f == float64(b) {
				return true
			}
		case ColumnKey:
			if v == "" && t.Key == NoKey {
				return true
			}
			// Compared with the stored number: "-1" matches a stored -1
			// (UnnamedKey), Camelot names match nothing.
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && t.Key != NoKey && f == float64(t.Key.stored()) {
				return true
			}
		default:
			if textColumn(t, col) == v {
				return true
			}
		}
	}
	return false
}

func textColumn(t *Track, col Column) string {
	switch col {
	case ColumnTitle:
		return t.Title
	case ColumnArtist:
		return t.Artist
	case ColumnAlbum:
		return t.Album
	case ColumnGenre:
		return t.Genre
	case ColumnComment:
		return t.Comment
	case ColumnLabel:
		return t.Label
	case ColumnFilename:
		return t.Filename
	}
	return ""
}

// ---------------------------------------------------------------- search

func matchText(tracks []*Track, q SearchQuery) []*Track {
	words := asciiFields(q.Text)
	if len(words) == 0 {
		return append([]*Track(nil), tracks...)
	}
	loc := q.Location
	if loc == nil {
		loc = time.Local
	}
	var out []*Track
	for _, t := range tracks {
		all := true
		for _, w := range words {
			if !wordMatches(t, w, q.Fields, loc) {
				all = false
				break
			}
		}
		if all {
			out = append(out, t)
		}
	}
	return out
}

func wordMatches(t *Track, word string, fields []Column, loc *time.Location) bool {
	pattern := "%" + word + "%"
	for _, f := range fields {
		switch f {
		case ColumnKey:
			if t.Key != NoKey && strings.Contains(strings.ToUpper(t.Key.Camelot()), strings.ToUpper(word)) {
				return true
			}
			continue
		}
		value, ok := searchRendering(t, f, loc)
		if ok && like(pattern, value) {
			return true
		}
	}
	return false
}

// searchRendering is the text a column is LIKE-matched against; ok is false
// for NULL values (which never match).
func searchRendering(t *Track, f Column, loc *time.Location) (string, bool) {
	switch f {
	case ColumnBPM:
		b, ok := t.RoundedBPM()
		return strconv.Itoa(b), ok
	case ColumnLength:
		secs := max(1, t.Length) % 3600
		return fmt.Sprintf("%02d:%02d", secs/60, secs%60), true
	case ColumnYear:
		return strconv.Itoa(t.Year), t.Year != 0
	case ColumnDateAdded:
		if t.DateAdded.IsZero() {
			return "", false
		}
		return t.DateAdded.In(loc).Format("02/01/2006"), true
	case ColumnRating:
		return strconv.Itoa(t.Rating), true
	default:
		v := textColumn(t, f)
		return v, v != ""
	}
}

// like implements SQLite's default LIKE: % matches any run, _ one
// character, ASCII letters compare case-insensitively.
func like(pattern, value string) bool {
	p, v := []rune(pattern), []rune(value)
	// Iterative matcher with backtracking to the last %.
	pi, vi, star, mark := 0, 0, -1, 0
	for vi < len(v) {
		switch {
		case pi < len(p) && p[pi] == '%':
			star, mark = pi, vi
			pi++
		case pi < len(p) && (p[pi] == '_' || asciiFold(p[pi]) == asciiFold(v[vi])):
			pi++
			vi++
		case star >= 0:
			pi = star + 1
			mark++
			vi = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '%' {
		pi++
	}
	return pi == len(p)
}

func asciiFold(r rune) rune {
	if 'a' <= r && r <= 'z' {
		return r - 'a' + 'A'
	}
	return r
}

func asciiFields(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f'
	})
}

// ---------------------------------------------------------------- sorting

func sortTracks(tracks []*Track, sorts []Sort, order map[TrackID]int) {
	sort.SliceStable(tracks, func(i, j int) bool {
		a, b := tracks[i], tracks[j]
		for _, s := range sorts {
			c := compareColumn(a, b, s.Column, order)
			if s.Descending {
				c = -c
			}
			if c != 0 {
				return c < 0
			}
		}
		// Engine DJ has no tie-breaker; its unsorted order (live run 2) is the
		// (originDatabaseUuid, originTrackId) index order.
		if a.ID.Database != b.ID.Database {
			return a.ID.Database < b.ID.Database
		}
		return a.ID.Number < b.ID.Number
	})
}

// compareKeys orders keys by Engine DJ's Camelot rank, NULL (NoKey) and -1
// (UnnamedKey) first.
func compareKeys(a, b Key) int {
	ra, oka := a.camelotRank()
	rb, okb := b.camelotRank()
	return compareNullableInt(ra, oka, rb, okb)
}

// compareColumn orders a before b (<0) as SQLite would with NULLs smallest.
func compareColumn(a, b *Track, col Column, order map[TrackID]int) int {
	switch col {
	case ColumnPlaylistOrder:
		if order == nil {
			return compareColumn(a, b, ColumnBPM, nil)
		}
		pa, oka := order[a.ID]
		pb, okb := order[b.ID]
		return compareNullableInt(pa, oka, pb, okb)
	case ColumnBPM:
		ba, oka := a.RoundedBPM()
		bb, okb := b.RoundedBPM()
		return compareNullableInt(ba, oka, bb, okb)
	case ColumnKey:
		return compareKeys(a.Key, b.Key)
	case ColumnLength:
		return compareInt(a.Length, b.Length)
	case ColumnRating:
		return compareInt(a.Rating, b.Rating)
	case ColumnYear:
		return compareInt(a.Year, b.Year)
	case ColumnDateAdded:
		return compareNullableInt64(a.DateAdded.Unix(), !a.DateAdded.IsZero(), b.DateAdded.Unix(), !b.DateAdded.IsZero())
	default:
		va, vb := textColumn(a, col), textColumn(b, col)
		switch {
		case va == "" && vb == "":
			return 0
		case va == "":
			return -1
		case vb == "":
			return 1
		}
		return strings.Compare(asciiUpper(va), asciiUpper(vb))
	}
}

func compareInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func compareNullableInt(a int, oka bool, b int, okb bool) int {
	switch {
	case !oka && !okb:
		return 0
	case !oka:
		return -1
	case !okb:
		return 1
	}
	return compareInt(a, b)
}

func compareNullableInt64(a int64, oka bool, b int64, okb bool) int {
	switch {
	case !oka && !okb:
		return 0
	case !oka:
		return -1
	case !okb:
		return 1
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func distinctText(tracks []*Track, field func(*Track) string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tracks {
		v := field(t)
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ui, uj := asciiUpper(out[i]), asciiUpper(out[j])
		if ui != uj {
			return ui < uj
		}
		return out[i] < out[j]
	})
	return out
}

func sortedInts(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}
