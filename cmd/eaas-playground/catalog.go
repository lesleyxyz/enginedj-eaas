package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"enginedj-eaas/library"
)

var dummyGenres = []struct {
	name   string
	lo, hi float64
}{
	{"House", 120, 126}, {"Tech House", 124, 128}, {"Techno", 128, 136}, {"Deep House", 118, 124},
	{"Melodic Techno", 120, 126}, {"Trance", 136, 140}, {"Drum & Bass", 170, 176}, {"Dubstep", 140, 140},
	{"Hip-Hop", 85, 98}, {"Disco", 110, 122}, {"Afro House", 118, 124}, {"UK Garage", 130, 134},
	{"Breaks", 128, 136}, {"Hardstyle", 150, 155}, {"Pop", 100, 128},
}

var (
	firstNames = []string{"Nova", "Kira", "Max", "Luna", "Theo", "Ivy", "Rex", "Zara", "Milo", "Ada", "Jax", "Nia", "Otto", "Ruby", "Sol", "Vera"}
	lastNames  = []string{"Kline", "Pulse", "Vector", "Orbit", "Haze", "Reyes", "Stone", "Volt", "Echo", "Wilde", "Drift", "Marlow", "Quartz", "Sable"}
	adjectives = []string{"Midnight", "Golden", "Electric", "Velvet", "Neon", "Silent", "Crystal", "Broken", "Infinite", "Liquid", "Solar", "Hidden", "Wild", "Lost", "Deep", "Bright"}
	nouns      = []string{"Signal", "Hour", "Garden", "Machine", "Horizon", "Echoes", "Motion", "Rain", "Fever", "Dreams", "Groove", "Circuit", "Tide", "Light", "Pulse", "Avenue"}
	mixNames   = []string{"Original Mix", "Extended Mix", "Club Mix", "Dub", "Radio Edit", "VIP", "Remix"}
	labelNames = []string{"Playground Records", "Synthetic Sounds", "Dummy Data Recordings", "Null & Void", "Loopback Music"}
)

// addCatalogue adds n deterministic dummy tracks (audio rendered on demand,
// a groove at the track's real tempo and key). About a third carry no BPM
// or key tag, so the player analyses them and writes the result back.
func (b *backend) addCatalogue(first int64, n int) int64 {
	r := rand.New(rand.NewPCG(7, 11))
	byGenre := map[string][]library.TrackID{}
	now := time.Now()
	num := first
	add := func(title, artist, genre string, bpm float64, key library.Key, tagged bool) {
		id := b.trackID(num)
		path := "C:/EAAS Playground/catalogue/" + strconv.FormatInt(num, 10) + ".wav"
		t := library.Track{
			ID: id, Title: title, Artist: artist, Genre: genre,
			Album:   []string{"", artist + " - " + nouns[r.IntN(len(nouns))] + " EP", "Playground Compilation Vol. " + strconv.Itoa(1+r.IntN(5))}[r.IntN(3)],
			Label:   labelNames[r.IntN(len(labelNames))],
			Comment: fmt.Sprintf("dummy #%d - audio is a %s BPM groove in %s", num, fmtNum(bpm), key.Camelot()),
			Year:    1995 + r.IntN(32), Rating: 20 * r.IntN(6), Length: genSeconds, Key: library.NoKey,
			DateAdded: now.Add(-time.Duration(r.IntN(700*24)) * time.Hour), Filename: strconv.FormatInt(num, 10) + ".wav",
			Media: library.Media{Path: path, Size: wavSize(genSeconds)}, ArtworkID: id.String(),
		}
		if tagged {
			v := bpm
			t.BPM, t.Key = &v, key
		}
		seed := uint64(num)
		b.add(&entry{
			track:   t,
			synth:   func() []byte { return grooveWAV(bpm, key, genSeconds, seed) },
			artwork: cover(genre, short(genre), fmtNum(bpm), key.Camelot()),
		}, true)
		byGenre[genre] = append(byGenre[genre], id)
		num++
	}
	for i := 0; i < n; i++ {
		g := dummyGenres[r.IntN(len(dummyGenres))]
		bpm := math.Round(g.lo + r.Float64()*(g.hi-g.lo))
		title := adjectives[r.IntN(len(adjectives))] + " " + nouns[r.IntN(len(nouns))]
		if r.IntN(3) == 0 {
			title += " (" + mixNames[r.IntN(len(mixNames))] + ")"
		}
		artist := firstNames[r.IntN(len(firstNames))] + " " + lastNames[r.IntN(len(lastNames))]
		add(title, artist, g.name, bpm, library.Key(r.IntN(24)), r.IntN(3) != 0)
	}
	// Unicode and odd names, to see how the player renders and searches them.
	var unicode []library.TrackID
	for _, u := range []struct{ title, artist string }{
		{"Café del Mär", "Ünïcödé Ënsemble"}, {"東京ナイト (Tokyo Night)", "ナイト Crew"}, {"🔥 Fire Starter 🔥", "Emoji Test"},
		{"Ελληνικά Νύχτα", "Αθήνα Sound"}, {"Ça Va Très Bien", "Les Accents"},
	} {
		add(u.title, u.artist, "House", 124, 1, true)
		unicode = append(unicode, b.trackID(num-1))
	}
	b.addFolder("", folderCatalogue, "Dummy catalogue", nil, nil)
	genres := make([]string, 0, len(byGenre))
	for g := range byGenre {
		genres = append(genres, g)
	}
	sort.Strings(genres)
	for i, g := range genres {
		b.addFolder(folderCatalogue, strconv.Itoa(11000+i), g, byGenre[g], nil)
	}
	b.addFolder("", folderUnicode, "Unicode test: Ünïcödé 東京 Ελληνικά 🔥", unicode, nil)
	return num
}

// addMusic adds the audio files under dir (tags, duration, artwork) with
// one folder per sub-folder, below a "My music" folder.
func (b *backend) addMusic(first int64, dir string) (int64, error) {
	dir = filepath.Clean(dir)
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".mp3", ".m4a", ".mp4", ".aac", ".flac", ".wav", ".aif", ".aiff", ".ogg", ".alac":
			if !d.IsDir() {
				paths = append(paths, p)
			}
		}
		return nil
	})
	if err != nil {
		return first, err
	}
	sort.Strings(paths)
	b.addFolder("", folderMyMusic, "My music ("+filepath.Base(dir)+")", nil, nil)
	folderIDs := map[string]string{dir: folderMyMusic}
	nextFolder := 10000
	var ensure func(d string) string
	ensure = func(d string) string {
		if id, ok := folderIDs[d]; ok {
			return id
		}
		up := filepath.Dir(d)
		if up == d { // outside dir (cannot happen with WalkDir)
			return folderMyMusic
		}
		parent := ensure(up)
		id := strconv.Itoa(nextFolder)
		nextFolder++
		b.addFolder(parent, id, filepath.Base(d), nil, nil)
		folderIDs[d] = id
		return id
	}
	num := first
	for _, p := range paths {
		t, art := describe(p)
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		t.ID = b.trackID(num)
		t.Media = library.Media{Path: filepath.ToSlash(p), Size: info.Size()}
		t.DateAdded = info.ModTime()
		if len(art) > 0 {
			t.ArtworkID = t.ID.String()
		}
		b.add(&entry{track: t, file: p, artwork: art}, true)
		fid := ensure(filepath.Dir(p))
		b.mu.Lock()
		b.folders[fid].tracks = append(b.folders[fid].tracks, t.ID)
		b.mu.Unlock()
		num++
	}
	return num, nil
}
