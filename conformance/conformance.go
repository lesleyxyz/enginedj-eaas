// Package conformance records how an EAAS host answers a fixed set of
// requests and compares two recordings. Recording the same cases against
// Engine DJ and against this module's server, then comparing, shows every
// observable difference: gRPC status codes and messages, each streamed
// message (as canonical JSON), and HTTP status, headers and body digests.
package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	networktrustv1 "enginedj-eaas/gen/networktrust/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// Case is one request. Exactly one of Method (an EngineLibraryService or
// NetworkTrustService method name) or HTTPPath is set.
type Case struct {
	Name     string            `json:"name"`
	Method   string            `json:"method,omitempty"`
	Request  json.RawMessage   `json:"request,omitempty"` // protojson
	HTTPPath string            `json:"http_path,omitempty"`
	HTTPVerb string            `json:"http_method,omitempty"` // default GET
	Headers  map[string]string `json:"headers,omitempty"`
	// MaxMessages bounds server streams that never end (EventStream).
	MaxMessages int `json:"max_messages,omitempty"`
	// Timeout bounds the call; default 5 s (Engine OS's unary deadline).
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// Result is the observable outcome of a Case.
type Result struct {
	Name     string            `json:"name"`
	Code     string            `json:"code,omitempty"`    // gRPC status code name
	Message  string            `json:"message,omitempty"` // gRPC status message
	Messages []json.RawMessage `json:"messages,omitempty"`
	HTTP     *HTTPResult       `json:"http,omitempty"`
}

// HTTPResult captures an HTTP exchange.
type HTTPResult struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	BodyLength int               `json:"body_length"`
	BodySHA256 string            `json:"body_sha256"`
	BodyText   string            `json:"body_text,omitempty"` // short non-binary bodies
}

// recordedHeaders are compared; Date and connection bookkeeping vary per run.
var recordedHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Keep-Alive", "Connection"}

// Record runs cases against the host at grpcAddr ("ip:port") and httpBase
// ("http://ip:port").
func Record(ctx context.Context, grpcAddr, httpBase string, cases []Case) ([]Result, error) {
	conn, err := grpc.NewClient(grpcAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	httpClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	var out []Result
	for _, c := range cases {
		timeout := 5 * time.Second
		if c.TimeoutMS > 0 {
			timeout = time.Duration(c.TimeoutMS) * time.Millisecond
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		var r Result
		if c.HTTPPath != "" {
			r, err = recordHTTP(cctx, httpClient, httpBase, c)
		} else {
			r, err = recordRPC(cctx, conn, c)
		}
		cancel()
		if err != nil {
			// Transport failures are part of the observable behaviour
			// (e.g. a host that resets the connection); keep going.
			r = Result{Name: c.Name, Code: "CLIENT_ERROR", Message: err.Error()}
		}
		out = append(out, r)
	}
	return out, nil
}

func methodDescriptor(name string) (protoreflect.MethodDescriptor, string, error) {
	if m := enginelibraryv1.File_service_proto.Services().ByName("EngineLibraryService").Methods().ByName(protoreflect.Name(name)); m != nil {
		return m, "/enginelibrary.v1.EngineLibraryService/" + name, nil
	}
	if m := networktrustv1.File_network_trust_service_proto.Services().ByName("NetworkTrustService").Methods().ByName(protoreflect.Name(name)); m != nil {
		return m, "/networktrust.v1.NetworkTrustService/" + name, nil
	}
	return nil, "", fmt.Errorf("unknown method %q", name)
}

func newMessage(d protoreflect.MessageDescriptor) (proto.Message, error) {
	mt, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName())
	if err != nil {
		return nil, err
	}
	return mt.New().Interface(), nil
}

// canonical renders a message deterministically (proto field names, no
// whitespace variance) so recordings diff cleanly.
func canonical(m proto.Message) json.RawMessage {
	b, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	var v any
	json.Unmarshal(b, &v)
	out, _ := json.Marshal(v) // re-marshal: sorted keys, compact
	return out
}

func recordRPC(ctx context.Context, conn *grpc.ClientConn, c Case) (Result, error) {
	desc, path, err := methodDescriptor(c.Method)
	if err != nil {
		return Result{}, err
	}
	req, err := newMessage(desc.Input())
	if err != nil {
		return Result{}, err
	}
	if len(c.Request) > 0 {
		if err := protojson.Unmarshal(c.Request, req); err != nil {
			return Result{}, err
		}
	}
	r := Result{Name: c.Name}
	finish := func(err error) Result {
		st := status.Convert(err)
		if st.Code() != 0 {
			r.Code, r.Message = st.Code().String(), st.Message()
		} else {
			r.Code = "OK"
		}
		return r
	}
	if !desc.IsStreamingServer() {
		resp, _ := newMessage(desc.Output())
		err := conn.Invoke(ctx, path, req, resp)
		if err == nil {
			r.Messages = append(r.Messages, canonical(resp))
		}
		return finish(err), nil
	}
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, path)
	if err != nil {
		return finish(err), nil
	}
	if err := stream.SendMsg(req); err != nil {
		return finish(err), nil
	}
	stream.CloseSend()
	for {
		if c.MaxMessages > 0 && len(r.Messages) >= c.MaxMessages {
			return finish(nil), nil // stream left open on purpose (EventStream)
		}
		resp, _ := newMessage(desc.Output())
		err := stream.RecvMsg(resp)
		if errors.Is(err, io.EOF) {
			return finish(nil), nil
		}
		if err != nil {
			return finish(err), nil
		}
		r.Messages = append(r.Messages, canonical(resp))
	}
}

