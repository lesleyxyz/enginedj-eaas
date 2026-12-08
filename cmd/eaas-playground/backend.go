package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"enginedj-eaas/library"
)

// backend is a library.Library made for experiments: a catalogue of dummy
// and real tracks, folders whose content is computed when browsed or pushed
// when something happens on the player, a search box that understands
// commands, and tracks generated on demand. It also implements
// library.Writer, library.Watcher, library.Searcher and library.LoadObserver.
type backend struct {
	mu         sync.RWMutex
	info       library.Info
	logger     *slog.Logger
	entries    map[library.TrackID]*entry
	collection []library.TrackID
	byPath     map[string]library.TrackID
	roots      []*folder
	folders    map[string]*folder
	watchers   map[chan library.Change]struct{}

	history    []library.TrackID // loaded onto a deck, newest first
	analysed   []library.TrackID // analysed by a player, newest first
	lastLoaded library.TrackID
	lastOpened string // folder a player opened last
	searchSeq  int
	generated  map[int64]string // generated genre tracks -> genre
	audio      audioCache

	// Suggestions (see suggest.go).
	pushed     map[library.TrackID][]library.TrackID // suggestions sent by an external program
	suggestURL string                                // external program asked when a folder opens
	subs       map[chan []byte]struct{}              // /events subscribers
}

type entry struct {
	track   library.Track
	file    string        // audio on disk, or
	synth   func() []byte // audio rendered on demand
	artwork []byte
	perf    *library.PerformanceData
}

// folder is a playlist node. Members are fixed (tracks) or computed when a
// player opens the folder: compute runs with the backend read-locked, fetch
// without the lock (it may take locks itself or call other programs).
type folder struct {
	id       string
	title    string
	children []*folder
	tracks   []library.TrackID
	compute  func(b *backend) []library.TrackID
	fetch    func(ctx context.Context) []library.TrackID
}

func newBackend(name, id string, logger *slog.Logger) *backend {
	return &backend{
		info:      library.Info{ID: id, Name: name},
		logger:    logger,
		entries:   map[library.TrackID]*entry{},
		byPath:    map[string]library.TrackID{},
		folders:   map[string]*folder{},
		watchers:  map[chan library.Change]struct{}{},
		generated: map[int64]string{},
		audio:     audioCache{max: 12},

		pushed: map[library.TrackID][]library.TrackID{},
		subs:   map[chan []byte]struct{}{},
	}
}

func (b *backend) trackID(n int64) library.TrackID {
	return library.TrackID{Number: n, Database: b.info.ID}
}

// add stores a track; inCollection puts it in the collection (Tracks).
func (b *backend) add(e *entry, inCollection bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries[e.track.ID] = e
	b.byPath[e.track.Media.Path] = e.track.ID
	if inCollection {
		b.collection = append(b.collection, e.track.ID)
	}
}

// addFolder appends a folder under parent ("" = root).
func (b *backend) addFolder(parent, id, title string, tracks []library.TrackID, compute func(*backend) []library.TrackID) *folder {
	b.mu.Lock()
	defer b.mu.Unlock()
	f := &folder{id: id, title: title, tracks: tracks, compute: compute}
	if p := b.folders[parent]; p != nil {
		p.children = append(p.children, f)
	} else {
		b.roots = append(b.roots, f)
	}
	b.folders[id] = f
	return f
}

// ---------------------------------------------------------------- library.Library

func (b *backend) Info(context.Context) (library.Info, error) { return b.info, nil }

func (b *backend) Playlists(context.Context) ([]*library.Playlist, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var build func([]*folder) []*library.Playlist
	build = func(fs []*folder) []*library.Playlist {
		out := make([]*library.Playlist, 0, len(fs))
		for _, f := range fs {
			out = append(out, &library.Playlist{ID: f.id, Title: f.title, Type: library.PlayList, Children: build(f.children)})
		}
		return out
	}
	return build(b.roots), nil
}

func (b *backend) Tracks(context.Context) ([]*library.Track, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]*library.Track, 0, len(b.collection))
	for _, id := range b.collection {
		t := b.entries[id].track
		out = append(out, &t)
	}
	return out, nil
}

