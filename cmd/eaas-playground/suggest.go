package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"enginedj-eaas/library"
)

// The "Suggestions" folder has one sub-folder per recently loaded track
// ("After: <title>"), about one per deck. Its content comes from, in order:
//   1. a list an external program pushed (PUT /suggestions on the admin API),
//   2. an external program asked when the folder is opened (-suggest-url),
//   3. the built-in ranking (compatible key, tempo within 6%).
// External programs name tracks by id, file path or artist + title.

const suggestSlots = 4 // sub-folders: the last loads, roughly one per deck

// trackRef names a track the way an external program knows it.
type trackRef struct {
	ID     string `json:"id,omitempty"`     // "<number> <uuid>" as in /tracks
	Path   string `json:"path,omitempty"`   // file path (any slash style, case-insensitive)
	Artist string `json:"artist,omitempty"` // with Title: exact match, case-insensitive
	Title  string `json:"title,omitempty"`
}

// trackJSON is how tracks are shown to external programs.
type trackJSON struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Artist    string   `json:"artist,omitempty"`
	Album     string   `json:"album,omitempty"`
	Genre     string   `json:"genre,omitempty"`
	Label     string   `json:"label,omitempty"`
	BPM       *float64 `json:"bpm,omitempty"`
	Key       string   `json:"key,omitempty"`
	Year      int      `json:"year,omitempty"`
	Rating    int      `json:"rating,omitempty"`
	Length    int      `json:"length_seconds,omitempty"`
	Path      string   `json:"path,omitempty"` // file on disk (real tracks only)
	Generated bool     `json:"generated,omitempty"`
}

func (b *backend) trackJSON(t *library.Track) trackJSON {
	j := trackJSON{ID: t.ID.String(), Title: t.Title, Artist: t.Artist, Album: t.Album, Genre: t.Genre, Label: t.Label,
		BPM: t.BPM, Year: t.Year, Rating: t.Rating, Length: t.Length}
	if t.Key != library.NoKey {
		j.Key = t.Key.Camelot()
	}
	b.mu.RLock()
	if e := b.entries[t.ID]; e != nil && e.file != "" {
		j.Path = e.file
	} else {
		j.Generated = true
	}
	b.mu.RUnlock()
	return j
}

// slotIDs are the fixed sub-folders of "Suggestions", one per recent load,
// renamed "After: <track>" as loads happen (see TrackLoading for the refresh
// that keeps the player's list on screen filled).
var slotIDs = []string{"2001", "2002", "2003", "2004"}

var slotTitles = []string{"Latest load", "2nd latest load", "3rd latest load", "4th latest load"}

// addSuggestionSlots creates the fixed sub-folders: slot i suggests what to
// play after the i-th most recent load, shown as the folder's first row.
func (b *backend) addSuggestionSlots() {
	for i, id := range slotIDs {
		slot := i
		b.addFolder(folderSuggest, id, slotTitles[i], nil, nil).fetch = func(ctx context.Context) []library.TrackID {
			ref, ok := b.recentLoad(slot)
			if !ok {
				return []library.TrackID{b.trackID(genNumber(kindHelp, helpNothingLoaded))}
			}
			out := []library.TrackID{ref}
			for _, s := range b.suggestionsFor(ctx, ref) {
				if s != ref {
					out = append(out, s)
				}
			}
			return out
		}
	}
}

// renameSlots titles each slot after its track; it reports whether any
// title changed (b.mu held).
func (b *backend) renameSlots() bool {
	changed := false
	slot := 0
	for _, id := range b.history {
		if slot == len(slotIDs) {
			break
		}
		if placeholder(id) {
			continue
		}
		title := "After: track " + id.String()
		if e := b.entries[id]; e != nil {
			title = "After: " + label(&e.track)
		}
		if f := b.folders[slotIDs[slot]]; f != nil && f.title != title {
			f.title, changed = title, true
		}
		slot++
	}
	return changed
}

// recentLoad returns the i-th most recently loaded real track.
func (b *backend) recentLoad(i int) (library.TrackID, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, id := range b.history {
		if placeholder(id) {
			continue
		}
		if i == 0 {
			return id, true
		}
		i--
	}
	return library.TrackID{}, false
}

func label(t *library.Track) string {
	s := t.Title
	if t.Artist != "" {
		s += " - " + t.Artist
	}
	if r := []rune(s); len(r) > 60 {
		s = string(r[:59]) + "…"
	}
	return s
}

