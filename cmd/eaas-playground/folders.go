package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"enginedj-eaas/library"
)

// Folder ids (playlist ids must be decimal for players).
const (
	folderLastSearch = "1"
	folderMixNext    = "2"
	folderHistory    = "3"
	folderAnalysed   = "4"
	folderRandom     = "5"
	folderLive       = "6"
	folderByBPM      = "7"
	folderByKey      = "8"
	folderWebGenres  = "9"
	folderMyMusic    = "10"
	folderCatalogue  = "11"
	folderUnicode    = "12"
	folderSuggest    = "13"
)

// Live rows: tracks whose titles the server rewrites while players watch.
const (
	liveClock  = 1
	liveSearch = 2
)

var noteNames = [12]string{"C", "C#", "D", "Eb", "E", "F", "F#", "G", "Ab", "A", "Bb", "B"}

// keyName is the musical name of a key index ("Am", "C").
func keyName(k library.Key) string {
	if k < 0 || int(k) >= len(keyRoots) {
		return ""
	}
	n := noteNames[keyRoots[k]]
	if k%2 == 1 {
		n += "m"
	}
	return n
}

// buildFolders creates the special folders. Content comes from three
// mechanisms: fixed lists the server updates and pushes (last search,
// history, analysed), lists computed each time a player opens the folder
// (mix next, random, by BPM, by key, web genres) and live rows whose titles
// change (clock).
func (b *backend) buildFolders() {
	clock := b.liveRow(liveClock, "Clock", "Live")
	header := b.liveRow(liveSearch, "Search something on the player", "Live")
	b.addFolder("", folderSuggest, "Suggestions (open the track that is playing)", nil, func(b *backend) []library.TrackID {
		if len(b.history) == 0 {
			return []library.TrackID{b.trackID(genNumber(kindHelp, helpNothingLoaded))}
		}
		return nil // one sub-folder per recently loaded track
	})
	b.addSuggestionSlots()
	b.addFolder("", folderLastSearch, "Last search", []library.TrackID{header}, nil)
	b.addFolder("", folderMixNext, "Mix next (after your last load)", nil, func(b *backend) []library.TrackID { return b.mixNext() })
	b.addFolder("", folderHistory, "Loaded on decks", nil, func(b *backend) []library.TrackID {
		if len(b.history) == 0 {
			return []library.TrackID{b.trackID(genNumber(kindHelp, helpNothingLoaded))}
		}
		return slices.Clone(b.history)
	})
	b.addFolder("", folderAnalysed, "Analysed by the player", nil, func(b *backend) []library.TrackID {
		if len(b.analysed) == 0 {
			return []library.TrackID{b.trackID(genNumber(kindHelp, helpNothingAnalysed))}
		}
		return slices.Clone(b.analysed)
	})
	b.addFolder("", folderRandom, "Random 12 (new on every open)", nil, func(b *backend) []library.TrackID {
		ids := slices.Clone(b.collection)
		rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
		return ids[:min(12, len(ids))]
	})
	b.addFolder("", folderLive, "Live clock", []library.TrackID{clock}, nil)

	b.addFolder("", folderByBPM, "By BPM (includes player analysis)", nil, nil)
	ranges := [][2]float64{{0, 100}, {100, 115}, {115, 122}, {122, 126}, {126, 130}, {130, 140}, {140, 160}, {160, 999}}
	for i, r := range ranges {
		title := fmt.Sprintf("%g-%g BPM", r[0], r[1]-1)
		switch i {
		case 0:
			title = "below 100 BPM"
		case len(ranges) - 1:
			title = "160 BPM and up"
		}
		lo, hi := r[0], r[1]
		b.addFolder(folderByBPM, strconv.Itoa(70+i), title, nil, func(b *backend) []library.TrackID {
			return b.filter(func(t *library.Track) bool {
				v := math.Round(bpmOf(t))
				return t.BPM != nil && v >= lo && v < hi
			})
		})
	}
	b.addFolder(folderByBPM, "78", "no BPM yet", nil, func(b *backend) []library.TrackID {
		return b.filter(func(t *library.Track) bool { return t.BPM == nil })
	})

	b.addFolder("", folderByKey, "By key (Camelot wheel)", nil, nil)
	for n := 1; n <= 12; n++ {
		for _, letter := range []string{"A", "B"} {
			k, _ := library.KeyFromCamelot(strconv.Itoa(n) + letter)
			b.addFolder(folderByKey, strconv.Itoa(800+int(k)), fmt.Sprintf("%d%s  %s", n, letter, keyName(k)), nil, func(b *backend) []library.TrackID {
				return b.filter(func(t *library.Track) bool { return t.Key == k })
			})
		}
	}
	b.addFolder("", folderWebGenres, "Web genres (loading...)", nil, nil)
	go b.tickClock(clock)
}

// filter returns the collection tracks matching keep (b.mu held).
func (b *backend) filter(keep func(*library.Track) bool) []library.TrackID {
	var out []library.TrackID
	for _, id := range b.collection {
		if keep(&b.entries[id].track) {
			out = append(out, id)
		}
	}
	return out
}

// liveRow creates a playable row whose title the server rewrites.
func (b *backend) liveRow(n int64, title, genre string) library.TrackID {
	e := b.synthEntry(genNumber(kindLive, n), title, "EAAS Playground", genre, 5, func() []byte { return toneWAV(660, 5) })
	e.artwork = cover("live"+strconv.FormatInt(n, 10), "LIVE")
	b.add(e, false)
	return e.track.ID
}

func (b *backend) tickClock(id library.TrackID) {
	for {
		b.updateClock()
		time.Sleep(20 * time.Second)
	}
}

// updateClock rewrites the clock row: time, loads so far and the last load.
func (b *backend) updateClock() {
	id := b.trackID(genNumber(kindLive, liveClock))
	b.mu.Lock()
	e := b.entries[id]
	if e == nil || e.track.Genre == "Message" {
		b.mu.Unlock()
		return
	}
	last := "nothing loaded yet"
	if l := b.entries[b.lastLoaded]; l != nil {
		last = "last load: " + l.track.Title
	}
	e.track.Title = fmt.Sprintf("%s - %d loads - %s", time.Now().Format("15:04:05"), len(b.history), last)
	b.mu.Unlock()
	b.notify(library.Change{Kind: library.TracksChanged, TrackIDs: []library.TrackID{id}})
	b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{folderLive}})
}

// say replaces the clock row's title with a message (empty resumes the clock).
func (b *backend) say(text string) {
	id := b.trackID(genNumber(kindLive, liveClock))
	b.mu.Lock()
	if e := b.entries[id]; e != nil {
		if text == "" {
			e.track.Genre = "Live"
		} else {
			e.track.Title, e.track.Genre = text, "Message"
		}
	}
	b.mu.Unlock()
	if text == "" {
		b.updateClock()
		return
	}
	b.notify(library.Change{Kind: library.TracksChanged, TrackIDs: []library.TrackID{id}})
	b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{folderLive}})
}
