package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"enginedj-eaas/enginedb"
	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
	"enginedj-eaas/server"
	"enginedj-eaas/store"
)

// admin is the loopback admin API (see the package documentation).
type admin struct {
	ctx        context.Context // the daemon's lifetime: imports and rescans run in it
	srv        *server.Server
	lib        library.Library
	mem        *memory.Library // when serving a folder from memory
	store      *store.Store    // when serving a store
	engine     *enginedb.DB    // when serving an Engine DJ library
	sourceID   [16]byte        // announced
	sourceName string          // announced
}

// handler routes the endpoints behind the local-only guard.
func (a *admin) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /resync", a.resync)
	mux.HandleFunc("GET /status", a.status)
	mux.HandleFunc("GET /tracks", a.tracks)
	mux.HandleFunc("GET /playlists", a.playlists)
	mux.HandleFunc("POST /playlists", a.createPlaylist)
	mux.HandleFunc("POST /import", a.withStore(a.importPath))
	mux.HandleFunc("POST /rescan", a.withStore(a.rescan))
	mux.HandleFunc("POST /playlists/{id}/tracks", a.withStore(a.addTracks))
	mux.HandleFunc("DELETE /playlists/{id}", a.withStore(a.deletePlaylist))
	return localOnly(mux)
}

// serveAdmin runs the admin API on addr until ctx ends, then lets running
// requests finish (they see ctx end too).
func serveAdmin(ctx context.Context, addr string, h http.Handler, logger *slog.Logger) {
	hs := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if hs.Shutdown(shutdown) != nil {
			hs.Close()
		}
	}()
	logger.Info("admin endpoint", "addr", addr)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("admin endpoint stopped", "err", err)
		return
	}
	<-stopped
}

// localOnly refuses requests from other hosts, and requests a web page
// makes the browser send (an Origin header; a Host that is not loopback,
// as after DNS rebinding), so that only local tools reach the API.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !isLoopback(peer) || !isLoopback(hostOnly(r.Host)) || r.Header.Get("Origin") != "" {
			writeJSON(w, http.StatusForbidden, errorBody{"the admin API only answers tools on this computer"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// withStore answers 501 when no store is served.
func (a *admin) withStore(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.store == nil {
			writeJSON(w, http.StatusNotImplemented, errorBody{"this endpoint needs eaasd -store"})
			return
		}
		h(w, r)
	}
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

// writeError maps store and library errors to statuses.
func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, store.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, library.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		code = http.StatusNotFound
	case errors.Is(err, context.Canceled), errors.Is(err, store.ErrClosed):
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, errorBody{err.Error()})
}

