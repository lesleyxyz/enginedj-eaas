package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"enginedj-eaas/library"
)

// SearchTracks treats the player's search box as a command line (see
// helpLines): generators, live lists and a filter language over the
// catalogue. Plain words still match titles, artists, albums, genres,
// labels, comments and file names.
func (b *backend) SearchTracks(ctx context.Context, q library.SearchQuery) ([]*library.Track, error) {
	text := strings.TrimSpace(q.Text)
	hits, ranked := b.query(text)
	if len(q.Filters) > 0 {
		hits = keepOrder(hits, library.Select(hits, library.Selection{Filters: q.Filters}))
	}
	if !ranked && len(q.Sorts) > 0 {
		hits = library.Select(hits, library.Selection{Sorts: q.Sorts})
	}
	caller, _ := library.CallerFrom(ctx)
	b.logger.Info("search", "query", text, "fields", columns(q.Fields), "filters", len(q.Filters), "sorts", columns(sortColumns(q.Sorts)), "hits", len(hits), "peer", caller.Peer)
	b.rememberSearch(text, hits)
	return hits, nil
}

// query returns the tracks for a command or filter expression and whether
// they are already in a meaningful order.
func (b *backend) query(text string) ([]*library.Track, bool) {
	tokens := strings.Fields(strings.ToLower(text))
	if len(tokens) == 0 {
		return b.all(), false
	}
	switch tokens[0] {
	case "help", "?", "h":
		var out []*library.Track
		for i := range helpNothingLoaded {
			out = append(out, b.lookup(b.trackID(genNumber(kindHelp, int64(i)))))
		}
		return out, true
	case "beat", "groove":
		return b.beats(tokens[1:]), true
	case "tone", "sine":
		return b.tones(tokens[1:]), true
	case "random", "surprise", "shuffle":
		all := b.all()
		rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		return all[:min(12, len(all))], true
	case "next", "mix", "match":
		b.mu.RLock()
		ids := b.mixNext()
		b.mu.RUnlock()
		return b.resolve(ids), true
	case "new", "latest", "recent":
		all := b.all()
		sort.SliceStable(all, func(i, j int) bool { return all[i].DateAdded.After(all[j].DateAdded) })
		return all[:min(25, len(all))], true
	case "history":
		b.mu.RLock()
		ids := slices.Clone(b.history)
		b.mu.RUnlock()
		return b.resolve(ids), true
	}
	c := parseCriteria(tokens)
	var out []*library.Track
	for _, t := range b.all() {
		if c.match(t) {
			out = append(out, t)
		}
	}
	if c.bpmTarget > 0 {
		sort.SliceStable(out, func(i, j int) bool {
			return math.Abs(bpmOf(out[i])-c.bpmTarget) < math.Abs(bpmOf(out[j])-c.bpmTarget)
		})
		return out, true
	}
	return out, false
}

func (b *backend) all() []*library.Track {
	all, _ := b.Tracks(context.Background())
	return all
}

func (b *backend) resolve(ids []library.TrackID) []*library.Track {
	out := make([]*library.Track, 0, len(ids))
	for _, id := range ids {
		if t := b.lookup(id); t != nil {
			out = append(out, t)
		}
	}
	return out
}

// beats generates grooves: "beat 128 8a" and four neighbours to mix with.
func (b *backend) beats(args []string) []*library.Track {
	bpm, key := 124.0, library.Key(1)
	for _, a := range args {
		if v, err := strconv.ParseFloat(a, 64); err == nil {
			bpm = v
		} else if k := parseKey(a); k != library.NoKey {
			key = k
		}
	}
	bpm = math.Round(bpm*10) / 10
	if bpm < 60 || bpm > 200 {
		return []*library.Track{b.lookup(b.trackID(genNumber(kindHelp, 7)))}
	}
	variants := []struct {
		bpm float64
		key library.Key
	}{
		{bpm, key}, {bpm, key ^ 1}, {bpm, (key + 2) % 24}, {bpm, (key + 22) % 24}, {math.Max(60, bpm-2), key}, {math.Min(200, bpm+2), key},
	}
	var out []*library.Track
	for _, v := range variants {
		out = append(out, b.lookup(b.trackID(genNumber(kindBeat, int64(math.Round(v.bpm*10))*100+int64(v.key)))))
	}
	return out
}

func (b *backend) tones(args []string) []*library.Track {
	hz := 440.0
	if len(args) > 0 {
		if v, err := strconv.ParseFloat(strings.TrimSuffix(args[0], "hz"), 64); err == nil {
			hz = v
		}
	}
	if hz < 20 || hz > 20000 {
		return []*library.Track{b.lookup(b.trackID(genNumber(kindHelp, 8)))}
	}
	var out []*library.Track
	for _, f := range []float64{hz, hz * 2, hz / 2} {
		if f >= 20 && f <= 20000 {
			out = append(out, b.lookup(b.trackID(genNumber(kindTone, int64(math.Round(f*10))))))
		}
	}
	return out
}

