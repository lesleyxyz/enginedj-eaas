// Package memory is an in-memory library backend: build a library in code,
// serve it, mutate it, and have connected players resynchronised through the
// change notifications it emits.
package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"enginedj-eaas/library"
)

// Library is a thread-safe in-memory library.
type Library struct {
	mu        sync.RWMutex
	info      library.Info
	nextTrack int64
	nextList  int64
	tracks    map[library.TrackID]*entry
	order     []library.TrackID // collection order (insertion)
	roots     []*node
	lists     map[string]*node
	watchers  map[chan library.Change]struct{}
}

type entry struct {
	track   library.Track
	media   Media
	artwork []byte
	perf    *library.PerformanceData
}

type node struct {
	list     library.Playlist
	parent   *node
	children []*node
	tracks   []library.TrackID         // plain playlists
	match    func(*library.Track) bool // smartlists
}

// Media supplies a track's audio: a file on disk or bytes in memory.
type Media struct {
	File string // path on disk
	Data []byte // used when File is empty
}

// New creates an empty library. An empty id gets a random UUID.
func New(name, id string) *Library {
	if id == "" {
		id = newUUID()
	}
	return &Library{
		info:      library.Info{ID: id, Name: name},
		nextTrack: 1,
		nextList:  1,
		tracks:    map[library.TrackID]*entry{},
		lists:     map[string]*node{},
		watchers:  map[chan library.Change]struct{}{},
	}
}

// AddTrack adds a track and returns its id. The track's ID is assigned;
// Media.Path defaults to the file's absolute path (forward slashes) or a
// synthetic path for in-memory data, and Media.Size is filled in.
func (l *Library) AddTrack(t library.Track, media Media, artwork []byte, perf *library.PerformanceData) (library.TrackID, error) {
	size := int64(len(media.Data))
	if media.File != "" {
		info, err := os.Stat(media.File)
		if err != nil {
			return library.TrackID{}, err
		}
		size = info.Size()
	}
	l.mu.Lock()
	t.ID = library.TrackID{Number: l.nextTrack, Database: l.info.ID}
	l.nextTrack++
	if t.Media.Path == "" {
		t.Media.Path = announcedPath(media.File, t.ID, t.Filename)
	}
	t.Media.Size = size
	if t.DateAdded.IsZero() {
		t.DateAdded = time.Now()
	}
	if len(artwork) > 0 {
		t.ArtworkID = t.ID.String()
	}
	l.tracks[t.ID] = &entry{track: t, media: media, artwork: artwork, perf: perf}
	l.order = append(l.order, t.ID)
	id := t.ID
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{"0"}})
	return id, nil
}

// UpdateTrack replaces a track's metadata (ID, media and artwork handle are kept).
func (l *Library) UpdateTrack(id library.TrackID, edit func(*library.Track)) error {
	l.mu.Lock()
	e, ok := l.tracks[id]
	if !ok {
		l.mu.Unlock()
		return library.ErrNotFound
	}
	keep := e.track
	edit(&e.track)
	e.track.ID, e.track.Media, e.track.ArtworkID = keep.ID, keep.Media, keep.ArtworkID
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.TracksChanged, TrackIDs: []library.TrackID{id}})
	return nil
}

// RemoveTrack deletes a track from the collection and every playlist.
func (l *Library) RemoveTrack(id library.TrackID) error {
	l.mu.Lock()
	if _, ok := l.tracks[id]; !ok {
		l.mu.Unlock()
		return library.ErrNotFound
	}
	delete(l.tracks, id)
	l.order = slices.DeleteFunc(l.order, func(x library.TrackID) bool { return x == id })
	var touched []string
	for listID, n := range l.lists {
		before := len(n.tracks)
		n.tracks = slices.DeleteFunc(n.tracks, func(x library.TrackID) bool { return x == id })
		if len(n.tracks) != before {
			touched = append(touched, listID)
		}
	}
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: append(touched, "0")})
	return nil
}