// suggestionsFor returns what to play after track id.
func (b *backend) suggestionsFor(ctx context.Context, id library.TrackID) []library.TrackID {
	b.mu.RLock()
	pushed, ok := b.pushed[id]
	url := b.suggestURL
	b.mu.RUnlock()
	switch {
	case ok:
		return pushed
	case url != "":
		ids, err := b.askSuggester(ctx, url, id)
		if err == nil {
			return ids
		}
		b.logger.Warn("suggestion program failed; using built-in ranking", "err", err)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.rankAfter(id)
}

// askSuggester POSTs {"track": ..., "recent": [...]} to the external
// program and expects {"tracks": [trackRef...]} within 3 seconds.
func (b *backend) askSuggester(ctx context.Context, url string, id library.TrackID) ([]library.TrackID, error) {
	t := b.lookup(id)
	if t == nil {
		return nil, fmt.Errorf("unknown track %v", id)
	}
	b.mu.RLock()
	recentIDs := append([]library.TrackID(nil), b.history[:min(suggestSlots, len(b.history))]...)
	b.mu.RUnlock()
	recent := []trackJSON{}
	for _, r := range recentIDs {
		if rt := b.lookup(r); rt != nil {
			recent = append(recent, b.trackJSON(rt))
		}
	}
	body, _ := json.Marshal(map[string]any{"track": b.trackJSON(t), "recent": recent})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("suggestion program answered %s", resp.Status)
	}
	var answer struct {
		Tracks []trackRef `json:"tracks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return nil, fmt.Errorf("suggestion program answer: %w", err)
	}
	ids, missing := b.resolveRefs(answer.Tracks)
	if len(missing) > 0 {
		b.logger.Info("suggestions not in the library", "count", len(missing))
	}
	return ids, nil
}

// pushSuggestions stores a list an external program sent for a track and
// refreshes its folder on the players.
func (b *backend) pushSuggestions(forRef trackRef, refs []trackRef) (int, []trackRef, error) {
	id, ok := b.resolveRef(forRef)
	if !ok {
		return 0, nil, fmt.Errorf("unknown track %+v", forRef)
	}
	ids, missing := b.resolveRefs(refs)
	b.mu.Lock()
	if refs == nil {
		delete(b.pushed, id)
	} else {
		b.pushed[id] = ids
	}
	b.mu.Unlock()
	b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: slotIDs})
	return len(ids), missing, nil
}

func (b *backend) resolveRefs(refs []trackRef) ([]library.TrackID, []trackRef) {
	var ids []library.TrackID
	var missing []trackRef
	for _, r := range refs {
		if id, ok := b.resolveRef(r); ok {
			ids = append(ids, id)
		} else {
			missing = append(missing, r)
		}
	}
	return ids, missing
}

// resolveRef finds a track by id, by file path or by artist and title.
func (b *backend) resolveRef(r trackRef) (library.TrackID, bool) {
	if r.ID != "" {
		if id, err := library.ParseTrackID(r.ID); err == nil && b.lookup(id) != nil {
			return id, true
		}
	}
	norm := func(p string) string { return strings.ToLower(filepath.ToSlash(strings.TrimSpace(p))) }
	b.mu.RLock()
	defer b.mu.RUnlock()
	if r.Path != "" {
		want := norm(r.Path)
		for id, e := range b.entries {
			if norm(e.file) == want || norm(e.track.Media.Path) == want {
				return id, true
			}
		}
	}
	if r.Title != "" {
		for _, id := range b.collection {
			t := &b.entries[id].track
			if strings.EqualFold(strings.TrimSpace(t.Title), strings.TrimSpace(r.Title)) &&
				(r.Artist == "" || strings.EqualFold(strings.TrimSpace(t.Artist), strings.TrimSpace(r.Artist))) {
				return id, true
			}
		}
	}
	return library.TrackID{}, false
}

// ---------------------------------------------------------------- /events

// publish sends an event to every /events subscriber (dropped for slow ones).
func (b *backend) publish(kind string, payload map[string]any) {
	payload["type"] = kind
	payload["time"] = time.Now().Format(time.RFC3339)
	line, _ := json.Marshal(payload)
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subs {
		select {
		case ch <- line:
		default:
		}
	}
}

// serveEvents streams events as Server-Sent Events.
func (b *backend) serveEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := make(chan []byte, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case line := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", line)
			flusher.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// placeholder reports help and live rows, which are not worth suggesting
// for even when the DJ loads one.
func placeholder(id library.TrackID) bool {
	kind := (id.Number - genBase) / kindStride
	return id.Number >= genBase && (kind == kindHelp || kind == kindLive)
}
