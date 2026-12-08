package server

import (
	"sync"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Statuses Engine DJ ends or refuses event streams with.
var (
	errDeviceIDEmpty      = status.Error(codes.Aborted, "Device id was empty")
	errDeviceIDRegistered = status.Error(codes.Aborted, "Device id was already registered")
	errServerShuttingDown = status.Error(codes.Aborted, "Server shutting down")
	errServerRestarting   = status.Error(codes.Aborted, "Server restarting")
)

// hub tracks open EventStreams by device id and fans events out to them.
type hub struct {
	mu        sync.Mutex
	streams   map[string]*subscriber
	replace   bool // Compat.ReplaceDuplicateDeviceStreams
	closedErr error
}

type subscriber struct {
	device  string
	mu      sync.Mutex
	pending [][]*enginelibraryv1.Event // one batch per broadcast
	wake    chan struct{}              // capacity 1: "there is something pending"
	done    chan error                 // receives the error that ends the stream
	once    sync.Once
}

func newHub(replace bool) *hub {
	return &hub{streams: map[string]*subscriber{}, replace: replace}
}

// stream-start pair: Engine DJ opens every stream with ONE message holding
// [playlist_hierarchy_changed {}, playlists_content_changed {}].
func resyncEvents() []*enginelibraryv1.Event {
	return []*enginelibraryv1.Event{
		{Data: &enginelibraryv1.Event_PlaylistHierarchyChanged{PlaylistHierarchyChanged: &enginelibraryv1.EventPlaylistHierarchyChanged{}}},
		{Data: &enginelibraryv1.Event_PlaylistsContentChanged{PlaylistsContentChanged: &enginelibraryv1.EventPlaylistsContentChanged{}}},
	}
}

// register adds a stream for device and queues the stream-start pair.
func (h *hub) register(device string) (*subscriber, error) {
	if device == "" {
		return nil, errDeviceIDEmpty
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closedErr != nil {
		return nil, h.closedErr
	}
	if old, ok := h.streams[device]; ok {
		if !h.replace {
			return nil, errDeviceIDRegistered
		}
		old.end(errDeviceIDRegistered)
	}
	s := &subscriber{device: device, wake: make(chan struct{}, 1), done: make(chan error, 1)}
	s.push(resyncEvents())
	h.streams[device] = s
	return s, nil
}

func (h *hub) unregister(s *subscriber) {
	h.mu.Lock()
	if h.streams[s.device] == s {
		delete(h.streams, s.device)
	}
	h.mu.Unlock()
}

// broadcast queues events for every stream except the one registered as
// exclude (the device whose PutEvents caused them; "" excludes nobody).
func (h *hub) broadcast(events []*enginelibraryv1.Event, exclude string) int {
	if len(events) == 0 {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for device, s := range h.streams {
		if exclude != "" && device == exclude {
			continue
		}
		s.push(events)
		n++
	}
	return n
}

// closeAll ends every stream with err and refuses new ones until reopen.
func (h *hub) closeAll(err error, refuseNew bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for device, s := range h.streams {
		s.end(err)
		delete(h.streams, device)
	}
	if refuseNew {
		h.closedErr = err
	}
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.streams)
}

func (s *subscriber) push(events []*enginelibraryv1.Event) {
	s.mu.Lock()
	s.pending = append(s.pending, events)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// take returns the next message to write. Engine DJ writes a broadcast at
// once when the stream is idle and coalesces whatever arrives while a write
// is in flight into the following message: after idle only the first batch
// goes out; after a write everything queued meanwhile is merged.
func (s *subscriber) take(afterIdle bool) []*enginelibraryv1.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	if afterIdle {
		first := s.pending[0]
		s.pending = s.pending[1:]
		return first
	}
	var merged []*enginelibraryv1.Event
	for _, batch := range s.pending {
		merged = append(merged, batch...)
	}
	s.pending = nil
	return merged
}

func (s *subscriber) end(err error) {
	s.once.Do(func() { s.done <- err })
}
