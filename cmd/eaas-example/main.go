// Command eaas-example is the smallest useful custom backend: it serves the
// audio files of one folder to Engine OS players, answers searches itself and
// keeps a "Recently loaded" folder up to date. See docs/BACKEND-GUIDE.md.
//
//	eaas-example -dir C:/Music -name "My Backend"
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"enginedj-eaas/library"
	"enginedj-eaas/server"
)

// libraryID must stay the same across restarts: it is part of every track id
// players remember (generate your own UUID once).
const libraryID = "0b1e5eaa-0000-4000-8000-00000000e0a1"

const recentFolder = "1" // playlist ids are decimal strings

type backend struct {
	tracks  []*library.Track // the collection
	byID    map[library.TrackID]*library.Track
	files   map[string]string // announced path -> file on disk
	mu      sync.Mutex
	recent  []library.TrackID   // loaded on a deck, newest first
	changes chan library.Change // feeds Watch
}

func main() {
	dir := flag.String("dir", ".", "music folder")
	name := flag.String("name", "EAAS Example", "library name shown on players")
	flag.Parse()

	b := &backend{byID: map[library.TrackID]*library.Track{}, files: map[string]string{}, changes: make(chan library.Change, 16)}
	n := int64(1)
	filepath.WalkDir(*dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".mp3") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		path := filepath.ToSlash(p) // what players see and send back
		t := &library.Track{
			ID:        library.TrackID{Number: n, Database: libraryID},
			Title:     strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())),
			Filename:  d.Name(),
			Key:       library.NoKey, // let the player analyse it
			DateAdded: info.ModTime(),
			Media:     library.Media{Path: path, Size: info.Size()},
		}
		b.tracks, b.byID[t.ID], b.files[path] = append(b.tracks, t), t, p
		n++
		return nil
	})
	log.Printf("%d tracks", len(b.tracks))

	srv, err := server.New(server.Config{
		Library: b,
		Name:    *name,
		Compat:  server.Compat{FixPlayerFilters: true, BlankUnknownKey: true},
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	log.Fatal(srv.Serve(ctx))
}

// ---- library.Library: the required part ----

func (b *backend) Info(context.Context) (library.Info, error) {
	return library.Info{ID: libraryID}, nil
}

func (b *backend) Playlists(context.Context) ([]*library.Playlist, error) {
	return []*library.Playlist{{ID: recentFolder, Title: "Recently loaded", Type: library.PlayList}}, nil
}

func (b *backend) Tracks(context.Context) ([]*library.Track, error) { return b.tracks, nil }

func (b *backend) PlaylistTracks(_ context.Context, id string) ([]library.TrackID, error) {
	if id != recentFolder {
		return nil, nil // unknown playlist: empty, not an error
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.recent), nil
}

func (b *backend) SmartlistTracks(context.Context, string) ([]library.TrackID, error) {
	return nil, library.ErrNotFound
}

func (b *backend) Track(_ context.Context, id library.TrackID) (*library.Track, error) {
	if t := b.byID[id]; t != nil {
		return t, nil
	}
	return nil, library.ErrNotFound
}

func (b *backend) PerformanceData(context.Context, library.TrackID) (*library.PerformanceData, error) {
	return nil, nil // no beat grid or waveform: the player analyses the track
}

func (b *backend) Artwork(context.Context, string) ([]byte, error) { return nil, library.ErrNotFound }

func (b *backend) OpenMedia(_ context.Context, path string) (library.MediaFile, error) {
	file, ok := b.files[path]
	if !ok {
		return nil, library.ErrForbidden // never serve anything else
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, library.ErrNotFound
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, library.ErrNotFound
	}
	return &mediaFile{File: f, info: info}, nil
}

type mediaFile struct {
	*os.File
	info os.FileInfo
}

func (m *mediaFile) Size() int64        { return m.info.Size() }
func (m *mediaFile) ModTime() time.Time { return m.info.ModTime() }

// ---- optional capabilities ----

// SearchTracks (library.Searcher) gets exactly what the DJ typed, on every
// keystroke. Here: every word must appear in the title; a number is a
// minimum "track number" just to show that the text is yours to interpret.
func (b *backend) SearchTracks(_ context.Context, q library.SearchQuery) ([]*library.Track, error) {
	var out []*library.Track
	for _, t := range b.tracks {
		ok := true
		for _, w := range strings.Fields(strings.ToLower(q.Text)) {
			if n, err := strconv.ParseInt(w, 10, 64); err == nil {
				ok = ok && t.ID.Number >= n
			} else {
				ok = ok && strings.Contains(strings.ToLower(t.Title), w)
			}
		}
		if ok {
			out = append(out, t)
		}
	}
	return out, nil
}

// TrackLoading (library.LoadObserver) runs when a deck loads a track.
func (b *backend) TrackLoading(_ context.Context, id library.TrackID) {
	b.mu.Lock()
	b.recent = append([]library.TrackID{id}, slices.DeleteFunc(b.recent, func(x library.TrackID) bool { return x == id })...)
	b.mu.Unlock()
	// A content change (not a hierarchy change) makes the player re-fetch
	// the folder if it is on screen.
	select {
	case b.changes <- library.Change{Kind: library.ContentChanged, PlaylistIDs: []string{recentFolder}}:
	default:
	}
}

// Watch (library.Watcher) is how the backend pushes changes to players.
func (b *backend) Watch(ctx context.Context) <-chan library.Change {
	out := make(chan library.Change)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-b.changes:
				out <- c
			}
		}
	}()
	return out
}
