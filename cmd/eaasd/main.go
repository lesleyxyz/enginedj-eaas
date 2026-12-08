// Command eaasd serves a music library to Engine OS players over EAAS, the
// way Engine DJ shares its library.
//
// It serves either a music folder, read into memory at start (every audio
// file becomes a track, every sub-folder a playlist, hidden and system
// folders and unreadable ones aside; tags, duration and embedded artwork as
// a <=256 px JPEG come from the files; what players write back is kept
// while eaasd runs):
//
//	eaasd -dir ~/Music [-name "My Library"] [-id <uuid>]
//
// or a persistent library (package store) that keeps imported tracks, their
// tags and artwork, playlists, smartlists and what players write back
// (analysis, cues, loops) across restarts:
//
//	eaasd -store ~/EAAS [-import ~/Music]... [-folder-playlists] [-name "My Library"]
//
// or an existing Engine DJ library — the "Engine Library" folder that holds
// Database2/m.db — answering exactly like Engine DJ 5.1.0 serving it
// (package enginedb): its playlists and smartlists, search, artwork,
// performance data, and what players write back, stored in the library
// like Engine DJ stores it:
//
//	eaasd -engine "D:/Engine Library" [-name "My Library"] [-id <uuid>]
//
// Do not let Engine DJ use the library at the same time. With -engine the
// announced source UUID defaults to the library's database UUID, so players
// recognise it across restarts.
//
// With -store, each -import path is imported in the background once the
// server runs (files already in the library are read again and updated;
// POST /rescan is the cheaper way to pick up changed files), and the
// announced source UUID is created once and kept in the store unless -id
// is given, so that players recognise the library across restarts.
//
// Flags:
//
//	-dir DIR             music folder to serve from memory (default "."; not with -store)
//	-store DIR           library directory to serve (created when missing)
//	-engine DIR          Engine DJ library ("Engine Library" folder) to serve
//	-import PATH         with -store: import a file or folder on start (repeatable)
//	-folder-playlists    with -store: folder imports mirror sub-folders as nested playlists
//	-name NAME           announced host name and library name (default: the computer
//	                     name; with -store the name the library was created with)
//	-id UUID             announced source UUID; keep it stable so players recognise the
//	                     library. With -store it defaults to one kept in the store.
//	-library-id UUID     database UUID in track ids (default: random); with -store the
//	                     id a new library is created with, which an existing one must match;
//	                     not with -engine (the library's own UUID is used)
//	-version V           announced software version
//	-grpc-port N         gRPC port (default 50010)
//	-http-port N         file server port (default 50020; players always download
//	                     from 50020, so change it only to run beside another host)
//	-discovery-port N    UDP discovery port (default 11224; -1 disables discovery)
//	-answer-self         answer discovery from this computer too (local testing)
//	-admin ADDR          admin API address (default 127.0.0.1:50099; empty disables it)
//	-v                   debug logging
//
// The admin API answers tools on this computer only: requests from other
// hosts or from web pages (an Origin header, a Host that is not loopback)
// are refused. Bodies and answers are JSON; errors are {"error": "…"} with
// status 400 (invalid request), 403, 404 (unknown track, playlist or path),
// 501 (needs -store, or -dir/-store), 503 (cut short by shutdown) or 500. Players hear
// about every change at once through their event streams.
//
//	POST   /resync                 make connected players reload everything: {"streams": n}
//	GET    /status                 players, listeners, announced and library identity, counts
//	GET    /tracks[?query=Q]       the tracks (matching Q): id, metadata, announced path,
//	                               size, missing
//	GET    /playlists              the playlist tree with ids
//	POST   /playlists              (-dir, -store) add a playlist: {"title": "Set", "parent": "", "query": ""}
//	                               as a JSON body or as URL parameters (?title=&parent=&query=);
//	                               parent is a playlist id ("" for the root), query fills
//	                               the playlist with the matching tracks -> {"id", "tracks"}
//	POST   /import?path=P          (-store) import a file or folder (also as {"path": P});
//	                               answers the summary: added, updated, skipped, failed
//	POST   /rescan                 (-store) re-read changed files, mark missing ones
//	POST   /playlists/{id}/tracks  (-store) {"track_ids": [12, "13 <uuid>"]} appends tracks
//	DELETE /playlists/{id}         (-store) delete a playlist with its sub-playlists, or a smartlist
//
// A query matches the tracks whose title, artist, album, genre, comment,
// label or file name contain each of its words (Engine DJ's search).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"

	"enginedj-eaas/discovery"
	"enginedj-eaas/enginedb"
	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
	"enginedj-eaas/server"
	"enginedj-eaas/store"
)

// sourceIDSetting is the store setting holding the announced source UUID.
const sourceIDSetting = "eaasd.source-id"