// AddPlaylist creates a plain playlist under parentID ("" for the root).
func (l *Library) AddPlaylist(parentID, title string, tracks ...library.TrackID) (string, error) {
	l.mu.Lock()
	id := strconv.FormatInt(l.nextList, 10)
	l.nextList++
	n := &node{list: library.Playlist{ID: id, Title: title, Type: library.PlayList}, tracks: slices.Clone(tracks)}
	if err := l.attach(n, parentID); err != nil {
		l.mu.Unlock()
		return "", err
	}
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.HierarchyChanged})
	return id, nil
}

// AddSmartlist creates a smartlist whose members are the tracks match accepts.
func (l *Library) AddSmartlist(parentID, title string, match func(*library.Track) bool) (string, error) {
	l.mu.Lock()
	id := newUUID()
	n := &node{list: library.Playlist{ID: id, Title: title, Type: library.SmartList}, match: match}
	if err := l.attach(n, parentID); err != nil {
		l.mu.Unlock()
		return "", err
	}
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.HierarchyChanged})
	return id, nil
}

func (l *Library) attach(n *node, parentID string) error {
	if parentID == "" {
		l.roots = append(l.roots, n)
	} else {
		parent, ok := l.lists[parentID]
		if !ok || parent.list.Type != library.PlayList {
			return fmt.Errorf("memory: no playlist %q to nest under", parentID)
		}
		n.parent = parent
		parent.children = append(parent.children, n)
	}
	l.lists[n.list.ID] = n
	return nil
}

// SetPlaylistTracks replaces a plain playlist's members.
func (l *Library) SetPlaylistTracks(playlistID string, tracks ...library.TrackID) error {
	l.mu.Lock()
	n, ok := l.lists[playlistID]
	if !ok || n.list.Type != library.PlayList {
		l.mu.Unlock()
		return library.ErrNotFound
	}
	n.tracks = slices.Clone(tracks)
	l.mu.Unlock()
	l.notify(library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{playlistID}})
	return nil
}

// RenamePlaylist changes a playlist's or smartlist's title.
func (l *Library) RenamePlaylist(playlistID, title string) error {
	l.mu.Lock()
	n, ok := l.lists[playlistID]
	if ok {
		n.list.Title = title
	}
	l.mu.Unlock()
	if !ok {
		return library.ErrNotFound
	}
	l.notify(library.Change{Kind: library.HierarchyChanged})
	return nil
}

// ---------------------------------------------------------------- library.Library

func (l *Library) Info(context.Context) (library.Info, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.info, nil
}

func (l *Library) Playlists(context.Context) ([]*library.Playlist, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var build func([]*node) []*library.Playlist
	build = func(nodes []*node) []*library.Playlist {
		out := make([]*library.Playlist, 0, len(nodes))
		for _, n := range nodes {
			p := n.list
			p.Children = build(n.children)
			out = append(out, &p)
		}
		return out
	}
	return build(l.roots), nil
}

func (l *Library) Tracks(context.Context) ([]*library.Track, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]*library.Track, 0, len(l.order))
	for _, id := range l.order {
		t := l.tracks[id].track
		out = append(out, &t)
	}
	return out, nil
}

func (l *Library) PlaylistTracks(_ context.Context, playlistID string) ([]library.TrackID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	n, ok := l.lists[playlistID]
	if !ok || n.list.Type != library.PlayList {
		return nil, nil
	}
	var out []library.TrackID
	var walk func(*node)
	walk = func(n *node) {
		for _, id := range n.tracks {
			if _, exists := l.tracks[id]; exists {
				out = append(out, id)
			}
		}
		for _, c := range n.children {
			if c.list.Type == library.PlayList {
				walk(c)
			}
		}
	}
	walk(n)
	return out, nil
}

