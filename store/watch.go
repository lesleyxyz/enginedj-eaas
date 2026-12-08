package store

import (
	"context"
	"sync"

	"enginedj-eaas/library"
)

// maxPending bounds the changes queued for a watcher that does not keep
// up; beyond it they collapse into a full refresh (see collapse).
const maxPending = 256

// watcher is one Watch subscription: an unbounded queue drained by its own
// goroutine, so notifying never blocks a writer.
type watcher struct {
	mu      sync.Mutex
	pending []library.Change
	wake    chan struct{} // capacity 1: "something is pending"
}

// Watch delivers the changes of every mutation except Writer updates (the
// server broadcasts those itself) until ctx ends or the store is closed;
// the channel is then closed.
func (s *Store) Watch(ctx context.Context) <-chan library.Change {
	out := make(chan library.Change)
	w := &watcher{wake: make(chan struct{}, 1)}
	s.watchMu.Lock()
	s.watchers[w] = struct{}{}
	s.watchMu.Unlock()
	go func() {
		defer close(out)
		defer func() {
			s.watchMu.Lock()
			delete(s.watchers, w)
			s.watchMu.Unlock()
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.closed:
				return
			case <-w.wake:
			}
			for c, ok := w.next(); ok; c, ok = w.next() {
				select {
				case out <- c:
				case <-ctx.Done():
					return
				case <-s.closed:
					return
				}
			}
		}
	}()
	return out
}

func (w *watcher) next() (library.Change, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		return library.Change{}, false
	}
	c := w.pending[0]
	w.pending = w.pending[1:]
	return c, true
}

func (w *watcher) push(changes []library.Change) {
	w.mu.Lock()
	w.pending = append(w.pending, changes...)
	if len(w.pending) > maxPending {
		w.pending = collapse(w.pending)
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// collapse replaces the changes queued for a watcher that fell behind with
// a full refresh (the tree and every list) that keeps the tracks whose
// metadata changed, as players may show those outside lists (on a deck).
func collapse(pending []library.Change) []library.Change {
	out := []library.Change{{Kind: library.HierarchyChanged}, {Kind: library.ContentChanged}}
	var tracks changeSet
	for _, c := range pending {
		if c.Kind == library.TracksChanged {
			tracks.track(c.TrackIDs...)
		}
	}
	if len(tracks.tracks) > 0 {
		out = append(out, library.Change{Kind: library.TracksChanged, TrackIDs: tracks.tracks})
	}
	return out
}

// notify queues changes for every watcher.
func (s *Store) notify(changes []library.Change) {
	if len(changes) == 0 {
		return
	}
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	for w := range s.watchers {
		w.push(changes)
	}
}

// changeSet collects what a mutation modified so that watchers hear about
// it once the transaction has committed.
type changeSet struct {
	hierarchy bool
	lists     []string
	listSeen  map[string]bool
	tracks    []library.TrackID
	trackSeen map[library.TrackID]bool
}

// list records changed list contents ("0" is the collection).
func (c *changeSet) list(ids ...string) {
	if c.listSeen == nil {
		c.listSeen = map[string]bool{}
	}
	for _, id := range ids {
		if !c.listSeen[id] {
			c.listSeen[id] = true
			c.lists = append(c.lists, id)
		}
	}
}

// track records changed track metadata.
func (c *changeSet) track(ids ...library.TrackID) {
	if c.trackSeen == nil {
		c.trackSeen = map[library.TrackID]bool{}
	}
	for _, id := range ids {
		if !c.trackSeen[id] {
			c.trackSeen[id] = true
			c.tracks = append(c.tracks, id)
		}
	}
}

// merge adds other's changes to c.
func (c *changeSet) merge(other *changeSet) {
	c.hierarchy = c.hierarchy || other.hierarchy
	c.list(other.lists...)
	c.track(other.tracks...)
}

// changes renders the set: hierarchy first, then contents, then tracks.
func (c *changeSet) changes() []library.Change {
	var out []library.Change
	if c.hierarchy {
		out = append(out, library.Change{Kind: library.HierarchyChanged})
	}
	if len(c.lists) > 0 {
		out = append(out, library.Change{Kind: library.ContentChanged, PlaylistIDs: c.lists})
	}
	if len(c.tracks) > 0 {
		out = append(out, library.Change{Kind: library.TracksChanged, TrackIDs: c.tracks})
	}
	return out
}

// publish notifies watchers of c and resets it.
func (s *Store) publish(c *changeSet) {
	s.notify(c.changes())
	*c = changeSet{}
}