// readJSON decodes a request body into v (400 on failure); an empty body
// is accepted when optional.
func readJSON(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !(optional && errors.Is(err, io.EOF)) {
		writeJSON(w, http.StatusBadRequest, errorBody{"invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

func (a *admin) resync(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"streams": a.srv.Resync()})
}

func (a *admin) status(w http.ResponseWriter, r *http.Request) {
	grpcAddr, httpAddr := a.srv.Addrs()
	info, _ := a.lib.Info(r.Context())
	out := map[string]any{
		"connected_players": a.srv.Connected(),
		"grpc":              fmt.Sprint(grpcAddr),
		"http":              fmt.Sprint(httpAddr),
		"source":            map[string]string{"id": formatUUID(a.sourceID), "name": a.sourceName},
		"library":           map[string]string{"id": info.ID, "name": info.Name},
		"mode":              "dir",
	}
	if a.store != nil {
		stats, err := a.store.Stats(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		out["mode"], out["store"], out["stats"] = "store", a.store.Dir(), stats
	}
	if a.engine != nil {
		out["mode"], out["engine"] = "engine", a.engine.Root()
	}
	writeJSON(w, http.StatusOK, out)
}

// trackJSON is a track as GET /tracks lists it.
type trackJSON struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Artist    string     `json:"artist,omitempty"`
	Album     string     `json:"album,omitempty"`
	Genre     string     `json:"genre,omitempty"`
	BPM       *float64   `json:"bpm,omitempty"`
	Key       string     `json:"key,omitempty"` // Camelot
	Length    int        `json:"length"`        // seconds
	Path      string     `json:"path"`          // as announced to players
	Size      int64      `json:"size"`
	Missing   bool       `json:"missing,omitempty"`
	Artwork   bool       `json:"artwork,omitempty"`
	DateAdded *time.Time `json:"date_added,omitempty"`
}

func newTrackJSON(t *library.Track) trackJSON {
	out := trackJSON{ID: t.ID.String(), Title: t.Title, Artist: t.Artist, Album: t.Album, Genre: t.Genre, BPM: t.BPM,
		Length: t.Length, Path: t.Media.Path, Size: t.Media.Size, Artwork: t.ArtworkID != ""}
	if t.Key != library.NoKey {
		out.Key = t.Key.Camelot()
	}
	if !t.DateAdded.IsZero() {
		added := t.DateAdded.UTC()
		out.DateAdded = &added
	}
	return out
}

// search returns the tracks matching query with Engine DJ's search
// semantics over the text fields.
func search(tracks []*library.Track, query string) []*library.Track {
	return library.Search(tracks, library.SearchQuery{Text: query, Fields: []library.Column{
		library.ColumnTitle, library.ColumnArtist, library.ColumnAlbum, library.ColumnGenre,
		library.ColumnComment, library.ColumnLabel, library.ColumnFilename,
	}})
}

func (a *admin) tracks(w http.ResponseWriter, r *http.Request) {
	var (
		tracks  []*library.Track
		missing = map[library.TrackID]bool{}
	)
	if a.store != nil {
		files, err := a.store.TrackFiles(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		for i := range files {
			tracks = append(tracks, &files[i].Track)
			missing[files[i].Track.ID] = files[i].Missing
		}
	} else {
		var err error
		if tracks, err = a.lib.Tracks(r.Context()); err != nil {
			writeError(w, err)
			return
		}
	}
	if q := r.URL.Query().Get("query"); q != "" {
		tracks = search(tracks, q)
	}
	out := make([]trackJSON, 0, len(tracks))
	for _, t := range tracks {
		j := newTrackJSON(t)
		j.Missing = missing[t.ID]
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

// playlistJSON is a node of the tree GET /playlists answers with.
type playlistJSON struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Type     string          `json:"type"` // "playlist" or "smartlist"
	Children []*playlistJSON `json:"children,omitempty"`
}

func (a *admin) playlists(w http.ResponseWriter, r *http.Request) {
	lists, err := a.lib.Playlists(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	var convert func([]*library.Playlist) []*playlistJSON
	convert = func(lists []*library.Playlist) []*playlistJSON {
		out := make([]*playlistJSON, 0, len(lists))
		for _, p := range lists {
			kind := "playlist"
			if p.Type == library.SmartList {
				kind = "smartlist"
			}
			out = append(out, &playlistJSON{ID: p.ID, Title: p.Title, Type: kind, Children: convert(p.Children)})
		}
		return out
	}
	writeJSON(w, http.StatusOK, convert(lists))
}

// importPath imports ?path= (or the body's {"path"}, which needs no URL
// encoding).
func (a *admin) importPath(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !readJSON(w, r, &req, true) {
		return
	}
	if req.Path == "" {
		req.Path = r.URL.Query().Get("path")
	}
	if req.Path == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{"missing ?path="})
		return
	}
	res, err := a.store.Import(a.ctx, req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *admin) rescan(w http.ResponseWriter, r *http.Request) {
	res, err := a.store.Rescan(a.ctx)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// createPlaylist adds a playlist, filled with the tracks matching the
// optional query; JSON body fields are completed by URL parameters.
func (a *admin) createPlaylist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Parent string `json:"parent"`
		Title  string `json:"title"`
		Query  string `json:"query"`
	}
	if !readJSON(w, r, &req, true) {
		return
	}
	params := r.URL.Query()
	for name, field := range map[string]*string{"parent": &req.Parent, "title": &req.Title, "query": &req.Query} {
		if *field == "" {
			*field = params.Get(name)
		}
	}
	if a.store == nil && a.mem == nil {
		writeJSON(w, http.StatusNotImplemented, errorBody{"this endpoint needs eaasd -dir or -store"})
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{"a title is required"})
		return
	}
	var ids []library.TrackID
	if req.Query != "" {
		tracks, err := a.lib.Tracks(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		for _, t := range search(tracks, req.Query) {
			ids = append(ids, t.ID)
		}
	}
	var (
		id  string
		err error
	)
	if a.store != nil {
		// One transaction: a failure leaves no empty playlist behind.
		id, err = a.store.CreatePlaylist(r.Context(), req.Parent, req.Title, ids...)
	} else if id, err = a.mem.AddPlaylist(req.Parent, req.Title, ids...); err != nil {
		err = fmt.Errorf("%w: %v", library.ErrNotFound, err) // the parent is unknown
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "tracks": len(ids)})
}

func (a *admin) addTracks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrackIDs []json.RawMessage `json:"track_ids"`
	}
	if !readJSON(w, r, &req, false) {
		return
	}
	info, _ := a.store.Info(r.Context())
	ids := make([]library.TrackID, 0, len(req.TrackIDs))
	for _, raw := range req.TrackIDs {
		id, err := parseTrackRef(raw, info.ID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{err.Error()})
			return
		}
		ids = append(ids, id)
	}
	if err := a.store.AddToPlaylist(r.Context(), r.PathValue("id"), ids...); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// parseTrackRef reads a track reference: a track number of this library
// (12 or "12") or a full track id ("12 <uuid>").
func parseTrackRef(raw json.RawMessage, database string) (library.TrackID, error) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil && n > 0 {
		return library.TrackID{Number: n, Database: database}, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return library.TrackID{Number: n, Database: database}, nil
		}
		if id, err := library.ParseTrackID(s); err == nil {
			return id, nil
		}
	}
	return library.TrackID{}, fmt.Errorf("track id %s is neither a track number nor \"<number> <uuid>\"", raw)
}

func (a *admin) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeletePlaylist(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