// criteria is a parsed filter expression.
type criteria struct {
	words            []string
	bpmMin, bpmMax   float64
	bpmTarget        float64
	keys             map[library.Key]bool
	genres, artists  []string
	yearMin, yearMax int
	minRating        int
}

var (
	reRange   = regexp.MustCompile(`^(?:bpm:)?(\d{2,3}(?:\.\d+)?)-(\d{2,3}(?:\.\d+)?)$`)
	reBPM     = regexp.MustCompile(`^(?:bpm:)?(\d{2,3}(?:\.\d+)?)$`)
	reCompare = regexp.MustCompile(`^(?:bpm)?([<>])(\d{2,3}(?:\.\d+)?)$`)
	reCamelot = regexp.MustCompile(`^(?:key:)?(1[0-2]|0?[1-9])([ab])(\+?)$`)
	reYear    = regexp.MustCompile(`^(19[5-9]\d|20[0-3]\d)$`)
	reDecade  = regexp.MustCompile(`^(?:(19|20)?(\d)0)s$`)
	reRating  = regexp.MustCompile(`^(?:rating:([1-5])|([1-5])\*+|(\*{1,5}))$`)
)

func parseCriteria(tokens []string) criteria {
	var c criteria
	for _, tok := range tokens {
		switch {
		case reRange.MatchString(tok):
			m := reRange.FindStringSubmatch(tok)
			c.bpmMin, _ = strconv.ParseFloat(m[1], 64)
			c.bpmMax, _ = strconv.ParseFloat(m[2], 64)
		case reCompare.MatchString(tok):
			m := reCompare.FindStringSubmatch(tok)
			v, _ := strconv.ParseFloat(m[2], 64)
			if m[1] == ">" {
				c.bpmMin = v
			} else {
				c.bpmMax = v
			}
		case reBPM.MatchString(tok) && inBPMRange(tok):
			m := reBPM.FindStringSubmatch(tok)
			c.bpmTarget, _ = strconv.ParseFloat(m[1], 64)
		case reCamelot.MatchString(tok):
			m := reCamelot.FindStringSubmatch(tok)
			k, _ := library.KeyFromCamelot(strings.TrimLeft(m[1], "0") + strings.ToUpper(m[2]))
			c.addKey(k, m[3] == "+")
		case strings.HasPrefix(tok, "key:"):
			c.addKey(parseKey(strings.TrimPrefix(tok, "key:")), strings.HasSuffix(tok, "+"))
		case reYear.MatchString(tok):
			y, _ := strconv.Atoi(tok)
			c.yearMin, c.yearMax = y, y
		case reDecade.MatchString(tok):
			m := reDecade.FindStringSubmatch(tok)
			century := 1900
			if m[1] == "20" || (m[1] == "" && m[2] <= "2") {
				century = 2000
			}
			d, _ := strconv.Atoi(m[2])
			c.yearMin, c.yearMax = century+d*10, century+d*10+9
		case reRating.MatchString(tok):
			m := reRating.FindStringSubmatch(tok)
			n := len(m[3])
			if d := m[1] + m[2]; d != "" {
				n, _ = strconv.Atoi(d)
			}
			c.minRating = n * 20
		case strings.HasPrefix(tok, "#") && len(tok) > 1:
			c.genres = append(c.genres, tok[1:])
		case strings.HasPrefix(tok, "genre:") && len(tok) > 6:
			c.genres = append(c.genres, tok[6:])
		case (strings.HasPrefix(tok, "by:") && len(tok) > 3) || (strings.HasPrefix(tok, "artist:") && len(tok) > 7):
			c.artists = append(c.artists, tok[strings.IndexByte(tok, ':')+1:])
		default:
			c.words = append(c.words, tok)
		}
	}
	return c
}

func inBPMRange(tok string) bool {
	v, err := strconv.ParseFloat(strings.TrimPrefix(tok, "bpm:"), 64)
	return err == nil && v >= 50 && v <= 220
}

func (c *criteria) addKey(k library.Key, compatible bool) {
	if k == library.NoKey {
		return
	}
	if c.keys == nil {
		c.keys = map[library.Key]bool{}
	}
	c.keys[k] = true
	if compatible {
		for _, other := range compatibleKeys(k) {
			c.keys[other] = true
		}
	}
}

func (c criteria) match(t *library.Track) bool {
	bpm := bpmOf(t)
	switch {
	case c.bpmTarget > 0 && (bpm == 0 || math.Abs(bpm-c.bpmTarget) > 0.5):
		return false
	case c.bpmMin > 0 && (bpm == 0 || bpm < c.bpmMin):
		return false
	case c.bpmMax > 0 && (bpm == 0 || bpm > c.bpmMax):
		return false
	case c.keys != nil && !c.keys[t.Key]:
		return false
	case c.yearMin > 0 && (t.Year < c.yearMin || t.Year > c.yearMax):
		return false
	case c.minRating > 0 && t.Rating < c.minRating:
		return false
	}
	for _, g := range c.genres {
		if !strings.Contains(strings.ToLower(t.Genre), g) {
			return false
		}
	}
	for _, a := range c.artists {
		if !strings.Contains(strings.ToLower(t.Artist), a) {
			return false
		}
	}
	haystack := strings.ToLower(strings.Join([]string{t.Title, t.Artist, t.Album, t.Genre, t.Label, t.Comment, t.Filename}, "\x00"))
	for _, w := range c.words {
		if !strings.Contains(haystack, w) {
			return false
		}
	}
	return true
}

