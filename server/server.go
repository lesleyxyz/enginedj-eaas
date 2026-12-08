package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"enginedj-eaas/discovery"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	"enginedj-eaas/library"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

// Server is an EAAS library host.
type Server struct {
	cfg  Config
	hub  *hub
	grpc *grpc.Server
	http *http.Server

	mu        sync.Mutex
	grpcAddr  net.Addr
	httpAddr  net.Addr
	listening chan struct{}
}

// New validates cfg and prepares a server; call Serve to run it.
func New(cfg Config) (*Server, error) {
	if cfg.Library == nil {
		return nil, errors.New("server: Config.Library is required")
	}
	c := cfg.withDefaults()
	s := &Server{cfg: c, hub: newHub(c.Compat.ReplaceDuplicateDeviceStreams), listening: make(chan struct{})}
	s.grpc = grpc.NewServer(
		// Engine OS pings every 2 s even without calls; Engine DJ disables ping
		// policing (grpc.http2.max_ping_strikes=0). grpc-go treats MinTime 0 as
		// its 5 minute default, so use the smallest positive value.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: time.Nanosecond, PermitWithoutStream: true}),
		grpc.MaxSendMsgSize(math.MaxInt32),
		// gRPC C++ 1.60 server settings Engine DJ advertises.
		grpc.InitialWindowSize(4<<20),
		grpc.InitialConnWindowSize(4<<20),
		grpc.MaxHeaderListSize(16384),
		// Unknown services and methods: UNIMPLEMENTED with an empty message.
		grpc.UnknownServiceHandler(func(any, grpc.ServerStream) error { return errUnimplemented }),
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			began := time.Now()
			ctx = library.WithCaller(ctx, library.Caller{Peer: peerAddress(ctx), Method: methodName(info.FullMethod)})
			resp, err := handler(ctx, req)
			c.Logger.Debug("rpc", "method", info.FullMethod, "peer", peerAddress(ctx), "code", status.Code(err), "err", status.Convert(err).Message(), "took", time.Since(began))
			return resp, err
		}),
		grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			began := time.Now()
			c.Logger.Debug("stream open", "method", info.FullMethod, "peer", peerAddress(ss.Context()))
			ctx := library.WithCaller(ss.Context(), library.Caller{Peer: peerAddress(ss.Context()), Method: methodName(info.FullMethod)})
			err := handler(srv, &callerStream{ServerStream: ss, ctx: ctx})
			c.Logger.Debug("stream end", "method", info.FullMethod, "peer", peerAddress(ss.Context()), "code", status.Code(err), "err", status.Convert(err).Message(), "took", time.Since(began))
			return err
		}),
	)
	enginelibraryv1.RegisterEngineLibraryServiceServer(s.grpc, &libraryService{srv: s})
	registerTrust(s.grpc, c.Trust)
	s.http = newHTTPServer(c.Library)
	return s, nil
}

// Serve listens on 0.0.0.0 (gRPC and HTTP), starts the discovery beacon once
// both are up, and runs until ctx ends. Open event streams then end with
// ABORTED "Server shutting down".
func (s *Server) Serve(ctx context.Context) error {
	grpcLn, err := net.Listen("tcp4", fmt.Sprintf(":%d", s.cfg.GRPCPort))
	if err != nil {
		return fmt.Errorf("server: grpc listen: %w", err)
	}
	httpLn, err := net.Listen("tcp4", fmt.Sprintf(":%d", s.cfg.HTTPPort))
	if err != nil {
		grpcLn.Close()
		return fmt.Errorf("server: http listen: %w", err)
	}
	return s.ServeListeners(ctx, grpcLn, httpLn)
}

// ServeListeners is Serve on caller-provided listeners (tests, custom binds).
// The beacon announces the gRPC listener's port.
func (s *Server) ServeListeners(ctx context.Context, grpcLn, httpLn net.Listener) error {
	s.mu.Lock()
	s.grpcAddr, s.httpAddr = grpcLn.Addr(), httpLn.Addr()
	s.mu.Unlock()

	errs := make(chan error, 2)
	go func() { errs <- s.grpc.Serve(grpcLn) }()
	go func() {
		if err := s.http.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
			return
		}
		errs <- nil
	}()

	if s.cfg.DiscoveryPort >= 0 {
		beacon, err := s.startBeacon(ctx, grpcLn.Addr().(*net.TCPAddr).Port)
		if err != nil {
			s.cfg.Logger.Warn("discovery beacon unavailable", "err", err)
		} else {
			defer beacon.Close()
		}
	}
	if w, ok := s.cfg.Library.(library.Watcher); ok {
		go s.forwardChanges(ctx, w)
	}
	close(s.listening)
	s.cfg.Logger.Info("EAAS server running", "grpc", grpcLn.Addr(), "http", httpLn.Addr(), "name", s.cfg.Name)

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errs:
	}
	s.shutdown()
	return serveErr
}

// Ready is closed once the listeners accept connections.
func (s *Server) Ready() <-chan struct{} { return s.listening }

