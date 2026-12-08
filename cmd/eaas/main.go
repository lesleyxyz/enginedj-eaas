// Command eaas is a command-line EAAS client: discover library hosts, request
// trust, browse playlists and tracks, search, fetch track blobs, download
// audio, watch the event stream, or issue any RPC with a JSON request.
//
//	eaas discover [-wait 6s]
//	eaas ping      -host grpc://192.168.1.4:50010
//	eaas trust     -host ...
//	eaas playlists -host ... [-library ID]
//	eaas tracks    -host ... [-playlist ID] [-smart]
//	eaas search    -host ... -q QUERY
//	eaas filters   -host ... [-q QUERY]
//	eaas track     -host ... -id TRACK_ID
//	eaas download  -host ... -id TRACK_ID -o FILE
//	eaas events    -host ...
//	eaas call      -host ... -method GetLibrary -json '{}'
package main

import (
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"enginedj-eaas/client"
	"enginedj-eaas/discovery"
	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: eaas discover|ping|trust|playlists|tracks|search|filters|track|download|events|call [flags]")
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	host := fs.String("host", "", "library host: grpc://ip:port or ip:port")
	deviceID := fs.String("device-id", "", "this client's UUID (random if empty)")
	deviceName := fs.String("device-name", "eaas-cli", "name sent with trust requests")
	httpPort := fs.Int("http-port", client.DefaultHTTPPort, "host HTTP port")
	library := fs.String("library", "", "library id (Engine OS sends empty)")
	playlist := fs.String("playlist", "", "playlist id (empty = collection)")
	smart := fs.Bool("smart", false, "treat -playlist as a smart list")
	query := fs.String("q", "", "search query")
	trackID := fs.String("id", "", "track id")
	output := fs.String("o", "", "download destination")
	method := fs.String("method", "", "RPC name for 'call'")
	body := fs.String("json", "{}", "request JSON for 'call'")
	wait := fs.Duration("wait", 6*time.Second, "how long 'discover' listens")
	fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if cmd == "discover" {
		check(discover(ctx, *wait))
		return
	}
	if *host == "" {
		fail("-host is required")
	}
	if *deviceID == "" {
		*deviceID = randomUUID()
	}
	c, err := client.Dial(*host, client.Options{DeviceID: *deviceID, DeviceName: *deviceName, HTTPPort: *httpPort})
	check(err)
	defer c.Close()

	switch cmd {
	case "ping":
		check(c.Ping(ctx))
		fmt.Println("pong")
	case "trust":
		outcome, err := c.RequestTrust(ctx)
		check(err)
		fmt.Printf("%+v\n", outcome)
	case "playlists":
		lists, err := c.Playlists(ctx, *library)
		check(err)
		emit(&enginelibraryv1.GetLibraryResponse{Playlists: lists})
	case "tracks":
		req := client.CollectionRequest()
		if *playlist != "" {
			p := &enginelibraryv1.PlaylistMetadata{Id: *playlist, ListType: enginelibraryv1.ListType_LIST_TYPE_PLAY}
			if *smart {
				p.ListType = enginelibraryv1.ListType_LIST_TYPE_SMART
			}
			req = client.PlaylistRequest(p)
		}
		req.LibraryId = *library
		tracks, err := c.Tracks(ctx, req)
		check(err)
		emit(&enginelibraryv1.GetTracksResponse{Tracks: tracks})
	case "search":
		tracks, err := c.Search(ctx, &enginelibraryv1.SearchTracksRequest{LibraryId: *library, Query: query, PageSize: client.DefaultPageSize})
		check(err)
		emit(&enginelibraryv1.SearchTracksResponse{Tracks: tracks})
	case "filters":
		req := &enginelibraryv1.GetSearchFiltersRequest{LibraryId: *library}
		if *query != "" {
			req.Query = query
		}
		resp, err := c.Library.GetSearchFilters(ctx, req)
		check(err)
		emit(resp)
	case "track":
		resp, err := c.Track(ctx, *library, *trackID)
		check(err)
		emit(resp)
	case "download":
		resp, err := c.Track(ctx, *library, *trackID)
		check(err)
		blob := resp.GetBlob().GetUrl()
		if blob == nil {
			fail("track has no URL blob")
		}
		var w io.Writer = os.Stdout
		if *output != "" {
			f, err := os.Create(*output)
			check(err)
			defer f.Close()
			w = f
		}
		n, err := c.Download(ctx, blob.Url, w)
		check(err)
		fmt.Fprintf(os.Stderr, "downloaded %d bytes (announced %d) from %s\n", n, blob.FileSize, client.DownloadPath(blob.Url))
	case "events":
		events, errs, err := c.Events(ctx, *library)
		check(err)
		for e := range events {
			emit(e)
		}
		fmt.Fprintln(os.Stderr, "stream ended:", <-errs)
	case "call":
		check(call(ctx, c, *method, *body))
	default:
		fail("unknown command " + cmd)
	}
}

func discover(ctx context.Context, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	events, err := discovery.Discover(ctx, discovery.DiscovererConfig{IncludeSelf: true})
	if err != nil {
		return err
	}
	for e := range events {
		s := e.Source
		fmt.Printf("%-7s %-21s id=%x type=%d name=%q url=%s version=%q key=%q\n",
			e.Kind, s.From, s.ID, s.Type, s.Name, s.URL, s.Version, s.Key)
	}
	return nil
}

// call invokes any unary or server-streaming EngineLibraryService method by
// name with a protojson request.
func call(ctx context.Context, c *client.Client, method, body string) error {
	desc := enginelibraryv1.File_service_proto.Services().ByName("EngineLibraryService").Methods().ByName(protoreflect.Name(method))
	if desc == nil {
		return fmt.Errorf("unknown method %q", method)
	}
	req := newMessage(desc.Input())
	if err := protojson.Unmarshal([]byte(body), req); err != nil {
		return err
	}
	full := "/enginelibrary.v1.EngineLibraryService/" + method
	if desc.IsStreamingServer() {
		stream, err := c.Conn().NewStream(ctx, &grpcStreamDesc, full)
		if err != nil {
			return err
		}
		if err := stream.SendMsg(req); err != nil {
			return err
		}
		stream.CloseSend()
		for {
			resp := newMessage(desc.Output())
			if err := stream.RecvMsg(resp); err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			emit(resp)
		}
	}
	resp := newMessage(desc.Output())
	if err := c.Conn().Invoke(ctx, full, req, resp); err != nil {
		return err
	}
	emit(resp)
	return nil
}

func newMessage(d protoreflect.MessageDescriptor) proto.Message {
	mt, err := protoRegistry.FindMessageByName(d.FullName())
	check(err)
	return mt.New().Interface()
}

func emit(m proto.Message) {
	out, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(m)
	check(err)
	fmt.Println(string(out))
}

func randomUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func check(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "eaas:", strings.TrimSpace(msg))
	os.Exit(1)
}
