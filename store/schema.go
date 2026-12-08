package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// migrations[i] upgrades a database from schema version i (PRAGMA
// user_version) to i+1. Append new migrations; never edit shipped ones.
var migrations = []string{
	// 1: identity, settings, tracks, artwork, performance data, playlists
	// and smartlists.
	`
CREATE TABLE meta (
	key   TEXT PRIMARY KEY, -- 'uuid', 'name'
	value TEXT NOT NULL
) WITHOUT ROWID;

-- Values applications keep with the library (Setting, SetSetting).
CREATE TABLE setting (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) WITHOUT ROWID;

-- Preview artwork, stored once per distinct embedded picture the way
-- Engine DJ 5.1.0 stores new imports.
CREATE TABLE artwork (
	id   INTEGER PRIMARY KEY AUTOINCREMENT,
	hash BLOB NOT NULL UNIQUE, -- SHA-1 of the embedded picture as found in the file
	jpeg BLOB NOT NULL         -- JPEG quality 25, fit inside 256x256 when both sides exceed 256
);

-- AUTOINCREMENT: track numbers are part of track ids and never reused.
CREATE TABLE track (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	path         TEXT NOT NULL,        -- absolute, operating system form
	path_key     TEXT NOT NULL UNIQUE, -- path folded where file names are case-insensitive
	filename     TEXT NOT NULL,
	size         INTEGER NOT NULL DEFAULT 0, -- bytes at the last import or rescan
	mtime        INTEGER NOT NULL DEFAULT 0, -- unix nanoseconds at the last import or rescan
	missing      INTEGER NOT NULL DEFAULT 0, -- file gone at the last rescan
	title        TEXT NOT NULL DEFAULT '',
	artist       TEXT NOT NULL DEFAULT '',
	album        TEXT NOT NULL DEFAULT '',
	genre        TEXT NOT NULL DEFAULT '',
	comment      TEXT NOT NULL DEFAULT '',
	label        TEXT NOT NULL DEFAULT '',
	composer     TEXT NOT NULL DEFAULT '',
	remixer      TEXT NOT NULL DEFAULT '',
	musical_key  INTEGER,                    -- Engine key index, NULL = unknown
	rating       INTEGER NOT NULL DEFAULT 0, -- 0-100
	year         INTEGER NOT NULL DEFAULT 0,
	length       INTEGER NOT NULL DEFAULT 0, -- seconds
	bpm          REAL,                       -- tempo from the tags
	bpm_analyzed REAL,                       -- tempo players analysed (wins)
	date_added   INTEGER NOT NULL,           -- unix seconds
	artwork_id   INTEGER REFERENCES artwork(id)
);
CREATE INDEX track_path ON track(path);
CREATE INDEX track_artwork ON track(artwork_id);

-- Engine performance-data blobs (see package perfdata).
CREATE TABLE performance (
	track_id             INTEGER PRIMARY KEY REFERENCES track(id) ON DELETE CASCADE,
	beat_grid            BLOB,
	overview             BLOB,
	overview_rgb         BLOB,
	quick_cues           BLOB,
	loops                BLOB,
	active_on_load_loops INTEGER NOT NULL DEFAULT 0
);

-- Playlists (kind 1, id = decimal row id) and smartlists (kind 2, id =
-- uuid) share one tree so that siblings of both kinds interleave.
-- AUTOINCREMENT: playlist ids are never reused either.
CREATE TABLE list (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	uuid      TEXT UNIQUE,
	kind      INTEGER NOT NULL,
	parent_id INTEGER REFERENCES list(id) ON DELETE CASCADE,
	position  INTEGER NOT NULL,
	title     TEXT NOT NULL,
	rules     TEXT -- smartlists: JSON (see Rules)
);
CREATE INDEX list_parent ON list(parent_id, position);

CREATE TABLE list_track (
	list_id  INTEGER NOT NULL REFERENCES list(id) ON DELETE CASCADE,
	track_id INTEGER NOT NULL REFERENCES track(id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	PRIMARY KEY (list_id, track_id)
) WITHOUT ROWID;
CREATE INDEX list_track_order ON list_track(list_id, position);
CREATE INDEX list_track_track ON list_track(track_id);
`,
}

// useWAL switches the database to write-ahead logging, a setting the file
// keeps. Converting needs exclusive access, which SQLite refuses at once
// (SQLITE_BUSY, without its busy handler) while another connection is using
// a new database, so it is retried for a while.
func useWAL(ctx context.Context, db *sql.DB) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		var mode string
		err := db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&mode)
		if err == nil && strings.EqualFold(mode, "wal") {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("journal mode stayed %q", mode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("store: switching to WAL: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// migrate brings the schema up to date in one immediate transaction, so
// that processes opening a new library at the same time do not both
// create it.
func migrate(ctx context.Context, db *sql.DB) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("store: starting schema migration: %w", err)
	}
	defer func() {
		if err != nil {
			conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()
	var version int
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("store: reading schema version: %w", err)
	}
	switch {
	case version > len(migrations):
		return fmt.Errorf("store: database schema version %d is newer than this program supports (%d)", version, len(migrations))
	case version == len(migrations):
		_, err := conn.ExecContext(ctx, `COMMIT`)
		return err
	}
	for v := version; v < len(migrations); v++ {
		if _, err := conn.ExecContext(ctx, migrations[v]); err != nil {
			return fmt.Errorf("store: migrating schema to version %d: %w", v+1, err)
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations))); err != nil {
		return fmt.Errorf("store: migrating schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("store: migrating schema: %w", err)
	}
	return nil
}
