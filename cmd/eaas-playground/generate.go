package main

import (
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"enginedj-eaas/library"
)

// Generated tracks are not stored anywhere: their number encodes what they
// are, so any number a player sends back can be turned into a track again.
// All numbers stay below 2^31.
const (
	genBase    = 1_000_000_000
	kindStride = 100_000_000
	kindBeat   = 1 // params: bpm*10*100 + key index
	kindTone   = 2 // params: hz*10
	kindHelp   = 3 // params: index into helpLines
	kindGenre  = 4 // params: genre hash*10 + n (genre name kept in backend.generated)
	kindLive   = 5 // live rows created at startup (clock, search header)
	genSeconds = 60
)

func genNumber(kind int, params int64) int64 { return genBase + int64(kind)*kindStride + params }

// helpLines are shown as tracks when the DJ searches for "help".
var helpLines = []string{
	"The search box is a command line - try these:",
	"128  ->  tracks at 128 BPM (closest first)",
	"120-126  or  >125  ->  BPM range",
	"8a  /  8a+  ->  key / harmonically compatible keys",
	"#house  /  genre:techno  ->  genre",
	"by:nova  ->  artist",
	"2015  /  90s  ->  year / decade      4*  ->  rating",
	"beat 128 8a  ->  generate a groove at 128 BPM in 8A",
	"tone 440  ->  generate a sine tone",
	"next  ->  mixable tracks for the last loaded one",
	"random  /  new  /  history",
	// Placeholders for empty folders:
	"Nothing loaded yet - load any track on a deck",
	"Nothing analysed yet - load a track the player has not analysed",
	"Search something on the player first",
}

const (
	helpNothingLoaded   = 11
	helpNothingAnalysed = 12
	helpNoSearch        = 13
)

func wavSize(seconds int) int64 { return 44 + 4*int64(seconds)*sampleRate }

// generate builds the generated track with number n, or nil.
func (b *backend) generate(n int64) *entry {
	if n < genBase {
		return nil
	}
	kind, p := (n-genBase)/kindStride, (n-genBase)%kindStride
	switch kind {
	case kindBeat:
		bpm, key := float64(p/100)/10, library.Key(p%100)
		if bpm < 60 || bpm > 200 || key > 23 {
			return nil
		}
		return b.grooveEntry(n, bpm, key, "Generated", "Beat "+fmtNum(bpm)+" BPM "+key.Camelot(), "EAAS Playground generator", true)
	case kindTone:
		hz := float64(p) / 10
		if hz < 20 || hz > 20000 {
			return nil
		}
		e := b.synthEntry(n, "Tone "+fmtNum(hz)+" Hz", "EAAS Playground generator", "Test tone", 15, func() []byte { return toneWAV(hz, 15) })
		e.artwork = cover("tone", "TONE", fmtNum(hz), "Hz")
		return e
	case kindHelp:
		if p >= int64(len(helpLines)) {
			return nil
		}
		e := b.synthEntry(n, helpLines[p], "EAAS Playground - search help", "Help", 3, func() []byte { return toneWAV(880, 3) })
		e.artwork = cover("help", "?", "HELP")
		return e
	case kindGenre:
		b.mu.RLock()
		genre, ok := b.generated[n]
		b.mu.RUnlock()
		if !ok {
			return nil
		}
		bpm := genreTempo(genre) + float64(p%10)
		key := library.Key(int(hash32(genre)+uint32(p%10)*7) % 24)
		return b.grooveEntry(n, bpm, key, genre, fmt.Sprintf("%s Tool %d", genre, p%10+1), "Web genre (MusicBrainz)", true)
	}
	return nil
}

func (b *backend) synthEntry(n int64, title, artist, genre string, seconds int, render func() []byte) *entry {
	id := b.trackID(n)
	return &entry{
		track: library.Track{
			ID: id, Title: title, Artist: artist, Album: "EAAS Playground", Genre: genre, Label: "EAAS Playground",
			Key: library.NoKey, Length: seconds, DateAdded: time.Now(), Filename: strconv.FormatInt(n, 10) + ".wav",
			Media:     library.Media{Path: "C:/EAAS Playground/generated/" + strconv.FormatInt(n, 10) + ".wav", Size: wavSize(seconds)},
			ArtworkID: id.String(),
		},
		synth: render,
	}
}

// grooveEntry is a track whose audio is a groove at bpm in key; withTags
// controls whether BPM and key are announced (or left for the player's
// analysis).
func (b *backend) grooveEntry(n int64, bpm float64, key library.Key, genre, title, artist string, withTags bool) *entry {
	e := b.synthEntry(n, title, artist, genre, genSeconds, func() []byte { return grooveWAV(bpm, key, genSeconds, uint64(n)) })
	if withTags {
		v := bpm
		e.track.BPM, e.track.Key = &v, key
	}
	e.track.Comment = "rendered on request"
	e.artwork = cover(genre, short(genre), fmtNum(bpm), key.Camelot())
	return e
}

// genreTool returns the n-th generated track of a web genre.
func (b *backend) genreTool(genre string, i int) library.TrackID {
	n := genNumber(kindGenre, int64(hash32(genre)%1_000_000)*10+int64(i))
	b.mu.Lock()
	if _, taken := b.generated[n]; !taken {
		b.generated[n] = genre
	}
	b.mu.Unlock()
	return b.trackID(n)
}

func hash32(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s))
	return h.Sum32()
}

func fmtNum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func fmtBPM(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmtNum(*v)
}

func short(s string) string {
	if len(s) > 6 {
		return s[:6]
	}
	return s
}
