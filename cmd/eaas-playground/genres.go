package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"enginedj-eaas/library"
)

// GenreSource is MusicBrainz's public list of every genre it knows.
const genreSource = "https://musicbrainz.org/ws/2/genre/all?fmt=txt"

// djWords pick the club-relevant genres out of MusicBrainz's ~2000.
var djWords = []string{"house", "techno", "trance", "drum and bass", "jungle", "dubstep", "garage", "disco", "breakbeat", "electro", "hardstyle", "trap", "amapiano", "afro", "grime", "hip hop", "edm", "ambient"}

var fallbackGenres = []string{"acid house", "afro house", "ambient techno", "big room house", "breakbeat", "deep house", "disco", "drum and bass", "dubstep", "electro house", "hardstyle", "hip hop", "melodic techno", "minimal techno", "progressive house", "tech house", "trance", "uk garage"}

// fetchGenres downloads the genre list and keeps up to max DJ genres.
func fetchGenres(ctx context.Context, max int) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, genreSource, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "enginedj-eaas-playground/0.1 (personal interoperability experiment)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("genre list: %s", resp.Status)
	}
	var out []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		g := strings.TrimSpace(sc.Text())
		for _, w := range djWords {
			if g != "" && strings.Contains(g, w) && len(g) <= 28 {
				out = append(out, g)
				break
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > max { // spread the pick over the alphabet
		step := float64(len(out)) / float64(max)
		picked := make([]string, 0, max)
		for i := 0; i < max; i++ {
			picked = append(picked, out[int(float64(i)*step)])
		}
		out = picked
	}
	return out, nil
}

// refreshGenres rebuilds the "Web genres" folder from the web every period;
// players are told to reload their folder list when it changes.
func (b *backend) refreshGenres(ctx context.Context, period time.Duration, offline bool) {
	for {
		source := "MusicBrainz"
		genres, err := []string(nil), error(nil)
		if !offline {
			genres, err = fetchGenres(ctx, 30)
		}
		if offline || err != nil || len(genres) == 0 {
			if err != nil {
				b.logger.Warn("web genres unavailable, using built-in list", "err", err)
			}
			genres, source = fallbackGenres, "built-in list"
		}
		if b.setGenres(genres, source) {
			b.notify(library.Change{Kind: library.HierarchyChanged})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(period):
		}
	}
}

// setGenres replaces the genre sub-folders; it reports whether they changed.
func (b *backend) setGenres(genres []string, source string) bool {
	tools := make([][]library.TrackID, len(genres))
	for i, g := range genres {
		for n := 0; n < 4; n++ {
			tools[i] = append(tools[i], b.genreTool(titleCase(g), n))
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	f := b.folders[folderWebGenres]
	title := fmt.Sprintf("Web genres (%s, %d)", source, len(genres))
	var old []string
	for _, c := range f.children {
		old = append(old, c.title)
	}
	names := make([]string, len(genres))
	for i, g := range genres {
		names[i] = titleCase(g)
	}
	if f.title == title && slices.Equal(old, names) {
		return false
	}
	for _, c := range f.children {
		delete(b.folders, c.id)
	}
	f.title, f.children = title, nil
	for i, g := range genres {
		words := strings.Fields(g)
		ids := tools[i]
		c := &folder{id: strconv.Itoa(9000 + i), title: names[i], compute: func(b *backend) []library.TrackID {
			// Catalogue tracks whose genre shares a word with the web genre,
			// then generated tracks for it.
			var out []library.TrackID
			for _, id := range b.collection {
				tg := strings.ToLower(b.entries[id].track.Genre)
				for _, w := range words {
					if len(w) > 3 && strings.Contains(tg, w) {
						out = append(out, id)
						break
					}
				}
			}
			return append(out, ids...)
		}}
		f.children = append(f.children, c)
		b.folders[c.id] = c
	}
	b.logger.Info("web genres", "source", source, "count", len(genres))
	return true
}

// genreTempo guesses a typical tempo for a genre name.
func genreTempo(g string) float64 {
	g = strings.ToLower(g)
	for _, t := range []struct {
		word string
		bpm  float64
	}{
		{"drum and bass", 172}, {"jungle", 168}, {"dubstep", 140}, {"hardstyle", 150}, {"trance", 136}, {"techno", 130},
		{"garage", 132}, {"breakbeat", 130}, {"trap", 140}, {"hip hop", 92}, {"disco", 116}, {"ambient", 90}, {"amapiano", 112},
		{"electro", 128}, {"house", 124},
	} {
		if strings.Contains(g, t.word) {
			return t.bpm
		}
	}
	return 120
}

func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		if w != "and" {
			r, size := utf8.DecodeRuneInString(w)
			words[i] = string(unicode.ToUpper(r)) + w[size:]
		}
	}
	return strings.Join(words, " ")
}