// Addrs returns the gRPC and HTTP listener addresses (after Ready).
func (s *Server) Addrs() (grpcAddr, httpAddr net.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grpcAddr, s.httpAddr
}

func (s *Server) shutdown() {
	s.hub.closeAll(errServerShuttingDown, true)
	done := make(chan struct{})
	go func() { s.grpc.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second): // Engine DJ: Shutdown(now + 2 s)
		s.grpc.Stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.http.Shutdown(shutdownCtx)
}

func (s *Server) startBeacon(ctx context.Context, grpcPort int) (*discovery.Beacon, error) {
	networks := s.cfg.Networks
	if networks == nil {
		networks = discovery.CachedInterfacePrefixes(5 * time.Second)
	}
	return discovery.ListenBeacon(ctx, discovery.BeaconConfig{
		Port:               s.cfg.DiscoveryPort,
		Networks:           networks,
		AnswerOwnAddresses: s.cfg.AnswerOwnAddresses,
		Announce: func(local netip.Addr) []discovery.Announcement {
			return []discovery.Announcement{{
				ID:      s.cfg.ID,
				Name:    s.cfg.Name,
				URL:     fmt.Sprintf("grpc://%s:%d", local, grpcPort),
				Version: s.cfg.Version,
				Type:    discovery.SourceLibrary,
				Key:     discovery.LibraryKey,
			}}
		},
		OnError: func(err error) { s.cfg.Logger.Debug("discovery", "err", err) },
	})
}

// ---------------------------------------------------------------- change push

// Resync makes every connected player reload its playlist tree and the list
// it shows: the hierarchy/content pair Engine DJ opens each stream with.
func (s *Server) Resync() int { return s.hub.broadcast(resyncEvents(), "") }

// Publish pushes a library change to connected players. Backends that
// implement library.Watcher are forwarded automatically.
func (s *Server) Publish(ctx context.Context, c library.Change) int {
	switch c.Kind {
	case library.HierarchyChanged:
		return s.hub.broadcast([]*enginelibraryv1.Event{{Data: &enginelibraryv1.Event_PlaylistHierarchyChanged{
			PlaylistHierarchyChanged: &enginelibraryv1.EventPlaylistHierarchyChanged{}}}}, "")
	case library.ContentChanged:
		return s.hub.broadcast([]*enginelibraryv1.Event{{Data: &enginelibraryv1.Event_PlaylistsContentChanged{
			PlaylistsContentChanged: &enginelibraryv1.EventPlaylistsContentChanged{PlaylistId: dedupe(c.PlaylistIDs)}}}}, "")
	case library.TracksChanged:
		return s.hub.broadcast(s.trackEvents(ctx, c.TrackIDs), c.Origin)
	case library.PerformanceDataChanged:
		return s.hub.broadcast(s.performanceEvents(ctx, c.TrackIDs), c.Origin)
	}
	return 0
}

// Connected returns the number of open event streams.
func (s *Server) Connected() int { return s.hub.count() }

func (s *Server) forwardChanges(ctx context.Context, w library.Watcher) {
	for c := range w.Watch(ctx) {
		s.Publish(ctx, c)
	}
}

// trackEvents renders one track_metadata_changed Event per track carrying
// the full current record.
func (s *Server) trackEvents(ctx context.Context, ids []library.TrackID) []*enginelibraryv1.Event {
	var out []*enginelibraryv1.Event
	for _, id := range ids {
		t, err := s.cfg.Library.Track(ctx, id)
		if err != nil {
			continue
		}
		out = append(out, &enginelibraryv1.Event{Data: &enginelibraryv1.Event_TrackMetadataChanged{
			TrackMetadataChanged: &enginelibraryv1.EventTrackMetadataChanged{TrackMetadata: []*enginelibraryv1.TrackMetadata{trackMetadata(t, s.cfg.Compat)}}}})
	}
	return out
}

// performanceEvents renders one track_performance_data_changed Event per
// track; unlike GetTrack, events carry the track id in the record.
func (s *Server) performanceEvents(ctx context.Context, ids []library.TrackID) []*enginelibraryv1.Event {
	var out []*enginelibraryv1.Event
	for _, id := range ids {
		p, err := s.cfg.Library.PerformanceData(ctx, id)
		if err != nil {
			continue
		}
		pd := performanceData(p)
		pd.Id = id.String()
		out = append(out, &enginelibraryv1.Event{Data: &enginelibraryv1.Event_TrackPerformanceDataChanged{
			TrackPerformanceDataChanged: &enginelibraryv1.EventTrackPerformanceDataChanged{TrackPerformanceData: []*enginelibraryv1.TrackPerformanceData{pd}}}})
	}
	return out
}

func dedupe(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// callerStream gives a server stream the context carrying library.Caller.
type callerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *callerStream) Context() context.Context { return s.ctx }

// methodName returns the method part of "/package.Service/Method".
func methodName(fullMethod string) string {
	if i := strings.LastIndexByte(fullMethod, '/'); i >= 0 {
		return fullMethod[i+1:]
	}
	return fullMethod
}