// PlaylistTracks lists a folder's own tracks, then its sub-folders'. A
// player calls it when the DJ opens the folder, which is reported on
// /events ("open").
func (b *backend) PlaylistTracks(ctx context.Context, id string) ([]library.TrackID, error) {
	b.mu.RLock()
	f := b.folders[id]
	var nodes []*folder
	var walk func(*folder)
	walk = func(f *folder) {
		nodes = append(nodes, f)
		for _, c := range f.children {
			walk(c)
		}
	}
	if f != nil {
		walk(f)
	}
	b.mu.RUnlock()
	if f == nil {
		return nil, nil
	}
	b.mu.Lock()
	b.lastOpened = id
	b.mu.Unlock()
	b.publish("open", map[string]any{"folder": id, "title": f.title})
	var out []library.TrackID
	for _, n := range nodes {
		switch {
		case n.fetch != nil:
			out = append(out, n.fetch(ctx)...)
		case n.compute != nil:
			b.mu.RLock()
			out = append(out, n.compute(b)...)
			b.mu.RUnlock()
		default:
			b.mu.RLock()
			out = append(out, n.tracks...)
			b.mu.RUnlock()
		}
	}
	return out, nil
}

func (b *backend) SmartlistTracks(context.Context, string) ([]library.TrackID, error) {
	return nil, library.ErrNotFound
}

// Track also resolves generated tracks, which exist only once a player
// asks for them.
func (b *backend) Track(_ context.Context, id library.TrackID) (*library.Track, error) {
	b.mu.RLock()
	e := b.entries[id]
	b.mu.RUnlock()
	if e == nil {
		if id.Database != b.info.ID {
			return nil, library.ErrNotFound
		}
		if e = b.generate(id.Number); e == nil {
			return nil, library.ErrNotFound
		}
		b.mu.Lock()
		if old := b.entries[id]; old != nil {
			e = old
		} else {
			b.entries[id] = e
			b.byPath[e.track.Media.Path] = id
		}
		b.mu.Unlock()
	}
	t := e.track
	return &t, nil
}

// lookup returns a known or generated track (callers hold no lock).
func (b *backend) lookup(id library.TrackID) *library.Track {
	t, _ := b.Track(context.Background(), id)
	return t
}

func (b *backend) PerformanceData(_ context.Context, id library.TrackID) (*library.PerformanceData, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if e := b.entries[id]; e != nil && e.perf != nil {
		p := *e.perf
		return &p, nil
	}
	return nil, nil
}

func (b *backend) Artwork(_ context.Context, artworkID string) ([]byte, error) {
	id, err := library.ParseTrackID(artworkID)
	if err != nil {
		return nil, library.ErrNotFound
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if e := b.entries[id]; e != nil && len(e.artwork) > 0 {
		return e.artwork, nil
	}
	return nil, library.ErrNotFound
}

func (b *backend) OpenMedia(_ context.Context, path string) (library.MediaFile, error) {
	b.mu.RLock()
	id, ok := b.byPath[path]
	e := b.entries[id]
	b.mu.RUnlock()
	if !ok || e == nil {
		return nil, library.ErrForbidden
	}
	if e.file != "" {
		f, err := os.Open(e.file)
		if err != nil {
			return nil, library.ErrNotFound
		}
		info, err := f.Stat()
		if err != nil || info.Size() == 0 {
			f.Close()
			return nil, library.ErrNotFound
		}
		return &diskFile{File: f, info: info}, nil
	}
	data := b.audio.get(id, e.synth)
	return &memFile{Reader: bytes.NewReader(data)}, nil
}

type diskFile struct {
	*os.File
	info os.FileInfo
}

func (f *diskFile) Size() int64        { return f.info.Size() }
func (f *diskFile) ModTime() time.Time { return f.info.ModTime() }

type memFile struct{ *bytes.Reader }

func (memFile) Close() error       { return nil }
func (memFile) ModTime() time.Time { return time.Unix(1700000000, 0) }
func (f *memFile) Size() int64     { return f.Reader.Size() }

// audioCache keeps the most recently rendered tracks.
type audioCache struct {
	mu    sync.Mutex
	max   int
	order []library.TrackID
	data  map[library.TrackID][]byte
}

func (c *audioCache) get(id library.TrackID, render func() []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.data[id]; ok {
		return d
	}
	if c.data == nil {
		c.data = map[library.TrackID][]byte{}
	}
	d := render()
	c.data[id] = d
	c.order = append(c.order, id)
	if len(c.order) > c.max {
		delete(c.data, c.order[0])
		c.order = c.order[1:]
	}
	return d
}

// ---------------------------------------------------------------- library.Writer

// UpdateTrackAnalysis keeps what a player analysed and lists the track in
// the "Analysed by the player" folder.
func (b *backend) UpdateTrackAnalysis(_ context.Context, id library.TrackID, u library.AnalysisUpdate) error {
	b.mu.Lock()
	e := b.entries[id]
	if e == nil {
		b.mu.Unlock()
		return library.ErrNotFound
	}
	if u.BPM != nil && *u.BPM > 0 {
		v := *u.BPM
		e.track.BPM = &v
		if e.perf != nil {
			e.perf.BPM = &v
		}
	}
	if u.Key != nil {
		e.track.Key = *u.Key
	}
	b.analysed = prepend(b.analysed, id, 200)
	snapshot := e.track
	b.mu.Unlock()
	b.logger.Info("player analysis", "track", snapshot.Title, "bpm", fmtBPM(snapshot.BPM), "key", snapshot.Key.Camelot())
	b.publish("analysis", map[string]any{"track": b.trackJSON(&snapshot)})
	b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{folderAnalysed}})
	return nil
}

