package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"enginedj-eaas/library"
)

// Engine DJ's file server is cpp-httplib: one connection serves at most five
// requests and idles out after five seconds, errors carry a small text/html
// body, and there is no Date header. This handler reproduces that.
const (
	keepAliveRequests = 5
	keepAliveTimeout  = 5 * time.Second
)

type connCounterKey struct{}

func newHTTPServer(lib library.Library) *http.Server {
	return &http.Server{
		Handler:     &fileServer{lib: lib},
		IdleTimeout: keepAliveTimeout,
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, connCounterKey{}, new(atomic.Int32))
		},
		ReadHeaderTimeout: 10 * time.Second,
	}
}

type fileServer struct {
	lib library.Library
}

func (f *fileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h["Date"] = nil // suppress Go's Date header
	if counter, ok := r.Context().Value(connCounterKey{}).(*atomic.Int32); ok && counter.Add(1) >= keepAliveRequests || r.Close {
		h.Set("Connection", "close")
	} else {
		h.Set("Keep-Alive", fmt.Sprintf("timeout=%d, max=%d", int(keepAliveTimeout/time.Second), keepAliveRequests))
	}
	if r.Method == http.MethodHead {
		h.Set("Accept-Ranges", "bytes") // cpp-httplib adds it to every HEAD answer
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		errorStatus(w, r, http.StatusNotFound)
		return
	}
	switch {
	case r.URL.Path == "/ping":
		h.Set("Content-Type", "text/html")
		h.Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
	case strings.HasPrefix(r.URL.Path, "/download/<") && strings.HasSuffix(r.URL.Path, ">"):
		f.download(w, r, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/download/<"), ">"))
	default:
		errorStatus(w, r, http.StatusNotFound)
	}
}

func (f *fileServer) download(w http.ResponseWriter, r *http.Request, path string) {
	ctx := library.WithCaller(r.Context(), library.Caller{Peer: r.RemoteAddr, Method: "HTTP"})
	media, err := f.lib.OpenMedia(ctx, path)
	switch {
	case errors.Is(err, library.ErrForbidden):
		errorStatus(w, r, http.StatusForbidden)
		return
	case err != nil:
		errorStatus(w, r, http.StatusNotFound)
		return
	}
	defer media.Close()
	size := media.Size()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")

	spec := r.Header.Get("Range")
	if spec == "" {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			io.Copy(w, media)
		}
		return
	}
	ranges, ok := parseRanges(spec)
	if !ok {
		errorStatus(w, r, http.StatusRequestedRangeNotSatisfiable)
		return
	}
	parts := make([]byteRange, len(ranges))
	for i, rg := range ranges {
		parts[i] = rg.resolve(size)
		if parts[i].off >= size {
			// cpp-httplib: the body is dropped, the status becomes 416 and
			// the (last) Content-Range stays; no error page.
			if len(ranges) == 1 {
				h.Set("Content-Range", parts[i].contentRange(size))
			}
			h.Set("Content-Length", "0")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
	}
	if len(parts) == 1 {
		p := parts[0]
		h.Set("Content-Range", p.contentRange(size))
		h.Set("Content-Length", strconv.FormatInt(p.bodyLen(size), 10))
		w.WriteHeader(http.StatusPartialContent)
		if r.Method != http.MethodHead {
			media.Seek(p.off, io.SeekStart)
			io.CopyN(w, media, p.bodyLen(size))
		}
		return
	}
	boundary := multipartBoundary()
	var body bytes.Buffer
	for _, p := range parts {
		fmt.Fprintf(&body, "--%s\r\nContent-Type: application/octet-stream\r\nContent-Range: %s\r\n\r\n", boundary, p.contentRange(size))
		media.Seek(p.off, io.SeekStart)
		io.CopyN(&body, media, p.bodyLen(size))
		body.WriteString("\r\n")
	}
	fmt.Fprintf(&body, "--%s--\r\n", boundary)
	h.Set("Content-Type", "multipart/byteranges; boundary="+boundary)
	h.Set("Content-Length", strconv.Itoa(body.Len()))
	w.WriteHeader(http.StatusPartialContent)
	if r.Method != http.MethodHead {
		w.Write(body.Bytes())
	}
}

// rangeSpec is one "first-last" item of a Range header; -1 marks an empty
// side.
type rangeSpec struct{ first, last int64 }

var (
	rangeHeader = regexp.MustCompile(`^bytes=(\d*-\d*(?:,\s*\d*-\d*)*)$`)
	rangeItem   = regexp.MustCompile(`^\s*(\d*)-(\d*)$`)
)

// parseRanges parses a Range header like the cpp-httplib Engine DJ 5.1.0
// links: "bytes=" and a list of "a-b", "a-", "-n" items; a syntax error or
// a > b is unsatisfiable (416 with the error page).
func parseRanges(spec string) ([]rangeSpec, bool) {
	m := rangeHeader.FindStringSubmatch(spec)
	if m == nil {
		return nil, false
	}
	var out []rangeSpec
	for _, item := range strings.Split(m[1], ",") {
		im := rangeItem.FindStringSubmatch(item)
		if im == nil {
			return nil, false
		}
		rs := rangeSpec{-1, -1}
		var err error
		if im[1] != "" {
			if rs.first, err = strconv.ParseInt(im[1], 10, 64); err != nil {
				return nil, false
			}
		}
		if im[2] != "" {
			if rs.last, err = strconv.ParseInt(im[2], 10, 64); err != nil {
				return nil, false
			}
		}
		if rs.first != -1 && rs.last != -1 && rs.first > rs.last {
			return nil, false
		}
		out = append(out, rs)
	}
	return out, true
}

// byteRange is a resolved range: offset and length, the length not clamped
// to the file (cpp-httplib announces "bytes 0-999999999/<size>").
type byteRange struct{ off, length int64 }

func (rs rangeSpec) resolve(size int64) byteRange {
	switch {
	case rs.first == -1 && rs.last == -1:
		return byteRange{0, size}
	case rs.first == -1:
		off := max(0, size-rs.last)
		return byteRange{off, size - off}
	case rs.last == -1:
		return byteRange{rs.first, size - rs.first}
	}
	return byteRange{rs.first, rs.last - rs.first + 1}
}

func (b byteRange) contentRange(size int64) string {
	return fmt.Sprintf("bytes %d-%d/%d", b.off, b.off+b.length-1, size)
}

// bodyLen is what std::string::substr(off, length) yields.
func (b byteRange) bodyLen(size int64) int64 { return min(b.length, size-b.off) }

// multipartBoundary is cpp-httplib's random multipart boundary.
func multipartBoundary() string {
	const chars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var raw [16]byte
	rand.Read(raw[:])
	b := []byte("--cpp-httplib-multipart-data-")
	for _, c := range raw {
		b = append(b, chars[int(c)%len(chars)])
	}
	return string(b)
}

// errorStatus writes cpp-httplib's error page: "Error Status:<code>" plus a
// NUL byte, as text/html.
func errorStatus(w http.ResponseWriter, r *http.Request, code int) {
	body := fmt.Sprintf("Error Status:%d\x00", code)
	h := w.Header()
	h.Set("Content-Type", "text/html")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		io.WriteString(w, body)
	}
}
