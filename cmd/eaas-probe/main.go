// Command eaas-probe is a protocol research tool. It answers EAAS discovery
// requests, serves a tiny synthetic library over the Engine DJ gRPC schema and
// the EAAS HTTP file server, and records every interaction (UDP datagrams,
// gRPC calls with metadata and payloads, HTTP requests) as JSON lines so the
// behaviour of real Engine OS clients can be observed.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var (
	flagName       = flag.String("name", "EAAS Probe", "host name announced in discovery replies")
	flagVersion    = flag.String("version", "5.1.0", "software version announced in discovery replies")
	flagToken      = flag.String("token", "", "16-byte token as 32 hex chars (random if empty)")
	flagGRPC       = flag.Int("grpc-port", 50010, "gRPC listen port")
	flagHTTP       = flag.Int("http-port", 50020, "HTTP listen port")
	flagDisc       = flag.Int("discovery-port", 11224, "UDP discovery port")
	flagAdvertIP   = flag.String("advertise", "", "IP to announce (default: local address routing to the requester)")
	flagLog        = flag.String("log", "eaas-probe.jsonl", "JSON-lines event log")
	flagDir        = flag.String("media", "probe-media", "directory for generated audio")
	flagTrailer    = flag.String("discovery-extra", "_", "trailing discovery string")
	flagGeneration = flag.Int("generation", 1, "bump to give tracks fresh ids/titles/paths (defeats client caches)")
)

type recorder struct {
	mu  sync.Mutex
	out *os.File
}

func (r *recorder) record(kind string, fields map[string]any) {
	fields["t"] = time.Now().Format(time.RFC3339Nano)
	fields["kind"] = kind
	line, _ := json.Marshal(fields)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.out.Write(append(line, '\n'))
	summary := fmt.Sprint(fields["method"], fields["path"], fields["from"])
	log.Printf("%-14s %s", kind, strings.TrimSpace(strings.ReplaceAll(summary, "<nil>", "")))
}

var rec *recorder

func main() {
	flag.Parse()
	out, err := os.OpenFile(*flagLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	rec = &recorder{out: out}

	token := make([]byte, 16)
	if *flagToken != "" {
		if token, err = hex.DecodeString(*flagToken); err != nil || len(token) != 16 {
			log.Fatalf("-token must be 32 hex characters")
		}
	} else {
		rand.Read(token)
	}

	lib, err := newProbeLibrary(*flagDir)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	go serveDiscovery(ctx, token)
	go serveHTTP(ctx, lib)
	go serveAdmin(lib)
	serveGRPC(ctx, lib)
}

// ---------------------------------------------------------------- discovery

func netString(b *bytes.Buffer, payload []byte) {
	binary.Write(b, binary.BigEndian, uint32(len(payload)))
	b.Write(payload)
}

func utf16be(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 2*len(units))
	for i, u := range units {
		binary.BigEndian.PutUint16(out[2*i:], u)
	}
	return out
}

func discoveryReply(token []byte, advertise string) []byte {
	var b bytes.Buffer
	b.WriteString("EAAS")
	b.Write([]byte{1, 1})
	b.Write(token)
	netString(&b, utf16be(*flagName))
	netString(&b, []byte(fmt.Sprintf("grpc://%s:%d", advertise, *flagGRPC)))
	netString(&b, utf16be(*flagVersion))
	b.WriteByte(1)
	netString(&b, utf16be(*flagTrailer))
	return b.Bytes()
}

func localAddressFor(remote *net.UDPAddr) string {
	if *flagAdvertIP != "" {
		return *flagAdvertIP
	}
	conn, err := net.DialUDP("udp4", nil, remote)
	if err != nil {
		return "127.0.0.1"
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

func serveDiscovery(ctx context.Context, token []byte) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: *flagDisc})
	if err != nil {
		log.Fatalf("discovery listen: %v", err)
	}
	go func() { <-ctx.Done(); conn.Close() }()
	buf := make([]byte, 2048)
	seen := map[string]bool{}
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		data := append([]byte(nil), buf[:n]...)
		key := from.String() + hex.EncodeToString(data)
		if !seen[key] { // requests repeat every 2 s; record each distinct one once
			seen[key] = true
			rec.record("udp-in", map[string]any{"from": from.String(), "hex": hex.EncodeToString(data)})
		}
		if n < 6 || string(data[:4]) != "EAAS" || data[5] != 0 {
			continue
		}
		reply := discoveryReply(token, localAddressFor(from))
		if _, err := conn.WriteToUDP(reply, from); err != nil {
			rec.record("udp-error", map[string]any{"from": from.String(), "error": err.Error()})
		} else if !seen["reply"+from.String()] {
			seen["reply"+from.String()] = true
			rec.record("udp-out", map[string]any{"to": from.String(), "hex": hex.EncodeToString(reply)})
		}
	}
}

// ---------------------------------------------------------------- gRPC

func describe(msg any) any {
	m, ok := msg.(proto.Message)
	if !ok {
		return fmt.Sprintf("%T", msg)
	}
	text, err := protojson.MarshalOptions{EmitUnpopulated: false}.Marshal(m)
	if err != nil {
		return err.Error()
	}
	if len(text) > 16384 {
		return fmt.Sprintf("%s...(%d bytes)", text[:16384], len(text))
	}
	return json.RawMessage(text)
}

