// Package synth describes the synthetic Engine library used to record golden
// answers from Engine DJ: deterministic tracks, artwork, performance data,
// playlists and smartlists that exercise the edge cases of the protocol
// (NULL and empty fields, Unicode, out-of-range keys, rounding, foreign
// origin databases, odd paths, missing files, corrupt blobs …).
//
// The rows are inserted into an m.db that Engine DJ created itself (Populate),
// and WriteMedia recreates the exact audio files the rows point to, so a test
// can serve the recorded database again and compare answers byte for byte.
package synth

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"

	"enginedj-eaas/perfdata"
)

// MediaDir is the folder, inside the "Engine Library" folder, that holds the
// synthetic audio files. Track paths are stored relative to the "Engine
// Library" folder (live run 1: Engine DJ resolves Track.path against it).
const MediaDir = "EAASSynth"

// ForeignDB and ForeignUpperDB are origin databases of tracks that were
// imported from other libraries.
const (
	ForeignDB      = "11111111-2222-3333-4444-555555555555"
	ForeignUpperDB = "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"
	// StaleDB is a database uuid that no track belongs to (dangling
	// playlist entities, as left behind by Engine DJ migrations).
	StaleDB = "f951b6b7-30e8-4926-8c80-ef274a46ccc3"
)

// AbsoluteMarker in a Track.Path is replaced by the library root (forward
// slashes) when the rows are written, giving an absolute path.
const AbsoluteMarker = "<ROOT>"

// Track is one Track row. Nil pointers are SQL NULL.
type Track struct {
	ID          int64
	OriginDB    string // "" = this library (filled in by Engine DJ's trigger)
	OriginID    int64  // 0 = ID
	Title       *string
	Artist      *string
	Album       *string
	Genre       *string
	Comment     *string
	Label       *string
	Composer    *string
	Remixer     *string
	Key         *int64
	Rating      *int64
	Year        *int64
	Length      *int64
	BPM         *int64 // Track.bpm (INTEGER, legacy)
	BPMAnalyzed *float64
	DateAdded   *int64
	ArtID       *int64
	Path        *string // relative to the "Engine Library" folder, or containing AbsoluteMarker
	File        string  // media file (relative to the library root) to create; "" = none
	Samples     int     // audio length of File in samples (0 with File set = empty file)
	FileType    string
	Analyzed    bool
	Available   bool
	Perf        *Perf
}

// Perf is the track's PerformanceData row. Nil fields stay NULL.
type Perf struct {
	TrackData          []byte
	Overview           []byte
	BeatData           []byte
	QuickCues          []byte
	Loops              []byte
	ThirdPartySourceID *int64
	ActiveOnLoadLoops  *int64
}

// Art is one AlbumArt row. Hash is a TEXT hash (legacy rows, art kept in
// Blob) or a 20-byte SHA-1 (current rows: Blob NULL, art in the Artwork
// folder, see ArtFile).
type Art struct {
	ID   int64
	Hash any    // string, []byte or nil
	Blob []byte // nil = NULL
}

// Playlist is one Playlist row. Children and siblings are ordered as the user
// sees them; Populate derives nextListId from that order.
type Playlist struct {
	ID        int64
	Title     string
	Persisted bool
	Exported  bool
	Entries   []Entry
	Children  []Playlist
}

// Entry is one PlaylistEntity row. DB "" = this library.
type Entry struct {
	TrackID    int64
	DB         string
	Membership int64
}

// Smartlist is one Smartlist row; Parent is the parent playlist id (0 =
// root) and Before the playlist id or smartlist uuid it is listed before
// ("" = last).
type Smartlist struct {
	UUID   string
	Title  string
	Parent int64
	Before string
	Rules  string
}

// Library is the complete synthetic content.
type Library struct {
	Tracks     []Track
	Art        []Art
	Playlists  []Playlist // root level, in UI order
	Smartlists []Smartlist
	// ArtFiles are files of the "Engine Library/Artwork" folder by name.
	ArtFiles map[string][]byte
	// RGB are the RGB overview files ("Database2/OverviewData/<uuid>/<id>.rgb")
	// by local track id; an empty slice is an empty file.
	RGB map[int64][]byte
}