// config is the command line.
type config struct {
	dir, storeDir   string
	engineDir       string
	dirSet          bool
	imports         []string
	folderPlaylists bool
	name, id        string
	libraryID       string // lowercase UUID or ""
	version, admin  string
	grpcPort        int
	httpPort        int
	discoveryPort   int // -1: no discovery
	answerSelf      bool
	verbose         bool
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// errUsage reports a command line the flag package already complained about.
var errUsage = errors.New("usage")

func parseFlags(args []string, output io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("eaasd", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&c.dir, "dir", ".", "music folder to serve from memory")
	fs.StringVar(&c.storeDir, "store", "", "library directory to serve (created when missing)")
	fs.StringVar(&c.engineDir, "engine", "", `Engine DJ library ("Engine Library" folder) to serve`)
	fs.Var((*stringList)(&c.imports), "import", "with -store: import a file or folder on start (repeatable)")
	fs.BoolVar(&c.folderPlaylists, "folder-playlists", false, "with -store: folder imports mirror sub-folders as playlists")
	fs.StringVar(&c.name, "name", "", "announced host name (default: computer name, or the store's library name)")
	fs.StringVar(&c.id, "id", "", "announced source UUID; keep it stable so players recognise the library")
	fs.StringVar(&c.libraryID, "library-id", "", "database UUID used in track ids (random if empty)")
	fs.StringVar(&c.version, "version", server.DefaultVersion, "announced software version")
	fs.IntVar(&c.grpcPort, "grpc-port", server.DefaultGRPCPort, "gRPC port")
	fs.IntVar(&c.httpPort, "http-port", server.DefaultHTTPPort, "file server port (players always use 50020)")
	fs.IntVar(&c.discoveryPort, "discovery-port", discovery.Port, "UDP discovery port (-1 disables discovery)")
	fs.StringVar(&c.admin, "admin", "127.0.0.1:50099", "loopback admin address (empty to disable)")
	fs.BoolVar(&c.answerSelf, "answer-self", false, "answer discovery from this host too (local testing)")
	fs.BoolVar(&c.verbose, "v", false, "debug logging")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, err
		}
		return c, errUsage
	}
	fs.Visit(func(f *flag.Flag) { c.dirSet = c.dirSet || f.Name == "dir" })
	switch {
	case fs.NArg() > 0:
		return c, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case c.storeDir != "" && c.dirSet:
		return c, errors.New("-dir and -store exclude each other")
	case c.engineDir != "" && (c.dirSet || c.storeDir != ""):
		return c, errors.New("-engine excludes -dir and -store")
	case c.engineDir != "" && c.libraryID != "":
		return c, errors.New("-library-id does not apply to -engine (the library keeps its own UUID)")
	case c.storeDir == "" && (len(c.imports) > 0 || c.folderPlaylists):
		return c, errors.New("-import and -folder-playlists need -store")
	case !validPort(c.grpcPort):
		return c, errors.New("-grpc-port must be 1-65535")
	case !validPort(c.httpPort):
		return c, errors.New("-http-port must be 1-65535")
	case c.discoveryPort != -1 && !validPort(c.discoveryPort):
		return c, errors.New("-discovery-port must be 1-65535, or -1 to disable discovery")
	}
	if _, err := parseUUID(c.id); err != nil {
		return c, fmt.Errorf("-id: %w", err)
	}
	if c.libraryID != "" {
		id, err := parseUUID(c.libraryID)
		if err != nil {
			return c, fmt.Errorf("-library-id: %w", err)
		}
		c.libraryID = formatUUID(id)
	}
	return c, nil
}

func validPort(n int) bool { return n >= 1 && n <= 65535 }

func main() {
	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case errors.Is(err, errUsage):
		os.Exit(2)
	case err != nil:
		fail(err)
	}
	level := slog.LevelInfo
	if cfg.verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, cfg, logger); err != nil {
		fail(err)
	}
}

// run serves the library cfg selects until ctx ends.
func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d, err := newDaemon(ctx, cfg, logger)
	if err != nil {
		return err
	}
	var background sync.WaitGroup
	defer func() {
		cancel() // imports and admin requests end with the server
		background.Wait()
		d.close()
	}()
	if cfg.admin != "" {
		background.Go(func() { serveAdmin(ctx, cfg.admin, d.admin.handler(), logger) })
	}
	background.Go(func() { d.runImports(ctx) })
	return d.srv.Serve(ctx)
}

// daemon is a configured server and the library it publishes.
type daemon struct {
	srv     *server.Server
	admin   *admin
	store   *store.Store // nil when serving a folder from memory
	engine  *enginedb.DB // with -engine
	id      [16]byte     // announced source UUID
	imports []string     // -import paths, not imported yet
	log     *slog.Logger
}

func (d *daemon) close() error {
	switch {
	case d.engine != nil:
		return d.engine.Close()
	case d.store != nil:
		return d.store.Close()
	}
	return nil
}

