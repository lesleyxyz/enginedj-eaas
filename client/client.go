// Package client talks to an EAAS library host (Engine DJ, an Engine OS
// device sharing its library, or this module's server) the way an Engine OS
// player does: trust request, playlist tree, paged track lists, track blob
// lookup, HTTP download and the event stream.
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	networktrustv1 "enginedj-eaas/gen/networktrust/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Defaults observed from an SC LIVE 4.
const (
	DefaultHTTPPort    = 50020
	DefaultCallTimeout = 5 * time.Second // unary deadline Engine OS uses
	DefaultPageSize    = 25
	EngineOSUserAgent  = "EngineOS/1.0 DenonDJ"
)

// Options configure how the client identifies itself.
type Options struct {
	// DeviceID is this client's UUID string. Engine OS sends it both as
	// CreateTrustRequest.ed25519_pk and as EventStreamRequest.device_id.
	DeviceID   string
	DeviceName string
	// HTTPPort of the host's file server; 0 means DefaultHTTPPort.
	HTTPPort int
	// CallTimeout bounds unary calls; 0 means DefaultCallTimeout.
	CallTimeout time.Duration
	// HTTPUserAgent; empty means EngineOSUserAgent.
	HTTPUserAgent string
	// DialOptions are appended to the gRPC dial options.
	DialOptions []grpc.DialOption
}

// Client is a connection to one library host.
type Client struct {
	opts    Options
	conn    *grpc.ClientConn
	Library enginelibraryv1.EngineLibraryServiceClient
	Trust   networktrustv1.NetworkTrustServiceClient
	http    *http.Client
	httpURL string
}

// Dial connects to a host given its discovery URL ("grpc://host:port") or a
// plain "host:port".
func Dial(target string, opts Options) (*Client, error) {
	hostPort := strings.TrimPrefix(target, "grpc://")
	host, _, err := net.SplitHostPort(hostPort)
	if err != nil {
		return nil, fmt.Errorf("client: target %q: %w", target, err)
	}
	if opts.HTTPPort == 0 {
		opts.HTTPPort = DefaultHTTPPort
	}
	if opts.CallTimeout == 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.HTTPUserAgent == "" {
		opts.HTTPUserAgent = EngineOSUserAgent
	}
	dialOpts := append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts.DialOptions...)
	conn, err := grpc.NewClient(hostPort, dialOpts...)
	if err != nil {
		return nil, err
	}
	return &Client{
		opts:    opts,
		conn:    conn,
		Library: enginelibraryv1.NewEngineLibraryServiceClient(conn),
		Trust:   networktrustv1.NewNetworkTrustServiceClient(conn),
		// Engine OS sends only Accept and User-Agent; Go would add
		// Accept-Encoding: gzip unless compression is disabled.
		http:    &http.Client{Transport: &http.Transport{DisableCompression: true, Proxy: nil}},
		httpURL: "http://" + net.JoinHostPort(host, strconv.Itoa(opts.HTTPPort)),
	}, nil
}

// Close releases the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Conn exposes the gRPC connection for calls beyond the typed helpers.
func (c *Client) Conn() *grpc.ClientConn { return c.conn }

func (c *Client) unary(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.opts.CallTimeout)
}

// Ping performs the HTTP reachability check Engine OS starts with.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.get(ctx, "/ping")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("client: ping: %s", resp.Status)
	}
	return nil
}

// TrustOutcome is the decoded CreateTrust answer.
type TrustOutcome struct {
	Granted    bool
	Denied     bool
	BusyReason networktrustv1.CreateTrustBusyReason // set when the host is busy
}

// RequestTrust asks the host to trust this device. Engine DJ asks its user,
// so the call can take as long as ctx allows.
func (c *Client) RequestTrust(ctx context.Context) (TrustOutcome, error) {
	resp, err := c.Trust.CreateTrust(ctx, &networktrustv1.CreateTrustRequest{
		Ed25519Pk:  c.opts.DeviceID,
		DeviceName: c.opts.DeviceName,
	})
	if err != nil {
		return TrustOutcome{}, err
	}
	switch r := resp.Response.(type) {
	case *networktrustv1.CreateTrustResponse_Granted:
		return TrustOutcome{Granted: true}, nil
	case *networktrustv1.CreateTrustResponse_Denied:
		return TrustOutcome{Denied: true}, nil
	case *networktrustv1.CreateTrustResponse_Busy:
		return TrustOutcome{BusyReason: r.Busy.GetReason()}, nil
	default:
		return TrustOutcome{}, errors.New("client: empty CreateTrust response")
	}
}

// Playlists returns the playlist tree (GetLibrary). Engine OS sends an empty
// library id.
func (c *Client) Playlists(ctx context.Context, libraryID string) ([]*enginelibraryv1.PlaylistMetadata, error) {
	ctx, cancel := c.unary(ctx)
	defer cancel()
	resp, err := c.Library.GetLibrary(ctx, &enginelibraryv1.GetLibraryRequest{LibraryId: libraryID})
	if err != nil {
		return nil, err
	}
	return resp.Playlists, nil
}

