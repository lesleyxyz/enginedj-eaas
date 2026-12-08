package synth

import (
	"encoding/json"
	"fmt"
	"strings"

	"enginedj-eaas/conformance"
)

// TrackID returns the EAAS id of t in a library whose uuid is db.
func TrackID(t Track, db string) string {
	n, u := t.ID, db
	if t.OriginID != 0 {
		n = t.OriginID
	}
	if t.OriginDB != "" {
		u = t.OriginDB
	}
	return fmt.Sprintf("%d %s", n, u)
}

// RiskyTracks have corrupt performance data; GetTrack on them is recorded
// last (RiskyCases) in case it takes the host down.
var RiskyTracks = map[int64]bool{47: true, 48: true}

type builder struct{ cases []conformance.Case }

func (b *builder) rpc(name, method string, req map[string]any) {
	raw, err := json.Marshal(req)
	if err != nil {
		panic(err)
	}
	b.cases = append(b.cases, conformance.Case{Name: name, Method: method, Request: raw})
}

func (b *builder) stream(name, method string, req map[string]any, maxMessages, timeoutMS int) {
	b.rpc(name, method, req)
	c := &b.cases[len(b.cases)-1]
	c.MaxMessages, c.TimeoutMS = maxMessages, timeoutMS
}

func sortBy(pairs ...string) []map[string]any {
	var out []map[string]any
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"field": "SORT_FIELD_" + pairs[i], "direction": "SORT_DIRECTION_" + pairs[i+1]})
	}
	return out
}

func filter(field string, values ...string) map[string]any {
	if values == nil {
		values = []string{}
	}
	return map[string]any{"field": "SEARCH_FILTER_FIELD_" + field, "value": values}
}

var sortFields = []string{"TITLE", "ARTIST", "ALBUM", "BPM", "GENRE", "COMMENT", "LABEL", "LENGTH", "KEY", "RATING", "YEAR", "DATE_ADDED"}