func bpmOf(t *library.Track) float64 {
	if t.BPM == nil {
		return 0
	}
	return *t.BPM
}

// compatibleKeys are the keys that mix harmonically with k on the Camelot
// wheel: the relative major/minor and one step either way.
func compatibleKeys(k library.Key) []library.Key {
	return []library.Key{k ^ 1, (k + 2) % 24, (k + 22) % 24}
}

// mixNext ranks the catalogue against the last loaded track: compatible key
// (same, relative, adjacent) and tempo within 6% (or half/double time).
// Called with b.mu held for reading.
func (b *backend) mixNext() []library.TrackID {
	if b.entries[b.lastLoaded] == nil {
		return []library.TrackID{b.trackID(genNumber(kindHelp, helpNothingLoaded))}
	}
	return b.rankAfter(b.lastLoaded)
}

// rankAfter is the built-in suggestion ranking for what to play after a
// track (b.mu held for reading).
func (b *backend) rankAfter(refID library.TrackID) []library.TrackID {
	ref := b.entries[refID]
	if ref == nil {
		return nil
	}
	type candidate struct {
		id    library.TrackID
		score float64
	}
	var cands []candidate
	refBPM := bpmOf(&ref.track)
	for _, id := range b.collection {
		if id == ref.track.ID {
			continue
		}
		t := &b.entries[id].track
		keyScore := 0.0
		switch {
		case ref.track.Key == library.NoKey || t.Key == library.NoKey:
			keyScore = 1.5
		case t.Key == ref.track.Key:
		case slices.Contains(compatibleKeys(ref.track.Key), t.Key):
			keyScore = 1
		default:
			continue
		}
		tempo := 0.0
		if bpm := bpmOf(t); refBPM > 0 && bpm > 0 {
			tempo = math.Min(math.Abs(bpm-refBPM), math.Min(math.Abs(bpm*2-refBPM), math.Abs(bpm/2-refBPM))) / refBPM
			if tempo > 0.06 {
				continue
			}
		}
		cands = append(cands, candidate{id, keyScore + tempo*20})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score < cands[j].score })
	out := make([]library.TrackID, 0, min(40, len(cands)))
	for _, c := range cands[:min(40, len(cands))] {
		out = append(out, c.id)
	}
	return out
}

// rememberSearch shows the latest search in the "Last search" folder once
// the DJ stops typing for a moment.
func (b *backend) rememberSearch(text string, hits []*library.Track) {
	ids := make([]library.TrackID, 0, min(len(hits), 99))
	for _, t := range hits[:min(len(hits), 99)] {
		ids = append(ids, t.ID)
	}
	b.mu.Lock()
	b.searchSeq++
	seq := b.searchSeq
	b.mu.Unlock()
	time.AfterFunc(1200*time.Millisecond, func() {
		b.mu.Lock()
		if seq != b.searchSeq {
			b.mu.Unlock()
			return
		}
		header := b.trackID(genNumber(kindLive, liveSearch))
		if e := b.entries[header]; e != nil {
			e.track.Title = fmt.Sprintf("Searched \"%s\": %d results", text, len(hits))
		}
		b.folders[folderLastSearch].tracks = append([]library.TrackID{header}, ids...)
		b.mu.Unlock()
		b.notify(library.Change{Kind: library.TracksChanged, TrackIDs: []library.TrackID{header}})
		b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{folderLastSearch}})
		b.publish("search", map[string]any{"query": text, "results": len(hits)})
	})
}

// keepOrder returns the members of subset in the order of ordered.
func keepOrder(ordered, subset []*library.Track) []*library.Track {
	in := make(map[library.TrackID]bool, len(subset))
	for _, t := range subset {
		in[t.ID] = true
	}
	out := ordered[:0:0]
	for _, t := range ordered {
		if in[t.ID] {
			out = append(out, t)
		}
	}
	return out
}

func sortColumns(sorts []library.Sort) []library.Column {
	out := make([]library.Column, len(sorts))
	for i, s := range sorts {
		out[i] = s.Column
	}
	return out
}

func columns(cs []library.Column) string {
	names := map[library.Column]string{
		library.ColumnTitle: "title", library.ColumnArtist: "artist", library.ColumnAlbum: "album", library.ColumnBPM: "bpm",
		library.ColumnGenre: "genre", library.ColumnComment: "comment", library.ColumnLabel: "label", library.ColumnLength: "length",
		library.ColumnKey: "key", library.ColumnRating: "rating", library.ColumnYear: "year", library.ColumnPlaylistOrder: "order",
		library.ColumnDateAdded: "date_added", library.ColumnFilename: "filename",
	}
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = names[c]
	}
	return strings.Join(parts, ",")
}