// CollectionRequest is the request Engine OS sends for "all tracks".
func CollectionRequest() *enginelibraryv1.GetTracksRequest {
	return &enginelibraryv1.GetTracksRequest{
		PageSize: DefaultPageSize,
		Sort:     []*enginelibraryv1.Sort{{Field: enginelibraryv1.SortField_SORT_FIELD_DATE_ADDED, Direction: enginelibraryv1.SortDirection_SORT_DIRECTION_ASC}},
		ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY,
	}
}

// PlaylistRequest is the request Engine OS sends when opening a list: playlist
// order for play lists, date added for smart lists.
func PlaylistRequest(p *enginelibraryv1.PlaylistMetadata) *enginelibraryv1.GetTracksRequest {
	sort := enginelibraryv1.SortField_SORT_FIELD_ORDER_PLAYLIST
	if p.ListType == enginelibraryv1.ListType_LIST_TYPE_SMART {
		sort = enginelibraryv1.SortField_SORT_FIELD_DATE_ADDED
	}
	return &enginelibraryv1.GetTracksRequest{
		PlaylistId: p.Id,
		PageSize:   DefaultPageSize,
		Sort:       []*enginelibraryv1.Sort{{Field: sort, Direction: enginelibraryv1.SortDirection_SORT_DIRECTION_ASC}},
		ListType:   p.ListType,
	}
}

// Tracks runs GetTracks and collects every streamed message.
func (c *Client) Tracks(ctx context.Context, req *enginelibraryv1.GetTracksRequest) ([]*enginelibraryv1.ListTrack, error) {
	stream, err := c.Library.GetTracks(ctx, req)
	if err != nil {
		return nil, err
	}
	var out []*enginelibraryv1.ListTrack
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, msg.Tracks...)
	}
}

// Search runs SearchTracks and collects every streamed message.
func (c *Client) Search(ctx context.Context, req *enginelibraryv1.SearchTracksRequest) ([]*enginelibraryv1.ListTrack, error) {
	stream, err := c.Library.SearchTracks(ctx, req)
	if err != nil {
		return nil, err
	}
	var out []*enginelibraryv1.ListTrack
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, msg.Tracks...)
	}
}

// Track fetches the blob locator, performance data and metadata of a track.
func (c *Client) Track(ctx context.Context, libraryID, trackID string) (*enginelibraryv1.GetTrackResponse, error) {
	ctx, cancel := c.unary(ctx)
	defer cancel()
	return c.Library.GetTrack(ctx, &enginelibraryv1.GetTrackRequest{LibraryId: libraryID, TrackId: trackID})
}

// DownloadPath turns a TrackBlobUrl.url ("<C:\Music\a b.mp3>") into the
// request path Engine OS uses: /download/ + every byte outside the RFC 3986
// unreserved set percent-encoded (as QUrl::toPercentEncoding does).
func DownloadPath(blobURL string) string {
	var b strings.Builder
	b.WriteString("/download/")
	for i := 0; i < len(blobURL); i++ {
		ch := blobURL[i]
		if 'A' <= ch && ch <= 'Z' || 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || strings.IndexByte("-._~", ch) >= 0 {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// Download streams a track's audio into w.
func (c *Client) Download(ctx context.Context, blobURL string, w io.Writer) (int64, error) {
	resp, err := c.get(ctx, DownloadPath(blobURL))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("client: download %q: %s", blobURL, resp.Status)
	}
	return io.Copy(w, resp.Body)
}

func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.httpURL+path, nil)
	if err != nil {
		return nil, err
	}
	// Keep the escaped path byte-exact.
	req.URL.Opaque = ""
	req.URL.RawPath = path
	req.URL.Path, _ = url.PathUnescape(path)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", c.opts.HTTPUserAgent)
	return c.http.Do(req)
}

// Events subscribes to the host's EventStream and delivers each event until
// ctx ends or the stream fails; the error channel then receives the reason.
func (c *Client) Events(ctx context.Context, libraryID string) (<-chan *enginelibraryv1.Event, <-chan error, error) {
	stream, err := c.Library.EventStream(ctx, &enginelibraryv1.EventStreamRequest{LibraryId: libraryID, DeviceId: c.opts.DeviceID})
	if err != nil {
		return nil, nil, err
	}
	events := make(chan *enginelibraryv1.Event, 16)
	errs := make(chan error, 1)
	go func() {
		defer close(events)
		for {
			msg, err := stream.Recv()
			if err != nil {
				errs <- err
				return
			}
			for _, e := range msg.Event {
				select {
				case events <- e:
				case <-ctx.Done():
					errs <- ctx.Err()
					return
				}
			}
		}
	}()
	return events, errs, nil
}

// PutEvents sends events written by this device (cue edits, analysis).
func (c *Client) PutEvents(ctx context.Context, libraryID string, events ...*enginelibraryv1.Event) (uint64, error) {
	ctx, cancel := c.unary(ctx)
	defer cancel()
	for _, e := range events {
		if e.DeviceId == "" {
			e.DeviceId = c.opts.DeviceID
		}
	}
	resp, err := c.Library.PutEvents(ctx, &enginelibraryv1.PutEventsRequest{LibraryId: libraryID, Events: events})
	if err != nil {
		return 0, err
	}
	return resp.LatestEventProcessed, nil
}