// RPCCases returns the read-only gRPC cases for the synthetic library whose
// database uuid is db.
func RPCCases(lib *Library, db string) []conformance.Case {
	b := &builder{}
	upper := strings.ToUpper(db)

	// GetLibrary.
	b.rpc("library/empty", "GetLibrary", map[string]any{})
	b.rpc("library/uuid", "GetLibrary", map[string]any{"libraryId": db})
	b.rpc("library/uuid-upper", "GetLibrary", map[string]any{"libraryId": upper})
	b.rpc("library/uuid-unknown", "GetLibrary", map[string]any{"libraryId": "00000000-0000-0000-0000-000000000000"})
	b.rpc("library/uuid-36-garbage", "GetLibrary", map[string]any{"libraryId": strings.Repeat("x", 36)})
	b.rpc("library/garbage", "GetLibrary", map[string]any{"libraryId": "garbage"})

	// GetTracks: the collection.
	coll := func(name string, req map[string]any) {
		if _, ok := req["pageSize"]; !ok {
			req["pageSize"] = 50
		}
		b.rpc("tracks/collection/"+name, "GetTracks", req)
	}
	coll("sclive4-default", map[string]any{"pageSize": 25, "sort": sortBy("DATE_ADDED", "ASC"), "listType": "LIST_TYPE_PLAY"})
	coll("nosort", map[string]any{})
	coll("nosort-page25", map[string]any{"pageSize": 25})
	for _, f := range sortFields {
		coll("sort-"+strings.ToLower(f)+"-asc", map[string]any{"sort": sortBy(f, "ASC")})
		coll("sort-"+strings.ToLower(f)+"-desc", map[string]any{"sort": sortBy(f, "DESC")})
	}
	coll("sort-order-playlist", map[string]any{"sort": sortBy("ORDER_PLAYLIST", "ASC")})
	coll("sort-title-unspecified-direction", map[string]any{"sort": sortBy("TITLE", "UNSPECIFIED")})
	coll("sort-unspecified-field", map[string]any{"sort": sortBy("UNSPECIFIED", "ASC")})
	coll("sort-genre-bpmdesc-title", map[string]any{"sort": sortBy("GENRE", "ASC", "BPM", "DESC", "TITLE", "ASC")})
	coll("sort-key-artistdesc", map[string]any{"sort": sortBy("KEY", "ASC", "ARTIST", "DESC")})
	coll("sort-ratingdesc-year", map[string]any{"sort": sortBy("RATING", "DESC", "YEAR", "ASC")})
	for _, n := range []int{1, 7, 47, 48, 49, 1000, 4294967295} {
		coll(fmt.Sprintf("page-%d", n), map[string]any{"pageSize": n, "sort": sortBy("TITLE", "ASC")})
	}
	coll("page-0", map[string]any{"pageSize": 0})
	coll("playlist-0", map[string]any{"playlistId": "0", "listType": "LIST_TYPE_PLAY", "sort": sortBy("TITLE", "ASC")})
	coll("unspecified-type", map[string]any{"listType": "LIST_TYPE_UNSPECIFIED", "sort": sortBy("TITLE", "ASC")})
	type fcase struct {
		name    string
		filters []map[string]any
	}
	for _, fc := range []fcase{
		{"genre-house", []map[string]any{filter("GENRE", "House")}},
		{"genre-house-techno", []map[string]any{filter("GENRE", "House", "Techno")}},
		{"genre-lower", []map[string]any{filter("GENRE", "house")}},
		{"genre-empty", []map[string]any{filter("GENRE", "")}},
		{"genre-house-empty", []map[string]any{filter("GENRE", "House", "")}},
		{"genre-unicode", []map[string]any{filter("GENRE", "Électro")}},
		{"genre-repeated", []map[string]any{filter("GENRE", "House"), filter("GENRE", "Techno")}},
		{"genre-novalues", []map[string]any{filter("GENRE")}},
		{"artist", []map[string]any{filter("ARTIST", "Synth Artist")}},
		{"artist-lower", []map[string]any{filter("ARTIST", "synth artist")}},
		{"album-unicode", []map[string]any{filter("ALBUM", "東京")}},
		{"album-empty", []map[string]any{filter("ALBUM", "")}},
		{"bpm-120", []map[string]any{filter("BPM", "120")}},
		{"bpm-128", []map[string]any{filter("BPM", "128")}},
		{"bpm-120.0", []map[string]any{filter("BPM", "120.0")}},
		{"bpm-127-128-100-101", []map[string]any{filter("BPM", "127", "128", "100", "101")}},
		{"bpm-0", []map[string]any{filter("BPM", "0")}},
		{"bpm-negative", []map[string]any{filter("BPM", "-4", "-5")}},
		{"bpm-empty", []map[string]any{filter("BPM", "")}},
		{"bpm-text", []map[string]any{filter("BPM", "abc")}},
		{"key-0", []map[string]any{filter("KEY", "0")}},
		{"key-1-23", []map[string]any{filter("KEY", "1", "23")}},
		{"key-camelot", []map[string]any{filter("KEY", "8A")}},
		{"key-empty", []map[string]any{filter("KEY", "")}},
		{"key-out-of-range", []map[string]any{filter("KEY", "24", "-1", "99")}},
		{"genre-and-bpm", []map[string]any{filter("GENRE", "House"), filter("BPM", "128")}},
		{"genre-and-key", []map[string]any{filter("GENRE", "Techno"), filter("KEY", "6")}},
		{"unspecified-field", []map[string]any{filter("UNSPECIFIED", "House")}},
	} {
		coll("filter-"+fc.name, map[string]any{"filters": fc.filters, "sort": sortBy("TITLE", "ASC")})
	}
	for _, c := range [][2]string{{"uuid", db}, {"uuid-upper", upper}, {"garbage", "garbage"}, {"uuid-unknown", "00000000-0000-0000-0000-000000000000"}} {
		coll("library-"+c[0], map[string]any{"libraryId": c[1], "sort": sortBy("TITLE", "ASC")})
	}

	// GetTracks: playlists.
	pl := func(name, id string, req map[string]any) {
		req["playlistId"] = id
		if _, ok := req["pageSize"]; !ok {
			req["pageSize"] = 25
		}
		if _, ok := req["listType"]; !ok {
			req["listType"] = "LIST_TYPE_PLAY"
		}
		if _, ok := req["sort"]; !ok {
			req["sort"] = sortBy("ORDER_PLAYLIST", "ASC")
		}
		b.rpc("tracks/playlist/"+name, "GetTracks", req)
	}
	var walk func([]Playlist)
	walk = func(ps []Playlist) {
		for _, p := range ps {
			pl(fmt.Sprint(p.ID), fmt.Sprint(p.ID), map[string]any{})
			walk(p.Children)
		}
	}
	walk(lib.Playlists)
	pl("1-order-desc", "1", map[string]any{"sort": sortBy("ORDER_PLAYLIST", "DESC")})
	pl("1-title", "1", map[string]any{"sort": sortBy("TITLE", "ASC")})
	pl("1-nosort", "1", map[string]any{"sort": []any{}})
	pl("1-date-added", "1", map[string]any{"sort": sortBy("DATE_ADDED", "ASC")})
	pl("1-order-then-title", "1", map[string]any{"sort": sortBy("ORDER_PLAYLIST", "ASC", "TITLE", "ASC")})
	pl("1-genre-filter", "1", map[string]any{"filters": []map[string]any{filter("GENRE", "House")}})
	pl("10-page7", "10", map[string]any{"pageSize": 7})
	pl("3-title", "3", map[string]any{"sort": sortBy("TITLE", "ASC")})
	pl("1-library-uuid", "1", map[string]any{"libraryId": db})
	for _, id := range []string{"99999", "-1", "abc", "1abc", " 1", "01", "+1", "4294967297", "9223372036854775808", "1.5"} {
		pl("id-"+id, id, map[string]any{})
	}
	pl("unspecified-numeric", "1", map[string]any{"listType": "LIST_TYPE_UNSPECIFIED"})
	pl("unspecified-text", "abc", map[string]any{"listType": "LIST_TYPE_UNSPECIFIED"})
	pl("smart-numeric", "1", map[string]any{"listType": "LIST_TYPE_SMART"})
	pl("type-3", "1", map[string]any{"listType": 3})

	// GetTracks: smartlists.
	for _, s := range lib.Smartlists {
		pl("smart/"+s.Title, s.UUID, map[string]any{"listType": "LIST_TYPE_SMART", "sort": sortBy("DATE_ADDED", "ASC")})
	}
	if len(lib.Smartlists) > 0 {
		s := lib.Smartlists[0]
		pl("smart-order-playlist", s.UUID, map[string]any{"listType": "LIST_TYPE_SMART"})
		pl("smart-unspecified-type", s.UUID, map[string]any{"listType": "LIST_TYPE_UNSPECIFIED", "sort": sortBy("TITLE", "ASC")})
		pl("smart-as-play", s.UUID, map[string]any{"sort": sortBy("TITLE", "ASC")})
		pl("smart-page7", s.UUID, map[string]any{"listType": "LIST_TYPE_SMART", "pageSize": 7, "sort": sortBy("TITLE", "ASC")})
	}
	pl("smart-unknown", "00000000-0000-0000-0000-000000000000", map[string]any{"listType": "LIST_TYPE_SMART", "sort": sortBy("TITLE", "ASC")})

	// GetTrack.
	for _, t := range lib.Tracks {
		if RiskyTracks[t.ID] {
			continue
		}
		b.rpc(fmt.Sprintf("track/%d", t.ID), "GetTrack", map[string]any{"trackId": TrackID(t, db)})
	}
	// (Very large numbers such as "9223372036854775807 <db>" crash Engine DJ
	// 5.1.0; they are in RiskyCases.)
	for _, c := range [][2]string{
		{"empty", ""}, {"word", "abc"}, {"number-only", "1"}, {"trailing-space", "1 " + db + " "}, {"leading-space", " 1 " + db},
		{"two-spaces", "1  " + db}, {"leading-zero", "01 " + db}, {"upper-uuid", "1 " + upper}, {"braces", "1 {" + db + "}"},
		{"unknown-number", "9999 " + db}, {"foreign-number-own-db", "900 " + db}, {"case-mismatch", "28 aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},
		{"negative", "-1 " + db}, {"suffix", "1 " + db + "x"}, {"prefix", "x1 " + db},
		{"stale-db", "1 " + StaleDB}, {"local-id-of-renumbered", "29 " + db},
	} {
		b.rpc("track/bad/"+c[0], "GetTrack", map[string]any{"trackId": c[1]})
	}
	b.rpc("track/library-uuid", "GetTrack", map[string]any{"trackId": "1 " + db, "libraryId": db})
	b.rpc("track/library-garbage", "GetTrack", map[string]any{"trackId": "1 " + db, "libraryId": "garbage"})

	// SearchTracks.
	search := func(name string, req map[string]any) {
		if _, ok := req["pageSize"]; !ok {
			req["pageSize"] = 50
		}
		b.rpc("search/"+name, "SearchTracks", req)
	}
	fields := func(fs ...string) []string {
		out := make([]string, len(fs))
		for i, f := range fs {
			out[i] = "SEARCH_QUERY_FIELD_" + f
		}
		return out
	}
	search("no-fields", map[string]any{"query": "alpha"})
	search("unspecified-field", map[string]any{"query": "alpha", "queryFields": fields("UNSPECIFIED")})
	search("empty-query", map[string]any{"query": "", "queryFields": fields("TITLE")})
	search("absent-query", map[string]any{"queryFields": fields("TITLE")})
	search("bpm-field", map[string]any{"query": "120", "queryFields": fields("BPM")})
	search("page-0", map[string]any{"query": "a", "queryFields": fields("TITLE"), "pageSize": 0})
	search("page-7", map[string]any{"query": "", "queryFields": fields("TITLE"), "pageSize": 7})
	queries := map[string][]string{
		"TITLE":      {"alpha", "ALPHA", "wave", "alpha wave", "wave alpha", "Épsilon", "épsilon", "ÉPSILON", "東京", "🔥", "%", "_", "100%", "'", `"`, `\`, "  alpha  ", " ", "zzz", "Steps"},
		"ARTIST":     {"synth", "o'brien", "ünïcode", "ÜNÏCODE", "the"},
		"ALBUM":      {"album", "東京", "å"},
		"LENGTH":     {"03:05", "00:01", "59:59", "01:01", "00:00", "0:", ":", "3", "1:00:00"},
		"KEY":        {"8A", "8a", "8", "A", "10B", "12"},
		"COMMENT":    {"fire", "%", "_", `\`, "'", `"`},
		"GENRE":      {"house", "tech", "&", "électro"},
		"LABEL":      {"label", "Label A"},
		"YEAR":       {"2020", "20", "0", "1969"},
		"DATE_ADDED": {"14/11/2023", "15/11/2023", "11/2023", "1970", "01/01/2100", "/", "31/03/2024", "24/10/2024"},
		"FILENAME":   {"t1", ".wav", "Ünï", "%", "#", "WAV"},
	}
	for _, f := range []string{"TITLE", "ARTIST", "ALBUM", "LENGTH", "KEY", "COMMENT", "GENRE", "LABEL", "YEAR", "DATE_ADDED", "FILENAME"} {
		for i, q := range queries[f] {
			search(fmt.Sprintf("%s/%d", strings.ToLower(f), i), map[string]any{"query": q, "queryFields": fields(f), "sort": sortBy("TITLE", "ASC")})
		}
	}
	search("multi/title-artist", map[string]any{"query": "synth", "queryFields": fields("TITLE", "ARTIST"), "sort": sortBy("TITLE", "ASC")})
	search("multi/words-across-fields", map[string]any{"query": "wave house", "queryFields": fields("TITLE", "ARTIST", "ALBUM", "GENRE"), "sort": sortBy("TITLE", "ASC")})
	search("multi/all-fields", map[string]any{"query": "a", "queryFields": fields("TITLE", "ARTIST", "ALBUM", "LENGTH", "KEY", "COMMENT", "GENRE", "LABEL", "YEAR", "DATE_ADDED", "FILENAME"), "sort": sortBy("TITLE", "ASC")})
	search("filter/genre", map[string]any{"query": "wave", "queryFields": fields("TITLE"), "filters": []map[string]any{filter("GENRE", "House")}, "sort": sortBy("TITLE", "ASC")})
	search("filter/bpm", map[string]any{"query": "", "queryFields": fields("TITLE"), "filters": []map[string]any{filter("BPM", "124")}, "sort": sortBy("TITLE", "ASC")})
	search("sort/bpm-desc", map[string]any{"query": "", "queryFields": fields("TITLE"), "sort": sortBy("BPM", "DESC")})
	search("sort/key", map[string]any{"query": "", "queryFields": fields("TITLE"), "sort": sortBy("KEY", "ASC")})
	search("sort/none", map[string]any{"query": "", "queryFields": fields("TITLE")})
	search("sort/order-playlist", map[string]any{"query": "", "queryFields": fields("TITLE"), "sort": sortBy("ORDER_PLAYLIST", "ASC")})
	search("library-uuid", map[string]any{"query": "alpha", "queryFields": fields("TITLE"), "libraryId": db})
	search("library-garbage", map[string]any{"query": "alpha", "queryFields": fields("TITLE"), "libraryId": "garbage"})

	// What an SC LIVE 4 actually sends (live capture + report 15): one
	// SearchTracks per keystroke over [TITLE, ARTIST], 20 per page, sorted by
	// date added, then GetSearchFilters with the same text and fields; a
	// category under the results adds one filter (Camelot key names, BPM as
	// whole numbers +/- the tolerance setting, "" for "No ...").
	player := fields("TITLE", "ARTIST")
	for _, q := range []string{"a", "al", "alp", "alph", "alpha", "s", "sy", "syn", "synth"} {
		search("player/keystroke-"+q, map[string]any{"query": q, "queryFields": player, "pageSize": 20, "sort": sortBy("DATE_ADDED", "ASC")})
		b.rpc("filters/player/keystroke-"+q, "GetSearchFilters", map[string]any{"query": q, "queryFields": player})
	}
	category := func(name string, f map[string]any) {
		search("player/category-"+name, map[string]any{"query": "a", "queryFields": player, "pageSize": 25,
			"sort": sortBy("DATE_ADDED", "ASC"), "filters": []map[string]any{f}})
	}
	category("key-8a", filter("KEY", "8A"))
	category("key-number-1", filter("KEY", "1"))
	category("key-match", filter("KEY", "1", "0", "3", "23"))
	category("bpm-tolerance-2", filter("BPM", "118", "119", "120", "121", "122"))
	category("genre-house", filter("GENRE", "House"))
	category("no-genre", filter("GENRE", ""))
	category("no-artist", filter("ARTIST", ""))
	category("no-key", filter("KEY", ""))
	category("no-bpm", filter("BPM"))
	search("player/search-all-fields", map[string]any{"query": "wave", "pageSize": 20, "sort": sortBy("DATE_ADDED", "ASC"),
		"queryFields": fields("TITLE", "ARTIST", "ALBUM", "LENGTH", "KEY", "COMMENT", "BPM", "GENRE", "LABEL", "YEAR", "DATE_ADDED", "FILENAME")})

	// GetSearchFilters.
	sf := func(name string, req map[string]any) { b.rpc("filters/"+name, "GetSearchFilters", req) }
	sf("none", map[string]any{})
	sf("query-no-fields", map[string]any{"query": "house"})
	sf("query-genre", map[string]any{"query": "house", "queryFields": fields("GENRE")})
	sf("query-artist", map[string]any{"query": "synth", "queryFields": fields("ARTIST")})
	sf("query-title-unicode", map[string]any{"query": "東京", "queryFields": fields("TITLE")})
	sf("empty-query", map[string]any{"query": ""})
	sf("fields-no-query", map[string]any{"queryFields": fields("TITLE")})
	sf("no-match", map[string]any{"query": "zzz", "queryFields": fields("TITLE")})
	sf("bpm-field", map[string]any{"query": "120", "queryFields": fields("BPM")})
	sf("library-uuid", map[string]any{"libraryId": db})
	sf("library-garbage", map[string]any{"libraryId": "garbage"})

	// Event stream opening, unimplemented calls.
	b.stream("events/open", "EventStream", map[string]any{"deviceId": "eaas-conformance-1"}, 1, 3000)
	b.stream("events/no-device", "EventStream", map[string]any{}, 1, 3000)
	b.stream("events/library-uuid", "EventStream", map[string]any{"deviceId": "eaas-conformance-2", "libraryId": db}, 1, 3000)
	b.rpc("unimplemented/GetLibraries", "GetLibraries", map[string]any{})
	b.rpc("unimplemented/GetCredentials", "GetCredentials", map[string]any{})
	b.rpc("unimplemented/GetHistorySessions", "GetHistorySessions", map[string]any{})
	b.rpc("unimplemented/GetHistoryPlayedTracks", "GetHistoryPlayedTracks", map[string]any{})
	b.rpc("putevents/empty", "PutEvents", map[string]any{})
	return b.cases
}

// RiskyCases reads the tracks whose performance data is corrupt.
func RiskyCases(lib *Library, db string) []conformance.Case {
	b := &builder{}
	for _, t := range lib.Tracks {
		if RiskyTracks[t.ID] {
			b.rpc(fmt.Sprintf("track/%d", t.ID), "GetTrack", map[string]any{"trackId": TrackID(t, db)})
		}
	}
	// Crashed Engine DJ 5.1.0 in run 2: keep last (the first that crashes
	// ends the recording).
	b.rpc("track/bad/int64-max", "GetTrack", map[string]any{"trackId": "9223372036854775807 " + db})
	b.rpc("track/bad/overflow", "GetTrack", map[string]any{"trackId": "18446744073709551616 " + db})
	return b.cases
}

// downloadPath percent-encodes everything but unreserved characters, as
// Engine OS does (client.DownloadPath).
func downloadPath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if 'A' <= ch && ch <= 'Z' || 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || strings.IndexByte("-._~", ch) >= 0 {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// HTTPCases builds the file-server cases from the track URLs a host returned
// in GetTrack (case name "track/<id>" → blob url). urls must contain track 1.
func HTTPCases(urls map[int64]string, root string) []conformance.Case {
	var cs []conformance.Case
	get := func(name, path string, headers map[string]string, verb string) {
		cs = append(cs, conformance.Case{Name: "http/" + name, HTTPPath: path, Headers: headers, HTTPVerb: verb})
	}
	get("ping", "/ping", nil, "")
	get("ping-head", "/ping", nil, "HEAD")
	get("ping-query", "/ping?x=1", nil, "")
	get("ping-upper", "/PING", nil, "")
	get("ping-slash", "/ping/", nil, "")
	get("ping-post", "/ping", nil, "POST")
	get("unknown", "/nope", nil, "")
	get("root", "/", nil, "")
	for id := int64(1); id <= 100; id++ {
		if u, ok := urls[id]; ok {
			get(fmt.Sprintf("download/%d", id), "/download/"+downloadPath(u), nil, "")
		}
	}
	u1 := urls[1]
	p1 := "/download/" + downloadPath(u1)
	get("t1/head", p1, nil, "HEAD")
	get("t1/post", p1, nil, "POST")
	for _, c := range [][2]string{
		{"first-100", "bytes=0-99"}, {"suffix-100", "bytes=-100"}, {"from-100", "bytes=100-"}, {"past-end", "bytes=0-999999999"},
		{"start-past-end", "bytes=999999-"}, {"reversed", "bytes=5-2"}, {"garbage", "bytes=abc"}, {"other-unit", "items=0-1"},
		{"zero-zero", "bytes=0-0"}, {"two-ranges", "bytes=0-9,20-29"},
	} {
		get("t1/range-"+c[0], p1, map[string]string{"Range": c[1]}, "")
	}
	get("t1/head-range", p1, map[string]string{"Range": "bytes=0-99"}, "HEAD")
	get("t1/user-agent", p1, map[string]string{"User-Agent": "EngineOS/1.0 DenonDJ", "Accept": "*/*"}, "")
	get("t1/connection-close", p1, map[string]string{"Connection": "close"}, "")
	inner := strings.TrimSuffix(strings.TrimPrefix(u1, "<"), ">")
	get("t1/backslashes", "/download/"+downloadPath("<"+strings.ReplaceAll(inner, "/", `\`)+">"), nil, "")
	get("t1/lowercase", "/download/"+downloadPath("<"+strings.ToLower(inner)+">"), nil, "")
	get("t1/uppercase", "/download/"+downloadPath("<"+strings.ToUpper(inner)+">"), nil, "")
	get("t1/slashes-unencoded", "/download/%3C"+strings.ReplaceAll(downloadPath(inner), "%2F", "/")+"%3E", nil, "")
	get("t1/no-brackets", "/download/"+downloadPath(inner), nil, "")
	get("t1/double-brackets", "/download/"+downloadPath("<"+u1+">"), nil, "")
	get("t1/dotdot", "/download/"+downloadPath("<"+strings.Replace(inner, "/"+MediaDir+"/", "/"+MediaDir+"/../"+MediaDir+"/", 1)+">"), nil, "")
	get("t1/query", p1+"?x=1", nil, "")
	rootSlash := strings.ReplaceAll(root, `\`, "/")
	get("not-library", "/download/"+downloadPath("<C:/Windows/win.ini>"), nil, "")
	get("library-db", "/download/"+downloadPath("<"+rootSlash+"/Database2/m.db>"), nil, "")
	get("missing-file", "/download/"+downloadPath("<"+rootSlash+"/"+MediaDir+"/missing.wav>"), nil, "")
	get("empty-file", "/download/"+downloadPath("<"+rootSlash+"/"+MediaDir+"/empty.wav>"), nil, "")
	get("empty-brackets", "/download/%3C%3E", nil, "")
	get("download-root", "/download/", nil, "")
	return cs
}

// WriterDevice is the device id the write cases put on their events.
const WriterDevice = "eaas-conformance-writer"

// WriteBlobs are performance-data blobs as an Engine OS player sends them.
type WriteBlobs struct {
	BeatGrid, Waveform, WaveformRGB, EmptyWaveform []byte
}

// WriteCases returns the PutEvents cases, each followed by read-backs. They
// change the library, so they run after the read-only cases.
func WriteCases(lib *Library, db string, b64 func([]byte) string, blobs WriteBlobs) []conformance.Case {
	b := &builder{}
	id := func(n int64) string {
		for _, t := range lib.Tracks {
			if t.ID == n {
				return TrackID(t, db)
			}
		}
		panic(fmt.Sprint("no track ", n))
	}
	meta := func(name string, md map[string]any) {
		b.rpc("write/"+name, "PutEvents", map[string]any{"events": []map[string]any{{
			"deviceId": WriterDevice, "trackMetadataChanged": map[string]any{"trackMetadata": []map[string]any{md}}}}})
	}
	perf := func(name string, pd map[string]any) {
		b.rpc("write/"+name, "PutEvents", map[string]any{"events": []map[string]any{{
			"deviceId": WriterDevice, "trackPerformanceDataChanged": map[string]any{"trackPerformanceData": []map[string]any{pd}}}}})
	}
	readback := func(name string, n int64) {
		b.rpc("write/"+name+"/readback", "GetTrack", map[string]any{"trackId": id(n)})
	}
	color := func(r, g, bl int) map[string]any { return map[string]any{"r": r, "g": g, "b": bl, "a": 255} }

	meta("meta-bpm-key", map[string]any{"id": id(2), "bpm": 131.5, "key": "3"})
	readback("meta-bpm-key", 2)
	meta("meta-other-fields", map[string]any{"id": id(3), "title": "Changed Title", "rating": 80, "artist": "Changed", "bpm": 126, "key": "1"})
	readback("meta-other-fields", 3)
	meta("meta-key-only", map[string]any{"id": id(4), "key": "23"})
	readback("meta-key-only", 4)
	meta("meta-bpm-only", map[string]any{"id": id(5), "bpm": 99.25})
	readback("meta-bpm-only", 5)
	meta("meta-key-text", map[string]any{"id": id(6), "key": "8A"})
	readback("meta-key-text", 6)
	meta("meta-key-24", map[string]any{"id": id(7), "key": "24"})
	readback("meta-key-24", 7)
	meta("meta-key-negative", map[string]any{"id": id(8), "key": "-1"})
	readback("meta-key-negative", 8)
	meta("meta-bpm-zero", map[string]any{"id": id(9), "bpm": 0})
	readback("meta-bpm-zero", 9)
	meta("meta-bpm-negative", map[string]any{"id": id(10), "bpm": -3})
	readback("meta-bpm-negative", 10)
	meta("meta-foreign-track", map[string]any{"id": id(27), "bpm": 101, "key": "5"})
	readback("meta-foreign-track", 27)
	meta("meta-unknown-track", map[string]any{"id": "9999 " + db, "bpm": 100, "key": "2"})
	meta("meta-bad-id", map[string]any{"id": "abc", "bpm": 100})
	meta("meta-empty-key", map[string]any{"id": id(11), "key": "", "bpm": 141})
	readback("meta-empty-key", 11)
	b.rpc("write/meta-two-tracks", "PutEvents", map[string]any{"events": []map[string]any{{
		"deviceId": WriterDevice, "trackMetadataChanged": map[string]any{"trackMetadata": []map[string]any{
			{"id": id(12), "bpm": 142, "key": "4"}, {"id": id(14), "bpm": 143, "key": "5"}}}}}})
	readback("meta-two-tracks-12", 12)
	readback("meta-two-tracks-14", 14)

	full := map[string]any{
		"id":       id(30),
		"beatGrid": b64(blobs.BeatGrid),
		"quickCues": map[string]any{
			"0": map[string]any{"name": "Cue Zero", "position": 44100.5, "color": color(255, 0, 0)},
			"5": map[string]any{"name": "Ünïcode", "position": -200, "color": color(0, 0, 255)},
		},
		"loops": map[string]any{
			"1": map[string]any{"name": "Loop One", "loopIn": 1000, "loopOut": 89200, "color": color(0, 255, 0), "activeOnLoad": true},
			"7": map[string]any{"name": "", "loopIn": 5, "loopOut": 10, "color": color(1, 2, 3)},
		},
		"mainCue":             map[string]any{"position": 2205, "isSetManually": true, "initialPosition": 1102.5},
		"overviewWaveform":    b64(blobs.Waveform),
		"bpm":                 123.456,
		"overviewWaveformRgb": b64(blobs.WaveformRGB),
	}
	perf("perf-full", full)
	readback("perf-full", 30)
	perf("perf-cues-only", map[string]any{"id": id(31),
		"quickCues": map[string]any{"2": map[string]any{"name": "Only Cue", "position": 1000, "color": color(9, 8, 7)}},
		"mainCue":   map[string]any{"position": 10, "isSetManually": false, "initialPosition": 10}})
	readback("perf-cues-only", 31)
	perf("perf-grid-no-waveform", map[string]any{"id": id(32), "beatGrid": b64(blobs.BeatGrid)})
	readback("perf-grid-no-waveform", 32)
	perf("perf-rgb-only", map[string]any{"id": id(33), "overviewWaveformRgb": b64(blobs.WaveformRGB)})
	readback("perf-rgb-only", 33)
	perf("perf-empty-waveforms", map[string]any{"id": id(34), "beatGrid": b64(blobs.BeatGrid),
		"overviewWaveform": b64(blobs.EmptyWaveform), "overviewWaveformRgb": b64(blobs.EmptyWaveform)})
	readback("perf-empty-waveforms", 34)
	perf("perf-clear-cues", map[string]any{"id": id(1), "quickCues": map[string]any{}, "loops": map[string]any{}})
	readback("perf-clear-cues", 1)
	perf("perf-slot-9", map[string]any{"id": id(35),
		"quickCues": map[string]any{"9": map[string]any{"name": "Slot Nine", "position": 1, "color": color(1, 1, 1)}}})
	readback("perf-slot-9", 35)
	// Report 13 edge cases: -1 loop points do not mark a loop as set, an
	// empty Color{} keeps alpha 0, an empty main_cue{} is stored as 0, a
	// half-set loop is stored but never sent, loop slot >= 8 is ignored but
	// still sets its active-on-load bit.
	perf("perf-defaults", map[string]any{"id": id(38),
		"quickCues": map[string]any{
			"0": map[string]any{"name": "No Colour", "position": 100, "color": map[string]any{}},
			"1": map[string]any{"name": "Unset", "position": -1, "color": color(5, 5, 5)},
		},
		"loops": map[string]any{
			"2": map[string]any{"name": "Minus One", "loopIn": -1, "loopOut": -1, "color": map[string]any{}},
			"3": map[string]any{"name": "Half", "loopIn": 500},
			"4": map[string]any{"name": "Zero Start", "loopIn": 0, "loopOut": 4410, "color": color(10, 20, 30)},
			"9": map[string]any{"name": "Slot Nine", "loopIn": 0, "loopOut": 100, "activeOnLoad": true},
		},
		"mainCue": map[string]any{}})
	readback("perf-defaults", 38)
	perf("perf-unknown-track", map[string]any{"id": "9999 " + db, "beatGrid": b64(blobs.BeatGrid)})
	perf("perf-no-id", map[string]any{"beatGrid": b64(blobs.BeatGrid)})

	b.rpc("write/no-events", "PutEvents", map[string]any{})
	b.rpc("write/event-no-data", "PutEvents", map[string]any{"events": []map[string]any{{"deviceId": WriterDevice}}})
	b.rpc("write/hierarchy-event", "PutEvents", map[string]any{"events": []map[string]any{{"deviceId": WriterDevice, "playlistHierarchyChanged": map[string]any{}}}})
	b.rpc("write/content-event", "PutEvents", map[string]any{"events": []map[string]any{{"deviceId": WriterDevice, "playlistsContentChanged": map[string]any{"playlistId": []string{"1"}}}}})
	b.rpc("write/empty-metadata-list", "PutEvents", map[string]any{"events": []map[string]any{{"deviceId": WriterDevice, "trackMetadataChanged": map[string]any{}}}})
	b.rpc("write/no-device-id", "PutEvents", map[string]any{"events": []map[string]any{{"trackMetadataChanged": map[string]any{"trackMetadata": []map[string]any{{"id": id(36), "bpm": 77}}}}}})
	readback("no-device-id", 36)
	b.rpc("write/library-garbage", "PutEvents", map[string]any{"libraryId": "garbage", "events": []map[string]any{{"deviceId": WriterDevice, "trackMetadataChanged": map[string]any{"trackMetadata": []map[string]any{{"id": id(37), "bpm": 78}}}}}})
	readback("library-garbage", 37)

	b.rpc("write/collection-after", "GetTracks", map[string]any{"pageSize": 50, "sort": sortBy("BPM", "ASC", "TITLE", "ASC")})
	b.rpc("write/filters-after", "GetSearchFilters", map[string]any{})
	return b.cases
}