func recordHTTP(ctx context.Context, hc *http.Client, base string, c Case) (Result, error) {
	verb := c.HTTPVerb
	if verb == "" {
		verb = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, verb, base+c.HTTPPath, nil)
	if err != nil {
		return Result{}, err
	}
	// Keep percent-encoding exactly as written in the case.
	req.URL.RawPath = c.HTTPPath
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	sum := sha256.Sum256(body)
	h := &HTTPResult{Status: resp.StatusCode, Headers: map[string]string{}, BodyLength: len(body), BodySHA256: hex.EncodeToString(sum[:])}
	for _, name := range recordedHeaders {
		if v := resp.Header.Get(name); v != "" {
			h.Headers[name] = v
		}
	}
	if resp.Close {
		h.Headers["Connection"] = "close"
	}
	if len(body) <= 64 && !bytes.ContainsAny(body, "\x01\x02\x03\x04\x05\x06\x07\x08") {
		h.BodyText = string(body)
	}
	return Result{Name: c.Name, HTTP: h}, nil
}

// Difference describes one mismatch between two recordings.
type Difference struct {
	Case   string
	Detail string
}

func (d Difference) String() string { return d.Case + ": " + d.Detail }

// Compare reports every difference between want (the reference, e.g.
// Engine DJ) and got. Cases are matched by name.
func Compare(want, got []Result) []Difference {
	byName := map[string]Result{}
	for _, r := range got {
		byName[r.Name] = r
	}
	var diffs []Difference
	add := func(c, format string, args ...any) {
		diffs = append(diffs, Difference{Case: c, Detail: fmt.Sprintf(format, args...)})
	}
	for _, w := range want {
		g, ok := byName[w.Name]
		if !ok {
			add(w.Name, "missing from the second recording")
			continue
		}
		if w.Code != g.Code || w.Message != g.Message {
			add(w.Name, "status %s %q, got %s %q", w.Code, w.Message, g.Code, g.Message)
		}
		if len(w.Messages) != len(g.Messages) {
			add(w.Name, "%d messages, got %d", len(w.Messages), len(g.Messages))
		}
		for i := 0; i < min(len(w.Messages), len(g.Messages)); i++ {
			if !jsonEqual(w.Messages[i], g.Messages[i]) {
				add(w.Name, "message %d differs:\n  want %s\n  got  %s", i, clip(w.Messages[i]), clip(g.Messages[i]))
			}
		}
		if (w.HTTP == nil) != (g.HTTP == nil) {
			add(w.Name, "HTTP presence differs")
		} else if w.HTTP != nil {
			if w.HTTP.Status != g.HTTP.Status || w.HTTP.BodySHA256 != g.HTTP.BodySHA256 || w.HTTP.BodyLength != g.HTTP.BodyLength {
				add(w.Name, "HTTP %d len %d (%q), got %d len %d (%q)", w.HTTP.Status, w.HTTP.BodyLength, w.HTTP.BodyText, g.HTTP.Status, g.HTTP.BodyLength, g.HTTP.BodyText)
			}
			names := map[string]bool{}
			for k := range w.HTTP.Headers {
				names[k] = true
			}
			for k := range g.HTTP.Headers {
				names[k] = true
			}
			keys := make([]string, 0, len(names))
			for k := range names {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if w.HTTP.Headers[k] != g.HTTP.Headers[k] {
					add(w.Name, "header %s %q, got %q", k, w.HTTP.Headers[k], g.HTTP.Headers[k])
				}
			}
		}
	}
	return diffs
}

func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(a, b)
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return bytes.Equal(ja, jb)
}

func clip(m json.RawMessage) string {
	s := string(m)
	if len(s) > 400 {
		return s[:400] + "…" + fmt.Sprintf("(%d bytes)", len(s))
	}
	return strings.TrimSpace(s)
}