func (l *Library) SmartlistTracks(_ context.Context, smartlistID string) ([]library.TrackID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	n, ok := l.lists[smartlistID]
	if !ok || n.list.Type != library.SmartList {
		return nil, library.ErrNotFound
	}
	var out []library.TrackID
	for _, id := range l.order {
		t := l.tracks[id].track
		if n.match(&t) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (l *Library) Track(_ context.Context, id library.TrackID) (*library.Track, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	e, ok := l.tracks[id]
	if !ok {
		return nil, library.ErrNotFound
	}
	t := e.track
	return &t, nil
}

func (l *Library) PerformanceData(_ context.Context, id library.TrackID) (*library.PerformanceData, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	e, ok := l.tracks[id]
	if !ok {
		return nil, library.ErrNotFound
	}
	if e.perf == nil {
		return nil, nil
	}
	p := *e.perf
	return &p, nil
}

func (l *Library) Artwork(_ context.Context, artworkID string) ([]byte, error) {
	id, err := library.ParseTrackID(artworkID)
	if err != nil {
		return nil, library.ErrNotFound
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	e, ok := l.tracks[id]
	if !ok || len(e.artwork) == 0 {
		return nil, library.ErrNotFound
	}
	return e.artwork, nil
}

func (l *Library) OpenMedia(_ context.Context, path string) (library.MediaFile, error) {
	l.mu.RLock()
	var found *entry
	for _, e := range l.tracks {
		if e.track.Media.Path == path {
			found = e
			break
		}
	}
	l.mu.RUnlock()
	if found == nil {
		return nil, library.ErrForbidden
	}
	if found.media.File == "" {
		if len(found.media.Data) == 0 {
			return nil, library.ErrNotFound
		}
		return &memoryFile{Reader: bytes.NewReader(found.media.Data)}, nil
	}
	f, err := os.Open(found.media.File)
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

// ---------------------------------------------------------------- library.Writer

func (l *Library) UpdateTrackAnalysis(_ context.Context, id library.TrackID, u library.AnalysisUpdate) error {
	l.mu.Lock()
	e, ok := l.tracks[id]
	if ok {
		if u.BPM != nil && *u.BPM > 0 {
			bpm := *u.BPM
			e.track.BPM = &bpm
			if e.perf != nil {
				e.perf.BPM = &bpm
			}
		}
		if u.Key != nil {
			e.track.Key = *u.Key
		}
	}
	l.mu.Unlock()
	if !ok {
		return library.ErrNotFound
	}
	return nil
}

func (l *Library) UpdatePerformanceData(_ context.Context, id library.TrackID, u library.PerformanceUpdate) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.tracks[id]
	if !ok {
		return library.ErrNotFound
	}
	if e.perf == nil {
		e.perf = &library.PerformanceData{}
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

func (l *Library) Watch(ctx context.Context) <-chan library.Change {
	ch := make(chan library.Change, 64)
	l.mu.Lock()
	l.watchers[ch] = struct{}{}
	l.mu.Unlock()
	go func() {
		<-ctx.Done()
		l.mu.Lock()
		delete(l.watchers, ch)
		l.mu.Unlock()
		close(ch)
	}()
	return ch
}

func (l *Library) notify(c library.Change) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for ch := range l.watchers {
		select {
		case ch <- c:
		default: // a stalled watcher misses changes rather than blocking edits
		}
	}
}

// ---------------------------------------------------------------- helpers

type memoryFile struct{ *bytes.Reader }

func (f *memoryFile) Close() error       { return nil }
func (f *memoryFile) ModTime() time.Time { return time.Time{} }
func (f *memoryFile) Size() int64        { return f.Reader.Size() }

type diskFile struct {
	*os.File
	info os.FileInfo
}

func (f *diskFile) Size() int64        { return f.info.Size() }
func (f *diskFile) ModTime() time.Time { return f.info.ModTime() }

var _ io.ReadSeekCloser = (*diskFile)(nil)

// announcedPath builds the path players will request back: the absolute
// file path with forward slashes (as Engine DJ announces it), or a stable
// synthetic path for in-memory media.
func announcedPath(file string, id library.TrackID, filename string) string {
	if file != "" {
		if abs, err := absolute(file); err == nil {
			return abs
		}
		return file
	}
	if filename == "" {
		filename = "track.bin"
	}
	return fmt.Sprintf("memory:/%d/%s", id.Number, filename)
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var (
	_ library.Library = (*Library)(nil)
	_ library.Writer  = (*Library)(nil)
	_ library.Watcher = (*Library)(nil)
)