func callContext(ctx context.Context) map[string]any {
	fields := map[string]any{}
	if p, ok := peer.FromContext(ctx); ok {
		fields["from"] = p.Addr.String()
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		fields["metadata"] = md
	}
	if deadline, ok := ctx.Deadline(); ok {
		fields["deadline_in_ms"] = time.Until(deadline).Milliseconds()
	}
	return fields
}

func unaryLogger(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	fields := callContext(ctx)
	fields["method"] = info.FullMethod
	fields["request"] = describe(req)
	resp, err := handler(ctx, req)
	if err != nil {
		fields["error"] = status.Convert(err).Proto()
	} else {
		fields["response"] = describe(resp)
	}
	rec.record("grpc-unary", fields)
	return resp, err
}

type loggedStream struct {
	grpc.ServerStream
	method string
	sent   int
}

func (s *loggedStream) RecvMsg(m any) error {
	err := s.ServerStream.RecvMsg(m)
	if err == nil {
		fields := callContext(s.Context())
		fields["method"] = s.method
		fields["request"] = describe(m)
		rec.record("grpc-stream-in", fields)
	}
	return err
}

func (s *loggedStream) SendMsg(m any) error {
	s.sent++
	rec.record("grpc-stream-out", map[string]any{"method": s.method, "n": s.sent, "response": describe(m)})
	return s.ServerStream.SendMsg(m)
}

func streamLogger(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	start := time.Now()
	err := handler(srv, &loggedStream{ServerStream: ss, method: info.FullMethod})
	fields := map[string]any{"method": info.FullMethod, "duration_ms": time.Since(start).Milliseconds()}
	if err != nil {
		fields["error"] = status.Convert(err).Proto()
	}
	rec.record("grpc-stream-end", fields)
	return err
}

// unknownService records calls to methods outside the Engine DJ schema with
// their raw payload, then reports UNIMPLEMENTED like a stock gRPC server.
func unknownService(_ any, stream grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(stream)
	fields := callContext(stream.Context())
	fields["method"] = method
	var frame rawFrame
	if err := stream.RecvMsg(&frame); err == nil {
		fields["raw_hex"] = hex.EncodeToString(frame)
	}
	rec.record("grpc-unknown", fields)
	return status.Errorf(codes.Unimplemented, "unknown method %s", method)
}

type rawFrame []byte

type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) {
	if f, ok := v.(*rawFrame); ok {
		return *f, nil
	}
	return proto.Marshal(v.(proto.Message))
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	if f, ok := v.(*rawFrame); ok {
		*f = append((*f)[:0], data...)
		return nil
	}
	return proto.Unmarshal(data, v.(proto.Message))
}

func (rawCodec) Name() string { return "proto" }

func serveGRPC(ctx context.Context, lib *probeLibrary) {
	listener, err := net.Listen("tcp4", fmt.Sprintf(":%d", *flagGRPC))
	if err != nil {
		log.Fatalf("grpc listen: %v", err)
	}
	server := grpc.NewServer(
		grpc.ForceServerCodec(rawCodec{}),
		grpc.UnknownServiceHandler(unknownService),
		grpc.ChainUnaryInterceptor(unaryLogger),
		grpc.ChainStreamInterceptor(streamLogger),
		grpc.MaxSendMsgSize(64<<20),
		grpc.MaxRecvMsgSize(64<<20),
		// Engine OS pings every ~2 s; Engine DJ sets grpc.http2.max_ping_strikes=0.
		// grpc-go's default policy (5 min) would answer GOAWAY too_many_pings.
		// MinTime 0 means "default" in grpc-go, hence 1ns.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: time.Nanosecond, PermitWithoutStream: true}),
	)
	registerProbeServices(server, lib)
	go func() { <-ctx.Done(); server.Stop() }()
	log.Printf("gRPC on :%d, HTTP on :%d, discovery on udp/%d", *flagGRPC, *flagHTTP, *flagDisc)
	if err := server.Serve(listener); err != nil {
		log.Print(err)
	}
}

// ---------------------------------------------------------------- HTTP

func serveHTTP(ctx context.Context, lib *probeLibrary) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fields := map[string]any{
			"from":    r.RemoteAddr,
			"method":  r.Method,
			"path":    r.URL.EscapedPath(),
			"raw_uri": r.RequestURI,
			"proto":   r.Proto,
			"headers": r.Header,
		}
		switch {
		case r.URL.Path == "/ping":
			fields["status"] = 200
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/download/"):
			track := lib.trackForDownload(strings.TrimPrefix(r.URL.Path, "/download/"))
			if track == nil {
				fields["status"] = 404
				w.WriteHeader(http.StatusNotFound)
				break
			}
			fields["serving"] = track.file
			f, err := os.Open(track.file)
			if err != nil {
				fields["status"] = 500
				w.WriteHeader(http.StatusInternalServerError)
				break
			}
			defer f.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, f)
			fields["status"] = "served"
		default:
			fields["status"] = 404
			w.WriteHeader(http.StatusNotFound)
		}
		rec.record("http", fields)
	})
	server := &http.Server{Addr: fmt.Sprintf(":%d", *flagHTTP), Handler: mux}
	go func() { <-ctx.Done(); server.Close() }()
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
}
