// Package store is a persistent library backend: a SQLite database in a
// directory of its own holding the tracks a user imported (tags, artwork,
// the analysis players write back), playlists and smartlists. A *Store
// implements library.Library, library.Writer and library.Watcher, so
// server.New can publish it to Engine OS players and keep them in sync.
//
// Audio files stay where they are: tracks reference them by absolute path
// and are announced to players in Engine DJ's form (forward slashes).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"enginedj-eaas/library"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// DatabaseFile is the name of the database inside a store directory.
const DatabaseFile = "library.db"

// ErrInvalid marks invalid arguments (an empty title, malformed smartlist
// rules, a playlist moved into itself). Missing tracks and playlists are
// reported with library.ErrNotFound instead.
var ErrInvalid = errors.New("store: invalid argument")

// ErrClosed is what Import and Rescan return when the store is closed
// before or while they run.
var ErrClosed = errors.New("store: closed")

// Options configure Open.
type Options struct {
	// Name is the library's display name (Info.Name). It is stored when the
	// library is created (default: the host name); a different non-empty
	// Name on a later Open renames the library.
	Name string
	// ID is the library UUID to create the library with (random if empty).
	// Opening an existing library with a different ID fails.
	ID string
	// FolderPlaylists makes a folder import mirror the folder's sub-folders
	// as nested playlists.
	FolderPlaylists bool
	// Logger receives import warnings (unreadable tags or artwork); nil
	// discards them.
	Logger *slog.Logger
}

// Store is a library kept in a SQLite database. It is safe for concurrent
// use; Close it when done.
type Store struct {
	db   *sql.DB
	dir  string
	info library.Info
	opts Options
	log  *slog.Logger
	now  func() time.Time

	// writeMu serialises write transactions so that slow work (reading
	// tags, scaling artwork) happens outside them and writers never wait
	// on SQLite's busy handler.
	writeMu sync.Mutex

	watchMu  sync.Mutex
	watchers map[*watcher]struct{}

	closed    chan struct{}
	closeOnce sync.Once
	closeErr  error
}

var uuidPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

// Open opens the library in dir, creating dir and its database when they
// do not exist and upgrading an older schema.
func Open(dir string, opts Options) (*Store, error) {
	if opts.ID != "" && !uuidPattern.MatchString(opts.ID) {
		return nil, fmt.Errorf("%w: library id %q is not a UUID", ErrInvalid, opts.ID)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if strings.ContainsRune(abs, '?') {
		// The driver takes everything after '?' for connection parameters.
		return nil, fmt.Errorf("%w: directory %q contains '?'", ErrInvalid, abs)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// busy_timeout covers other processes, and write transactions take the
	// write lock when they begin (_txlock=immediate; read-only ones stay
	// deferred): a transaction that had read first could not take it once
	// another process had written, and would fail at once. Foreign keys
	// drive the cascades (playlist entries, sub-playlists, performance
	// data). The journal mode (WAL) is kept in the file: init sets it once.
	dsn := filepath.Join(abs, DatabaseFile) +
		"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &Store{
		db:       db,
		dir:      abs,
		opts:     opts,
		log:      opts.Logger,
		now:      time.Now,
		watchers: map[*watcher]struct{}{},
		closed:   make(chan struct{}),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if err := s.init(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// init migrates the schema, switches to write-ahead logging (players read
// while imports write) and loads (or creates) the library identity.
func (s *Store) init(ctx context.Context) error {
	if err := migrate(ctx, s.db); err != nil {
		return err
	}
	if err := useWAL(ctx, s.db); err != nil {
		return err
	}
	id := strings.ToLower(s.opts.ID)
	if id == "" {
		id = newUUID()
	}
	name := s.opts.Name
	if name == "" {
		name, _ = os.Hostname()
		if name == "" {
			name = "EAAS Library"
		}
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, kv := range [][2]string{{"uuid", id}, {"name", name}} {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO meta (key, value) VALUES (?, ?)`, kv[0], kv[1]); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'uuid'`).Scan(&s.info.ID); err != nil {
			return err
		}
		if s.opts.ID != "" && !strings.EqualFold(s.opts.ID, s.info.ID) {
			return fmt.Errorf("%w: library in %s has id %s, not %s", ErrInvalid, s.dir, s.info.ID, s.opts.ID)
		}
		if s.opts.Name != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'name'`, s.opts.Name); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'name'`).Scan(&s.info.Name)
	})
}

// Close ends every Watch and closes the database. Calls after the first
// return the first call's result.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}

// stopped returns why a long operation (Import, Rescan) must stop: ctx
// ended or the store was closed; nil while it may go on.
func (s *Store) stopped(ctx context.Context) error {
	select {
	case <-s.closed:
		return ErrClosed
	default:
		return ctx.Err()
	}
}

// Dir returns the store directory (absolute).
func (s *Store) Dir() string { return s.dir }

// Info returns the library UUID and display name.
func (s *Store) Info(context.Context) (library.Info, error) { return s.info, nil }

// Setting returns a value an application stored with SetSetting, or "" when
// there is none.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM setting WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// SetSetting keeps a value with the library (an empty value deletes it).
// Settings are application data: they emit no changes.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if value == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM setting WHERE key = ?`, key)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO setting (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	})
}

// Stats counts what the library holds.
type Stats struct {
	Tracks     int `json:"tracks"`
	Missing    int `json:"missing"` // tracks whose file was gone at the last rescan
	Playlists  int `json:"playlists"`
	Smartlists int `json:"smartlists"`
	Artwork    int `json:"artwork"` // distinct pictures
}

// Stats returns the current counts.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM track),
		(SELECT COUNT(*) FROM track WHERE missing),
		(SELECT COUNT(*) FROM list WHERE kind = 1),
		(SELECT COUNT(*) FROM list WHERE kind = 2),
		(SELECT COUNT(*) FROM artwork)`).Scan(&st.Tracks, &st.Missing, &st.Playlists, &st.Smartlists, &st.Artwork)
	return st, err
}

// write runs fn in a transaction while holding the write lock. The
// transaction is rolled back when fn fails or panics (a panicking
// UpdateTrack edit must not leave the database locked).
func (s *Store) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // a no-op once committed
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// read runs fn in a transaction that only reads: a consistent snapshot.
func (s *Store) read(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// querier is what *sql.DB and *sql.Tx have in common.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// trackNumber returns the row id of a track of this library.
func (s *Store) trackNumber(id library.TrackID) (int64, bool) {
	return id.Number, id.Number > 0 && strings.EqualFold(id.Database, s.info.ID)
}

func (s *Store) trackID(n int64) library.TrackID {
	return library.TrackID{Number: n, Database: s.info.ID}
}

// newUUID returns a random (version 4) UUID in lowercase.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