func (b *backend) UpdatePerformanceData(_ context.Context, id library.TrackID, u library.PerformanceUpdate) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e == nil {
		return library.ErrNotFound
	}
	if e.perf == nil {
		e.perf = &library.PerformanceData{BPM: e.track.BPM}
	}
	if len(u.BeatGrid) > 0 && len(u.OverviewWaveform) > 0 {
		e.perf.BeatGrid, e.perf.OverviewWaveform = u.BeatGrid, u.OverviewWaveform
	}
	if len(u.OverviewWaveformRGB) > 0 {
		e.perf.OverviewWaveformRGB = u.OverviewWaveformRGB
	}
	e.perf.QuickCues, e.perf.Loops, e.perf.ActiveOnLoadLoops = u.QuickCues, u.Loops, u.ActiveOnLoadLoops
	return nil
}

// ---------------------------------------------------------------- library.Watcher

func (b *backend) Watch(ctx context.Context) <-chan library.Change {
	ch := make(chan library.Change, 64)
	b.mu.Lock()
	b.watchers[ch] = struct{}{}
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.watchers, ch)
		b.mu.Unlock()
		close(ch)
	}()
	return ch
}

func (b *backend) notify(c library.Change) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.watchers {
		select {
		case ch <- c:
		default:
		}
	}
}

// ---------------------------------------------------------------- library.LoadObserver

// TrackLoading records what was loaded onto a deck and refreshes the
// folders that depend on it.
func (b *backend) TrackLoading(_ context.Context, id library.TrackID) {
	b.mu.Lock()
	b.history = prepend(b.history, id, 100)
	b.lastLoaded = id
	var snapshot library.Track
	if e := b.entries[id]; e != nil {
		snapshot = e.track
	}
	renamed := b.renameSlots()
	refresh := append([]string{folderHistory, folderMixNext}, slotIDs...)
	if b.lastOpened != "" {
		refresh = append(refresh, b.lastOpened)
	}
	b.mu.Unlock()
	b.logger.Info("deck load", "track", snapshot.Title, "id", id.String())
	b.publish("load", map[string]any{"track": b.trackJSON(&snapshot)})
	if renamed {
		// A renamed folder makes players rebuild their folder tree, after
		// which an SC LIVE 4 may leave the list on screen empty. Tell them
		// again, once the tree is reloaded, which lists changed (incl. the one
		// on screen) so they fetch it.
		b.notify(library.Change{Kind: library.HierarchyChanged})
		time.AfterFunc(700*time.Millisecond, func() {
			b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: refresh})
		})
	} else {
		b.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: refresh})
	}
	b.updateClock()
}

func prepend(list []library.TrackID, id library.TrackID, limit int) []library.TrackID {
	list = slices.DeleteFunc(list, func(x library.TrackID) bool { return x == id })
	list = append([]library.TrackID{id}, list...)
	return list[:min(len(list), limit)]
}
