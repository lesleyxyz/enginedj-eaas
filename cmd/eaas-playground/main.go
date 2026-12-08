// Command eaas-playground is an EAAS library host for experimenting with
// what the protocol allows while the player stays standalone: a search box
// that is a command line, tracks generated from what the DJ types, folders
// computed live from what is loaded and analysed on the decks, folders built
// from a web page, and rows whose titles change while you watch.
//
//	eaas-playground [-music DIR] [-dummy 200] [-name "EAAS Playground"] [-id UUID] [-offline]
//
// Search on the player for "help" to see the commands.
//
// Transition suggestions: the "Suggestions" folder holds one sub-folder per
// recently loaded track ("After: <title>"); open the one that is playing.
// Its content comes from your own program, either pulled (-suggest-url: the
// server POSTs {"track": {...}, "recent": [...]} when the DJ opens the
// folder and expects {"tracks": [{"id"|"path"|"artist"+"title"}...]} within
// 3 s) or pushed through the admin API below; otherwise a built-in ranking
// (compatible key, tempo within 6%) is used.
//
// Admin API (loopback, default 127.0.0.1:50099):
//
//	GET    /events                 live Server-Sent Events: load, analysis, search, open
//	GET    /state                  recent loads (newest first) and analysed tracks
//	GET    /tracks                 the whole collection (ids, paths, tags)
//	PUT    /suggestions            {"for": ref, "tracks": [ref...]} sets the list for a track
//	DELETE /suggestions            {"for": ref} returns that track to the default source
//	POST   /say?text=...           show a message as the title of the "Live clock" row
//	POST   /resync                 make connected players reload everything
//	GET    /status
//
// A ref is {"id": "..."} (as in /tracks), {"path": "C:/Music/x.mp3"} or
// {"artist": "...", "title": "..."}.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"enginedj-eaas/library"
	"enginedj-eaas/server"
)

func main() {
	music := flag.String("music", "", "music folder to include under \"My music\" (optional)")
	dummy := flag.Int("dummy", 200, "number of dummy catalogue tracks")
	name := flag.String("name", "EAAS Playground", "announced library name")
	idFlag := flag.String("id", "6d2a9b1e-0eaa-4c0b-9e5a-50be0000eab2", "announced source UUID (also the track database UUID)")
	admin := flag.String("admin", "127.0.0.1:50099", "loopback admin address (empty to disable)")
	offline := flag.Bool("offline", false, "do not fetch the web genre list")
	verbose := flag.Bool("v", false, "debug logging (every RPC)")
	grpcPort := flag.Int("grpc-port", server.DefaultGRPCPort, "gRPC port")
	httpPort := flag.Int("http-port", server.DefaultHTTPPort, "HTTP port (players always use 50020)")
	discoveryPort := flag.Int("discovery-port", 0, "UDP discovery port (0 = 11224, -1 = off)")
	suggestURL := flag.String("suggest-url", "", "ask this URL for suggestions when the DJ opens a Suggestions folder")
	render := flag.String("render", "", "debug: write the groove for BPM,KEY to FILE (e.g. 124,8A,out.wav) and exit")
	flag.Parse()
	if *render != "" {
		parts := strings.Split(*render, ",")
		bpm, _ := strconv.ParseFloat(parts[0], 64)
		key := parseKey(parts[1])
		if err := os.WriteFile(parts[2], grooveWAV(bpm, key, genSeconds, 1), 0o644); err != nil {
			fail(err)
		}
		return
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	id, err := parseUUID(*idFlag)
	if err != nil {
		fail(err)
	}

	b := newBackend(*name, strings.ToLower(*idFlag), logger)
	b.suggestURL = *suggestURL
	b.buildFolders()
	next := int64(1)
	if *music != "" {
		if next, err = b.addMusic(next, *music); err != nil {
			fail(err)
		}
	}
	b.addCatalogue(next, *dummy)
	logger.Info("library ready", "tracks", len(b.collection))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go b.refreshGenres(ctx, 30*time.Minute, *offline)

	srv, err := server.New(server.Config{Library: b, ID: id, Name: *name, Logger: logger,
		GRPCPort: *grpcPort, HTTPPort: *httpPort, DiscoveryPort: *discoveryPort,
		Compat: server.Compat{BlankUnknownKey: true, FixPlayerFilters: true}})
	if err != nil {
		fail(err)
	}
	if *admin != "" {
		go serveAdmin(*admin, srv, b, logger)
	}
	if err := srv.Serve(ctx); err != nil {
		fail(err)
	}
}

func serveAdmin(addr string, srv *server.Server, b *backend, logger *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /resync", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]int{"streams": srv.Resync()})
	})
	mux.HandleFunc("POST /say", func(w http.ResponseWriter, r *http.Request) {
		b.say(r.URL.Query().Get("text"))
		json.NewEncoder(w).Encode(map[string]string{"said": r.URL.Query().Get("text")})
	})
	mux.HandleFunc("GET /events", b.serveEvents)
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		loads := append([]library.TrackID(nil), b.history...)
		analysed := append([]library.TrackID(nil), b.analysed...)
		b.mu.RUnlock()
		folders := map[string]string{}
		for i, slot := range slotIDs {
			if id, ok := b.recentLoad(i); ok {
				folders[slot] = id.String()
			}
		}
		writeJSON(w, map[string]any{"recent_loads": b.tracksJSON(loads), "analysed": b.tracksJSON(analysed), "suggestion_folders": folders})
	})
	mux.HandleFunc("GET /tracks", func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		ids := append([]library.TrackID(nil), b.collection...)
		b.mu.RUnlock()
		writeJSON(w, b.tracksJSON(ids))
	})
	suggestions := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			For    trackRef   `json:"for"`
			Tracks []trackRef `json:"tracks"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodDelete {
			body.Tracks = nil
		} else if body.Tracks == nil {
			body.Tracks = []trackRef{}
		}
		n, missing, err := b.pushSuggestions(body.For, body.Tracks)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"resolved": n, "unresolved": missing})
	}
	mux.HandleFunc("PUT /suggestions", suggestions)
	mux.HandleFunc("POST /suggestions", suggestions)
	mux.HandleFunc("DELETE /suggestions", suggestions)
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		loads, analysed := len(b.history), len(b.analysed)
		b.mu.RUnlock()
		json.NewEncoder(w).Encode(map[string]any{"connected_players": srv.Connected(), "tracks": len(b.collection), "loads": loads, "analysed": analysed})
	})
	logger.Info("admin endpoint", "addr", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		logger.Warn("admin endpoint stopped", "err", err)
	}
}

func (b *backend) tracksJSON(ids []library.TrackID) []trackJSON {
	out := make([]trackJSON, 0, len(ids))
	for _, id := range ids {
		if t := b.lookup(id); t != nil {
			out = append(out, b.trackJSON(t))
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	enc.Encode(v)
}

func parseUUID(s string) ([16]byte, error) {
	var id [16]byte
	raw, err := hex.DecodeString(strings.NewReplacer("-", "", "{", "", "}", "").Replace(s))
	if err != nil || len(raw) != 16 {
		return id, fmt.Errorf("-id must be a UUID")
	}
	copy(id[:], raw)
	return id, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "eaas-playground:", err)
	os.Exit(1)
}