func str(s string) *string   { return &s }
func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }
func cue(name string, pos float64, a, r, g, b uint8) perfdata.Cue {
	return perfdata.Cue{Name: name, Position: pos, Color: perfdata.ARGB{A: a, R: r, G: g, B: b}}
}

// trackData returns a trackData blob in Engine's layout (qCompress of: f64
// sample rate, i64 sample count, i32 key, three f64 loudness values, all
// big-endian — decoded from Engine DJ-written rows). Engine DJ does not send
// it over EAAS; it is present so the rows look like analysed tracks.
func trackData(sampleRate float64, samples float64, key int64) []byte {
	raw := make([]byte, 0, 44)
	raw = appendF64(raw, sampleRate)
	raw = appendI64(raw, int64(samples))
	raw = append(raw, byte(key>>24), byte(key>>16), byte(key>>8), byte(key))
	raw = appendF64(raw, 0.75)
	raw = appendF64(raw, 0.5)
	raw = appendF64(raw, 0.25)
	return perfdata.Compress(raw)
}

func appendF64(b []byte, v float64) []byte { return appendI64(b, int64(math.Float64bits(v))) }
func appendI64(b []byte, v int64) []byte {
	return append(b, byte(v>>56), byte(v>>48), byte(v>>40), byte(v>>32), byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

// waveform returns a small deterministic overview waveform.
func waveform(samples float64, n int, seed int) []byte {
	entries := make([][3]byte, n)
	for i := range entries {
		v := (i*37 + seed*11) % 256
		entries[i] = [3]byte{byte(v), byte((v * 3) % 256), byte((v * 7) % 256)}
	}
	return perfdata.NewOverviewWaveform(samples, entries).Encode()
}

func fullCues() []byte {
	q := perfdata.EmptyQuickCues(8)
	q.Cues[0] = cue("Intro", 0, 255, 255, 0, 0)
	q.Cues[2] = cue("Drop", 88200.5, 255, 0, 255, 0)
	q.Cues[7] = cue("", 132300, 255, 0, 0, 255)
	q.MainCue, q.MainCueAdjusted, q.DefaultMainCue = 4410, true, 0
	return q.Encode()
}

func fullLoops() []byte {
	l := perfdata.EmptyLoops(8)
	l[0] = perfdata.Loop{Name: "Loop A", Start: 0, End: 88200, StartSet: true, EndSet: true, Color: perfdata.ARGB{A: 255, R: 255, G: 128}}
	l[3] = perfdata.Loop{Name: "Lööp B", Start: 44100, End: 66150, StartSet: true, EndSet: true, Color: perfdata.ARGB{A: 255, B: 200}}
	l[5] = perfdata.Loop{Name: "Start only", Start: 1000, End: -1, StartSet: true, EndSet: false, Color: perfdata.ARGB{A: 255, R: 1, G: 2, B: 3}}
	return perfdata.EncodeLoops(l)
}

// Synthetic returns the synthetic library. It is a function so that callers
// cannot mutate a shared copy.
func Synthetic() *Library {
	lib := &Library{}
	original := jpegImage(32, 32, 250, 200, 0) // the "embedded picture" of art 4
	sum := sha1.Sum(original)
	missing := sha1.Sum([]byte("art whose cache file is missing"))
	lib.Art = []Art{
		{ID: 1, Hash: "3a1c5e0f9b7d2a4c6e8f0a1b3c5d7e9f1a2b3c4d", Blob: pngImage(8, 8, 220, 30, 30)}, // legacy: TEXT hash + PNG blob
		{ID: 2, Hash: "4b2d6f1a0c8e3b5d7f9a1b2c4d6e8fa0b1c2d3e4", Blob: jpegImage(8, 8, 30, 200, 30)},
		{ID: 3, Hash: "5c3e7a2b1d9f4c6e8a0b2c3d5e7f9ab1c2d3e4f5", Blob: pngImage(16, 9, 30, 30, 220)},
		{ID: 4, Hash: sum[:], Blob: nil}, // current: SHA-1 hash, art in Artwork/<b64>.jpg (GET_ALBUM_ART)
		{ID: 5, Hash: "synth-empty", Blob: []byte{}},
		{ID: 6, Hash: "synth-garbage", Blob: []byte("not an image")},
		{ID: 7, Hash: missing[:], Blob: nil}, // current row whose cache file is missing
	}
	lib.ArtFiles = map[string][]byte{ArtFile(sum[:]): jpegImage(8, 8, 250, 200, 0)}

	const sr = 44100.0
	analysed := func(seed int, bpm float64, samples float64) *Perf {
		return &Perf{
			TrackData:         trackData(sr, samples, int64(seed%24)),
			Overview:          waveform(samples, 1024, seed),
			BeatData:          perfdata.NewConstantBeatGrid(sr, samples, bpm, 0).Encode(),
			QuickCues:         perfdata.EmptyQuickCues(8).Encode(),
			Loops:             perfdata.EncodeLoops(perfdata.EmptyLoops(8)),
			ActiveOnLoadLoops: i64(0),
		}
	}
	file := func(id int64) (string, *string) {
		name := MediaDir + "/t" + itoa(id) + ".wav"
		return name, str(name)
	}
	add := func(t Track) {
		if t.File == "" && t.Path == nil {
			t.File, t.Path = file(t.ID)
		}
		if t.Samples == 0 && t.File != "" && !t.emptyFile() {
			t.Samples = int(4410 * (1 + t.ID%5))
		}
		if t.FileType == "" {
			t.FileType = "wav"
		}
		lib.Tracks = append(lib.Tracks, t)
	}

	// 1–12: complete, analysed tracks with distinct sort/search material.
	add(Track{ID: 1, Title: str("Alpha Wave"), Artist: str("Synth Artist"), Album: str("First Album"), Genre: str("House"),
		Comment: str("first"), Label: str("Label A"), Composer: str("Composer A"), Remixer: str("Remixer A"),
		Key: i64(0), Rating: i64(100), Year: i64(2020), Length: i64(185), BPM: i64(120), BPMAnalyzed: f64(120),
		DateAdded: i64(1700000000), ArtID: i64(1), Analyzed: true, Available: true,
		Perf: &Perf{TrackData: trackData(sr, 8157600, 0), Overview: waveform(8157600, 1024, 1),
			BeatData: perfdata.NewConstantBeatGrid(sr, 8157600, 120, 22050).Encode(), QuickCues: fullCues(), Loops: fullLoops(),
			ActiveOnLoadLoops: i64(1)}})
	add(Track{ID: 2, Title: str("alpha wave"), Artist: str("synth artist"), Album: str("First Album"), Genre: str("house"),
		Key: i64(1), Rating: i64(80), Year: i64(2020), Length: i64(240), BPMAnalyzed: f64(127.5),
		DateAdded: i64(1700000001), ArtID: i64(1), Analyzed: true, Available: true, Perf: analysed(2, 127.5, 10584000)})
	add(Track{ID: 3, Title: str("Beta Wave"), Artist: str("Synth Artist"), Album: str("Second Album"), Genre: str("Techno"),
		Key: i64(23), Rating: i64(60), Year: i64(2021), Length: i64(301), BPMAnalyzed: f64(127.49999),
		DateAdded: i64(1700002800), ArtID: i64(2), Analyzed: true, Available: true, Perf: &Perf{}})
	add(Track{ID: 4, Title: str("beta"), Artist: str("The Testers"), Album: str("Second Album"), Genre: str("Drum & Bass"),
		Key: i64(12), Rating: i64(40), Year: i64(1999), Length: i64(59), BPMAnalyzed: f64(174),
		DateAdded: i64(1699999999), ArtID: i64(3), Analyzed: true, Available: true,
		Perf: func() *Perf {
			p := analysed(4, 174, 2601900)
			q := perfdata.EmptyQuickCues(8)
			q.Cues[1] = cue("Ünïcödé 東京 🔥", -1000, 255, 10, 20, 30)
			q.Cues[4] = cue("zero alpha", 500, 0, 40, 50, 60)
			q.MainCue, q.MainCueAdjusted, q.DefaultMainCue = -1000, false, 2205
			p.QuickCues = q.Encode()
			return p
		}()})
	add(Track{ID: 5, Title: str("Épsilon"), Artist: str("Ünïcode Artist"), Album: str("Ålbum"), Genre: str("Électro"),
		Key: i64(5), Rating: i64(20), Year: i64(2000), Length: i64(60), BPMAnalyzed: f64(125.00000000000001),
		DateAdded: i64(1710000000), ArtID: i64(1), Analyzed: true, Available: true,
		Perf: func() *Perf {
			p := analysed(5, 125, 2646000)
			l := perfdata.EmptyLoops(8)
			l[1] = perfdata.Loop{Name: "only start", Start: 100, End: 0, StartSet: true, Color: perfdata.ARGB{A: 255}}
			l[2] = perfdata.Loop{Name: "only end", Start: 0, End: 200, EndSet: true, Color: perfdata.ARGB{A: 255}}
			l[6] = perfdata.Loop{Name: "nan end", Start: 0, End: math.Inf(1), StartSet: true, EndSet: true, Color: perfdata.ARGB{A: 255}}
			l[7] = perfdata.Loop{Name: "reversed", Start: 5000, End: 100, StartSet: true, EndSet: true, Color: perfdata.ARGB{A: 128, R: 255}}
			p.Loops = perfdata.EncodeLoops(l)
			p.ActiveOnLoadLoops = i64(0xff)
			return p
		}()})
	add(Track{ID: 6, Title: str("Eta"), Artist: str("Ünïcode Artist"), Album: str("Ålbum"), Genre: str("Électro"),
		Key: i64(22), Rating: i64(0), Year: i64(2024), Length: i64(61), BPMAnalyzed: f64(85.3),
		DateAdded: i64(1711846800), ArtID: i64(2), Analyzed: true, Available: true,
		Perf: &Perf{ThirdPartySourceID: i64(0), QuickCues: perfdata.EmptyQuickCues(8).Encode()}})
	add(Track{ID: 7, Title: str("Zeta"), Artist: str("東京 Artist"), Album: str("東京"), Genre: str("Techno"),
		Comment: str("🔥 fire"), Key: i64(6), Rating: i64(100), Year: i64(1969), Length: i64(3599), BPMAnalyzed: f64(99.5),
		DateAdded: i64(1729724400), ArtID: i64(3), Analyzed: true, Available: true,
		Perf: &Perf{ThirdPartySourceID: i64(1)}})
	add(Track{ID: 8, Title: str("zebra"), Artist: str("Zed"), Album: str("Zed Album"), Genre: str("Techno"),
		Comment: str("100% legit"), Key: i64(7), Rating: i64(50), Year: i64(2101), Length: i64(3600), BPMAnalyzed: f64(100.5),
		DateAdded: i64(0), ArtID: i64(1), Analyzed: true, Available: true,
		Perf: &Perf{ThirdPartySourceID: i64(2)}})
	add(Track{ID: 9, Title: str("10 Steps"), Artist: str("alpha"), Album: str("Numbers"), Genre: str("Hip-Hop"),
		Comment: str("under_score"), Key: i64(8), Rating: i64(255), Year: i64(0), Length: i64(3661), BPMAnalyzed: f64(0),
		DateAdded: i64(4102444800), Analyzed: true, Available: true, Perf: &Perf{ThirdPartySourceID: i64(7)}})
	add(Track{ID: 10, Title: str("2 Steps"), Artist: str("Beta Band"), Album: str("Numbers"), Genre: str("Hip-Hop"),
		Comment: str(`back\slash`), Key: i64(9), Rating: i64(20), Year: i64(1999), Length: i64(1), BPMAnalyzed: f64(-5),
		DateAdded: i64(-86400), ArtID: i64(999), Analyzed: true, Available: true})
	add(Track{ID: 11, Title: str(" Leading Space"), Artist: str("O'Brien"), Album: str("Quotes"), Genre: str("Ambient"),
		Comment: str("quote ' single"), Key: i64(10), Rating: i64(40), Year: i64(2020), Length: i64(7322), BPMAnalyzed: f64(1000),
		DateAdded: i64(1700000000), ArtID: i64(4), Analyzed: true, Available: true})
	add(Track{ID: 12, Title: str("_underscore_start"), Artist: str(`Quote "Double"`), Album: str("Quotes"), Genre: str("Ambient"),
		Comment: str(`dq " double`), Key: i64(11), Rating: i64(60), Year: i64(2020), Length: i64(359999), BPMAnalyzed: f64(140),
		DateAdded: i64(1700000000), ArtID: i64(5), Analyzed: true, Available: true})

	// 13–14: NULL and empty everything.
	add(Track{ID: 13, Analyzed: false, Available: true, ArtID: nil})
	add(Track{ID: 14, Title: str(""), Artist: str(""), Album: str(""), Genre: str(""), Comment: str(""), Label: str(""),
		Composer: str(""), Remixer: str(""), Key: i64(0), Rating: i64(0), Year: i64(0), Length: i64(0), BPM: i64(0),
		BPMAnalyzed: f64(0), DateAdded: i64(0), ArtID: i64(6), Analyzed: true, Available: true})

	// 15–23: key and BPM edge cases, more sort material.
	add(Track{ID: 15, Title: str("Ünïcode Title"), Artist: str("Ünïcode Artist"), Genre: str("House"), Key: i64(13),
		BPM: i64(98), Length: i64(200), DateAdded: i64(1700000100), ArtID: i64(1), Analyzed: true, Available: true,
		File: MediaDir + "/Ünïcødé 東京 🔥.wav", Path: str(MediaDir + "/Ünïcødé 東京 🔥.wav")})
	add(Track{ID: 16, Title: str("東京 Nights"), Artist: str("東京 Artist"), Album: str("東京"), Genre: str("House"), Key: i64(-1),
		BPMAnalyzed: f64(128), Length: i64(201), DateAdded: i64(1700000200), Analyzed: true, Available: true})
	add(Track{ID: 17, Title: str("🔥 Fire Track"), Artist: str("Zed"), Genre: str("House"), Key: i64(24),
		BPMAnalyzed: f64(128.4), Length: i64(202), DateAdded: i64(1700000300), Analyzed: true, Available: true})
	add(Track{ID: 18, Title: str("100% Pure"), Artist: str("The Testers"), Genre: str("Tech House"), Key: i64(99),
		BPMAnalyzed: f64(128.6), Length: i64(203), DateAdded: i64(1700000400), Analyzed: true, Available: true,
		File: MediaDir + "/100% a+b&c=d #1.wav", Path: str(MediaDir + "/100% a+b&c=d #1.wav")})
	add(Track{ID: 19, Title: str("O'Brien's Song"), Artist: str("O'Brien"), Genre: str("Tech House"), Key: i64(14),
		BPMAnalyzed: f64(120.0), BPM: i64(119), Length: i64(204), DateAdded: i64(1700000500), Analyzed: true, Available: true,
		File: MediaDir + "/backslash.wav", Path: str(MediaDir + `\backslash.wav`)})
	add(Track{ID: 20, Title: str(`Quote "Double"`), Artist: str("Synth Artist"), Genre: str("Tech House"), Key: i64(15),
		BPMAnalyzed: f64(121), Length: i64(205), DateAdded: i64(1700000600), Analyzed: true, Available: true,
		File: MediaDir + "/dot.wav", Path: str("./" + MediaDir + "/../" + MediaDir + "/dot.wav")})
	add(Track{ID: 21, Title: str(`Back\Slash`), Artist: str("Synth Artist"), Genre: str("Drum & Bass"), Key: i64(16),
		BPMAnalyzed: f64(172), Length: i64(206), DateAdded: i64(1700000700), Analyzed: true, Available: true,
		File: MediaDir + "/double.wav", Path: str(MediaDir + "//double.wav")})
	add(Track{ID: 22, Title: str("Absolute Path"), Artist: str("The Testers"), Genre: str("Drum & Bass"), Key: i64(17),
		BPMAnalyzed: f64(170), Length: i64(207), DateAdded: i64(1700000800), Analyzed: true, Available: true,
		File: MediaDir + "/absolute.wav", Path: str(AbsoluteMarker + "/" + MediaDir + "/absolute.wav")})
	add(Track{ID: 23, Title: str("Sub Dir"), Artist: str("Beta Band"), Genre: str("Ambient"), Key: i64(18),
		BPMAnalyzed: f64(90), Length: i64(208), DateAdded: i64(1700000900), Analyzed: true, Available: true,
		File: MediaDir + "/Sub Dir/inner.WAV", Path: str(MediaDir + "/Sub Dir/inner.WAV")})

	// 24–26: missing, empty and unavailable files.
	add(Track{ID: 24, Title: str("Missing File"), Artist: str("Ghost"), Genre: str("Ambient"), Key: i64(19),
		BPMAnalyzed: f64(110), Length: i64(209), DateAdded: i64(1700001000), Analyzed: true, Available: true,
		Path: str(MediaDir + "/missing.wav")})
	add(Track{ID: 25, Title: str("Empty File"), Artist: str("Ghost"), Genre: str("Ambient"), Key: i64(20),
		BPMAnalyzed: f64(111), Length: i64(210), DateAdded: i64(1700001100), Analyzed: true, Available: true,
		File: MediaDir + "/empty.wav", Path: str(MediaDir + "/empty.wav")})
	add(Track{ID: 26, Title: str("Unavailable Flag"), Artist: str("Ghost"), Genre: str("Ambient"), Key: i64(21),
		BPMAnalyzed: f64(112), Length: i64(211), DateAdded: i64(1700001200), ArtID: i64(7), Analyzed: true, Available: false})

	// 27–29: origin ids from other databases and a renumbered origin.
	add(Track{ID: 27, OriginDB: ForeignDB, OriginID: 900, Title: str("Imported Foreign"), Artist: str("Visitor"),
		Genre: str("House"), Key: i64(2), BPMAnalyzed: f64(124), Length: i64(212), DateAdded: i64(1700001300),
		ArtID: i64(2), Analyzed: true, Available: true, Perf: analysed(27, 124, 9349200)})
	add(Track{ID: 28, OriginDB: ForeignUpperDB, OriginID: 28, Title: str("Imported Upper"), Artist: str("Visitor"),
		Genre: str("House"), Key: i64(3), BPMAnalyzed: f64(124), Length: i64(213), DateAdded: i64(1700001400),
		Analyzed: true, Available: true})
	add(Track{ID: 29, OriginID: 3300, Title: str("Renumbered Origin"), Artist: str("Visitor"), Genre: str("House"),
		Key: i64(4), BPMAnalyzed: f64(124), Length: i64(214), DateAdded: i64(1700001500), Analyzed: true, Available: true})

	// 30–48: plain tracks so that lists span several pages.
	genres := []string{"House", "Techno", "Tech House", "Drum & Bass", "Hip-Hop"}
	artists := []string{"Synth Artist", "The Testers", "Beta Band", "Zed", "alpha"}
	for id := int64(30); id <= 48; id++ {
		n := int(id)
		add(Track{ID: id, Title: str("Filler " + itoa(id)), Artist: str(artists[n%len(artists)]),
			Album: str("Filler Album " + itoa(id%3)), Genre: str(genres[n%len(genres)]), Comment: str("filler"),
			Label: str("Label " + string(rune('A'+n%3))), Key: i64(id % 24), Rating: i64(int64(n%6) * 20),
			Year: i64(2000 + id%25), Length: i64(150 + id), BPMAnalyzed: f64(100 + float64(n%9)*5),
			DateAdded: i64(1700100000 + 3600*id), ArtID: artFor(id), Analyzed: true, Available: true,
			Perf: analysed(n, 100+float64(n%9)*5, float64(sr*float64(150+id)))})
	}
	// Corrupt blobs (GetTrack must fail somehow; recorded last, see RiskyCases).
	lib.Tracks[46].Perf.QuickCues = func() []byte { // track 47: nine cue slots
		q := perfdata.EmptyQuickCues(9)
		return q.Encode()
	}()
	lib.Tracks[47].Perf.Loops = []byte{8, 0, 0, 0, 0, 0, 0, 0, 3, 'a'} // track 48: truncated loops

	lib.Playlists = []Playlist{
		{ID: 3, Title: "Folder", Persisted: true, Entries: entries(7, 8, 9, 10),
			Children: []Playlist{
				{ID: 5, Title: "Child B", Persisted: true, Entries: entries(11, 12),
					Children: []Playlist{{ID: 6, Title: "Grandchild", Persisted: true, Entries: entries(12, 7)}}},
				{ID: 4, Title: "Child A", Persisted: true, Exported: true, Entries: entries(9, 10)},
			}},
		{ID: 1, Title: "Synth Set", Persisted: true, Entries: append(entries(5, 1, 3, 2),
			Entry{TrackID: 900, DB: ForeignDB}, Entry{TrackID: 3300})},
		{ID: 10, Title: "Big List", Persisted: true, Entries: entries(48, 47, 46, 45, 44, 43, 42, 41, 40, 39, 38, 37, 36,
			35, 34, 33, 32, 31, 30, 29, 28, 26, 25, 24, 23, 22, 21, 20, 19, 18)},
		{ID: 2, Title: "Ünïcode Lïst 東京", Persisted: true, Entries: entries(15, 16, 17)},
		{ID: 7, Title: "Empty", Persisted: true},
		{ID: 11, Title: "Dangling & Others", Persisted: true, Entries: []Entry{
			{TrackID: 5000}, {TrackID: 1, DB: StaleDB}, {TrackID: 4}, {TrackID: 900, DB: ForeignDB},
			{TrackID: 28, DB: ForeignUpperDB}, {TrackID: 28, DB: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}, {TrackID: 29}}},
		{ID: 8, Title: "Hidden", Persisted: false, Entries: entries(1, 2),
			Children: []Playlist{{ID: 9, Title: "Hidden Child", Persisted: false, Entries: entries(3)}}},
		{ID: 12, Title: "zz last", Persisted: true, Entries: entries(1)},
	}

	lib.RGB = map[int64][]byte{
		1:  waveform(8157600, 1024, 101),
		27: waveform(9349200, 1024, 127),
		3:  {},           // empty file: GET_RGB_OVERVIEW gives NULL
		4:  {0, 0, 0, 0}, // what an SC LIVE 4 writes before it has an RGB overview
	}

	// Smartlists: Engine DJ's writer format (report 16) plus hand-written
	// variants its compiler accepts or rejects.
	sl := func(n int) string {
		return "5a5a5a5a-0000-4000-8000-0000000000" + string(rune('0'+n/10)) + string(rune('0'+n%10))
	}
	type R = [3]string
	root := []Smartlist{
		{UUID: sl(2), Title: "Synth or Zed", Rules: Rules("one", R{"artist", "LIKE", "'%synth%'"}, R{"artist", "=", "'Zed'"})},
		{UUID: sl(3), Title: "Compatible 8B", Rules: Rules("all", R{"key", "IN", "(0,1,22,2)"})},
		{UUID: sl(8), Title: "Added 14 Nov 2023", Rules: Rules("all", R{"dateAdded", "BETWEEN", "1699916400 AND 1700002799"})},
		{UUID: sl(9), Title: "Escaped Percent", Rules: Rules("all", R{"title", "LIKE", `'%100\%%'`})},
		{UUID: sl(10), Title: "Underscore Wildcard", Rules: Rules("all", R{"title", "LIKE", "'%_%'"})},
		{UUID: sl(11), Title: "Empty Title", Rules: Rules("all", R{"title", "IS", "'true'"})},
		{UUID: sl(12), Title: "Has Comment", Rules: Rules("all", R{"comment", "IS NOT", "'false'"})},
		{UUID: sl(13), Title: "WAV Files", Rules: Rules("all", R{"fileType", "LIKE", "'WAV'"})},
		{UUID: sl(14), Title: "Future Rule Skipped", Rules: `{"match":"all","rules":[{"col":"title","con":"LIKE","param":"'%zzz%'","v":"2.22.0"},{"col":"genre","con":"LIKE","param":"'%techno%'","v":"2.20.0"}],"rv":2}`},
		{UUID: sl(15), Title: "Broken Equal Escape", Rules: Rules("all", R{"title", "=", `'my\_song'`})},
		{UUID: sl(16), Title: "Broken Empty Rules", Rules: `{"match":"all","rules":[],"rv":2}`},
		{UUID: sl(17), Title: "Broken JSON", Rules: `{"match":"all","rules":[`},
		{UUID: sl(18), Title: "Filename Column", Rules: Rules("all", R{"filename", "LIKE", "'%t1%'"})},
		{UUID: sl(19), Title: "Raw Less Equal", Rules: Rules("all", R{"ROUND(bpmAnalyzed)", "<=", "100"})},
		{UUID: sl(20), Title: "Begins With", Rules: Rules("all", R{"title", "BEGINSWITH", "'alpha%'"})},
		{UUID: sl(21), Title: "Has Stems", Rules: Rules("all", R{"stemsStatus", "=", "true"})},
		{UUID: sl(23), Title: "Not House", Rules: Rules("all", R{"genre", "NOT LIKE", "'%house%'"})},
		{UUID: sl(24), Title: "Unicode Equal", Rules: Rules("all", R{"artist", "=", "'Ünïcode Artist'"})},
		{UUID: sl(25), Title: "Match Other", Rules: `{"match":"ALL","rules":[{"col":"genre","con":"=","param":"'House'","v":"2.20.0"},{"col":"genre","con":"=","param":"'Techno'","v":"2.20.0"}],"rv":2}`},
		{UUID: sl(26), Title: "Rating Equal Zero", Rules: Rules("all", R{"IFNULL(rating, 0)", "=", "0"})},
	}
	for i := range root { // chain them after the playlists, in this order
		if i+1 < len(root) {
			root[i].Before = root[i+1].UUID
		}
	}
	lib.Smartlists = append([]Smartlist{
		{UUID: sl(1), Title: "Fast House", Before: "1", Rules: Rules("all", R{"ROUND(bpmAnalyzed)", "BETWEEN", "120 AND 130"}, R{"genre", "LIKE", "'%House%'"})},
		{UUID: sl(4), Title: "Rated", Parent: 3, Before: "4", Rules: Rules("all", R{"IFNULL(rating, 0)", ">", "60"})},
		{UUID: sl(5), Title: "Analysed", Parent: 3, Rules: Rules("all", R{"isAnalyzed", "=", "true"})},
		{UUID: sl(6), Title: "Nineties", Parent: 5, Before: "6", Rules: Rules("all", R{"year", "BETWEEN", "1990 AND 2000"})},
		{UUID: sl(7), Title: "Long", Parent: 6, Rules: Rules("all", R{"length", ">", "3600"})},
		{UUID: sl(22), Title: "Orphan Chain", Before: "deadbeef-0000-4000-8000-000000000000", Rules: Rules("all", R{"title", "LIKE", "'%a%'"})},
	}, root...)
	return lib
}

// Rules returns a Smartlist.rules value exactly as Engine DJ's writer stores
// it: compact JSON, sorted keys, "rv" 2 and "v" "2.20.0" on every rule.
func Rules(match string, rules ...[3]string) string {
	type rule struct {
		Col   string `json:"col"`
		Con   string `json:"con"`
		Param string `json:"param"`
		V     string `json:"v"`
	}
	v := struct {
		Match string `json:"match"`
		Rules []rule `json:"rules"`
		RV    int    `json:"rv"`
	}{Match: match, RV: 2, Rules: []rule{}}
	for _, r := range rules {
		v.Rules = append(v.Rules, rule{r[0], r[1], r[2], "2.20.0"})
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// ArtFile is the Artwork file name of a current-style (20-byte SHA-1) hash.
func ArtFile(hash []byte) string {
	return base64.RawURLEncoding.EncodeToString(hash) + ".jpg"
}

func (t Track) emptyFile() bool { return t.ID == 25 }

func artFor(id int64) *int64 {
	switch id % 4 {
	case 0:
		return nil
	case 1:
		return i64(1)
	case 2:
		return i64(2)
	default:
		return i64(3)
	}
}

func entries(ids ...int64) []Entry {
	out := make([]Entry, len(ids))
	for i, id := range ids {
		out[i] = Entry{TrackID: id}
	}
	return out
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