// newDaemon loads the folder or opens the store and prepares the server;
// ctx bounds the imports and rescans the daemon runs.
func newDaemon(ctx context.Context, cfg config, logger *slog.Logger) (*daemon, error) {
	d := &daemon{imports: cfg.imports, log: logger}
	var (
		lib  library.Library
		mem  *memory.Library
		name = cfg.name
		err  error
	)
	if cfg.engineDir != "" {
		if d.engine, err = enginedb.Open(cfg.engineDir, enginedb.Options{Name: cfg.name}); err != nil {
			return nil, err
		}
		lib = d.engine
		info, _ := d.engine.Info(ctx)
		if d.id, err = parseUUID(cfg.id); err == nil && d.id == ([16]byte{}) {
			d.id, err = parseUUID(info.ID) // stable: the library's own database UUID
		}
		if err != nil {
			d.close()
			return nil, err
		}
		logger.Info("Engine DJ library opened", "dir", d.engine.Root(), "id", info.ID)
	} else if cfg.storeDir != "" {
		for _, path := range cfg.imports {
			if _, err := os.Stat(path); err != nil {
				return nil, fmt.Errorf("-import: %w", err)
			}
		}
		if d.store, err = store.Open(cfg.storeDir, store.Options{
			Name: cfg.name, ID: cfg.libraryID, FolderPlaylists: cfg.folderPlaylists, Logger: logger,
		}); err != nil {
			return nil, err
		}
		lib = d.store
		if d.id, err = sourceID(ctx, d.store, cfg.id); err != nil {
			d.close()
			return nil, err
		}
		info, _ := d.store.Info(ctx)
		stats, _ := d.store.Stats(ctx)
		name = info.Name
		logger.Info("library opened", "dir", d.store.Dir(), "id", info.ID, "name", info.Name,
			"tracks", stats.Tracks, "playlists", stats.Playlists, "smartlists", stats.Smartlists)
	} else {
		mem = memory.New(cfg.name, cfg.libraryID)
		tracks, lists, err := scan(mem, cfg.dir, logger)
		if err != nil {
			return nil, err
		}
		logger.Info("library loaded", "dir", cfg.dir, "tracks", tracks, "playlists", lists)
		lib = mem
		d.id, _ = parseUUID(cfg.id)
	}

	if name == "" {
		name, _ = os.Hostname() // what the server announces too
	}
	d.srv, err = server.New(serverConfig(cfg, lib, d.id, name, logger))
	if err != nil {
		d.close()
		return nil, err
	}
	d.admin = &admin{ctx: ctx, srv: d.srv, lib: lib, mem: mem, store: d.store, engine: d.engine, sourceID: d.id, sourceName: name}
	return d, nil
}

// serverConfig maps the command line onto the server's configuration.
func serverConfig(cfg config, lib library.Library, id [16]byte, name string, logger *slog.Logger) server.Config {
	return server.Config{
		Library: lib, ID: id, Name: name, Version: cfg.version,
		GRPCPort: cfg.grpcPort, HTTPPort: cfg.httpPort, DiscoveryPort: cfg.discoveryPort,
		AnswerOwnAddresses: cfg.answerSelf, Logger: logger,
	}
}

// runImports imports the -import paths one after the other; players see
// the tracks arrive.
func (d *daemon) runImports(ctx context.Context) {
	for _, path := range d.imports {
		res, err := d.store.Import(ctx, path)
		if err != nil {
			d.log.Error("import failed", "path", path, "err", err)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		d.log.Info("imported", "path", path, "added", res.Added, "updated", res.Updated,
			"playlists", res.PlaylistsCreated, "skipped", len(res.Skipped), "failed", len(res.Failed))
		for _, f := range res.Failed {
			d.log.Warn("not imported", "path", f.Path, "reason", f.Reason)
		}
		for _, f := range res.Skipped {
			d.log.Debug("skipped", "path", f.Path, "reason", f.Reason)
		}
	}
}

// sourceID returns the announced source UUID: flagValue when given,
// otherwise the one kept in the store (created on first use), so that
// players recognise the library across restarts.
func sourceID(ctx context.Context, st *store.Store, flagValue string) ([16]byte, error) {
	if flagValue != "" {
		return parseUUID(flagValue)
	}
	kept, err := st.Setting(ctx, sourceIDSetting)
	if err != nil {
		return [16]byte{}, err
	}
	if id, err := parseUUID(kept); kept != "" && err == nil {
		return id, nil
	}
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id, st.SetSetting(ctx, sourceIDSetting, formatUUID(id))
}

// parseUUID reads a UUID with or without dashes and braces; "" is the zero
// UUID.
func parseUUID(s string) ([16]byte, error) {
	var id [16]byte
	if s == "" {
		return id, nil
	}
	raw, err := hex.DecodeString(strings.NewReplacer("-", "", "{", "", "}", "").Replace(s))
	if err != nil || len(raw) != 16 {
		return id, fmt.Errorf("%q is not a UUID", s)
	}
	copy(id[:], raw)
	return id, nil
}

// formatUUID writes a UUID in lowercase with dashes.
func formatUUID(id [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "eaasd:", err)
	os.Exit(1)
}
