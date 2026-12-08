// Package enginedb serves an existing Engine DJ library — the "Engine
// Library" folder with Database2/m.db (schema 3.x, as written by Engine DJ
// 5.1.0) — through package server, answering like Engine DJ 5.1.0 itself.
//
// Every list, search and filter list is computed with the SQL Engine DJ
// generates (reports 04, 06, 16 and 18 in re/findings), run by SQLite on the
// library's own database, so membership, NULL handling, LIKE semantics,
// smartlist rules (including broken ones) and even the order of tracks with
// equal sort keys follow Engine DJ. Track URLs, the /download validator,
// artwork and RGB overviews follow Engine DJ's file layout (reports 14 and
// 17). What players write back (PutEvents) is stored in m.db and the
// OverviewData folder with Engine DJ's replacement rules (report 13).
//
// The conformance test replays live run 2 (Engine DJ 5.1.0 serving a
// synthetic library) against this package; re/findings/20 lists what it
// established.
//
//	db, err := enginedb.Open(`C:\Users\me\Music\Engine Library`, enginedb.Options{})
//	srv, err := server.New(server.Config{Library: db})
//
// A DB is safe for concurrent use. Engine DJ must not have the library
// open for writing at the same time.
package enginedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"enginedj-eaas/library"

	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

// Options configure Open.
type Options struct {
	// Name is the library's display name (Info().Name); default "Engine Library".
	Name string
	// ReadOnly opens m.db read-only; PutEvents writes then fail with
	// ErrReadOnly (players see ABORTED "Data error").
	ReadOnly bool
	// Location is the time zone SEARCH_QUERY_FIELD_DATE_ADDED renders dates
	// in (dd/mm/YYYY); Engine DJ uses the computer's. Nil means time.Local.
	Location *time.Location
}

// ErrReadOnly is returned by the Writer methods of a read-only DB.
var ErrReadOnly = errors.New("enginedb: library opened read-only")

// DB is an open Engine library.
type DB struct {
	root  string // "Engine Library" folder, absolute, '/' separators
	dbDir string // folder of m.db (native separators)
	uuid  string // Information.uuid
	name  string
	zone  string // registered key of Options.Location
	ro    bool
	sql   *sql.DB
	write sync.Mutex // serialises writes (and their read-modify-write)
}

// Open opens the library whose "Engine Library" folder is root (the folder
// that holds Database2/m.db).
func Open(root string, opts Options) (*DB, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	dbDir := filepath.Join(abs, "Database2")
	file := filepath.Join(dbDir, "m.db")
	if _, err := os.Stat(file); err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	dsn := "file:" + escapeURIPath(filepath.ToSlash(file)) + "?_pragma=busy_timeout(5000)"
	if opts.ReadOnly {
		dsn += "&mode=ro"
	}
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	d := &DB{root: filepath.ToSlash(abs), dbDir: dbDir, name: opts.Name, ro: opts.ReadOnly, sql: conn}
	if d.name == "" {
		d.name = "Engine Library"
	}
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}
	d.zone = registerZone(loc)
	if err := conn.QueryRow(`SELECT uuid FROM Information`).Scan(&d.uuid); err != nil {
		conn.Close()
		return nil, fmt.Errorf("enginedb: reading Information.uuid of %s: %w", file, err)
	}
	return d, nil
}

// escapeURIPath escapes what would end the path part of an SQLite URI.
func escapeURIPath(p string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")
	return r.Replace(p)
}

// Close closes the database.
func (d *DB) Close() error {
	zones.Delete(d.zone)
	return d.sql.Close()
}

// Root returns the "Engine Library" folder (forward slashes).
func (d *DB) Root() string { return d.root }

// Info returns the database uuid (Information.uuid, as stored) and the name.
func (d *DB) Info(context.Context) (library.Info, error) {
	return library.Info{ID: d.uuid, Name: d.name}, nil
}

// trackColumns are the Track columns a library.Track is built from.
const trackColumns = `Track.id, Track.originTrackId, Track.originDatabaseUuid, Track.title, Track.artist, Track.album,
	Track.genre, Track.comment, Track.label, Track.filename, Track.key, Track.rating, Track.year, Track.length,
	Track.bpm, Track.bpmAnalyzed, Track.dateAdded, Track.path, AlbumArt.id`

const trackFrom = ` FROM Track LEFT JOIN AlbumArt ON Track.albumArtId = AlbumArt.id`

// row is one Track row.
type row struct {
	local int64 // Track.id
	track *library.Track
}

func (d *DB) scanTrack(rows interface{ Scan(...any) error }) (row, error) {
	var (
		local                                                 int64
		origin                                                sql.NullInt64
		uuid, title, artist, album, genre, comment, label, fn sql.NullString
		path                                                  sql.NullString
		key, rating, year, length, bpm, dateAdded, art        sql.NullInt64
		bpmAnalyzed                                           sql.NullFloat64
	)
	if err := rows.Scan(&local, &origin, &uuid, &title, &artist, &album, &genre, &comment, &label, &fn,
		&key, &rating, &year, &length, &bpm, &bpmAnalyzed, &dateAdded, &path, &art); err != nil {
		return row{}, err
	}
	t := &library.Track{
		ID:    library.TrackID{Number: origin.Int64, Database: uuid.String},
		Title: title.String, Artist: artist.String, Album: album.String, Genre: genre.String,
		Comment: comment.String, Label: label.String, Filename: fn.String,
		Key:    keyOf(key),
		Rating: int(rating.Int64), Year: int(year.Int64), Length: int(length.Int64),
		Media: library.Media{Path: mediaPath(d.root, path.String)},
	}
	switch {
	case bpmAnalyzed.Valid:
		v := bpmAnalyzed.Float64
		t.BPM = &v
	case bpm.Valid:
		v := float64(bpm.Int64)
		t.BPM = &v
	}
	if dateAdded.Valid {
		t.DateAdded = unixTime(dateAdded.Int64)
	}
	if art.Valid {
		t.ArtworkID = fmt.Sprint(art.Int64)
	}
	return row{local: local, track: t}, nil
}

// keyOf maps Track.key: NULL is NoKey ("8B" on the wire), -1 UnnamedKey
// (""), anything else as stored (outside 0..23 also "").
func keyOf(k sql.NullInt64) library.Key {
	switch {
	case !k.Valid:
		return library.NoKey
	case k.Int64 == -1:
		return library.UnnamedKey
	}
	return library.Key(k.Int64)
}

// lookup finds the row of a track id: (originTrackId, originDatabaseUuid),
// compared exactly like Engine DJ's SQL.
func (d *DB) lookup(ctx context.Context, id library.TrackID) (row, error) {
	r, err := d.scanTrack(d.sql.QueryRowContext(ctx, `SELECT `+trackColumns+trackFrom+
		` WHERE Track.originTrackId = ? AND Track.originDatabaseUuid = ?`, id.Number, id.Database))
	if errors.Is(err, sql.ErrNoRows) {
		return row{}, library.ErrNotFound
	}
	return r, err
}

// Track returns one track by its origin id.
func (d *DB) Track(ctx context.Context, id library.TrackID) (*library.Track, error) {
	r, err := d.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.track, nil
}

type identity struct {
	n    int64
	uuid string
}

// identities runs a track query and returns the (originTrackId,
// originDatabaseUuid) pairs in result order.
func (d *DB) identities(ctx context.Context, q *trackQuery) ([]identity, error) {
	q.zone = d.zone
	stmt, binds, err := q.sql("Track.originTrackId, Track.originDatabaseUuid", q.sorts)
	if err != nil {
		return nil, err
	}
	rows, err := d.sql.QueryContext(ctx, stmt, binds...)
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	defer rows.Close()
	var out []identity
	for rows.Next() {
		var n sql.NullInt64
		var u sql.NullString
		if err := rows.Scan(&n, &u); err != nil {
			return nil, fmt.Errorf("enginedb: %w", err)
		}
		out = append(out, identity{n.Int64, u.String})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	return out, nil
}

// tracksFor loads the rows of identities, keeping their order; identities
// without a row are skipped (Engine DJ's per-track query finds none).
func (d *DB) tracksFor(ctx context.Context, ids []identity) ([]*library.Track, error) {
	byID := make(map[identity]*library.Track, len(ids))
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		part := ids[start:min(start+chunk, len(ids))]
		args := make([]any, len(part))
		marks := make([]string, len(part))
		for i, id := range part {
			args[i], marks[i] = id.n, "?"
		}
		rows, err := d.sql.QueryContext(ctx, `SELECT `+trackColumns+trackFrom+
			` WHERE Track.originTrackId IN (`+strings.Join(marks, ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("enginedb: %w", err)
		}
		for rows.Next() {
			r, err := d.scanTrack(rows)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("enginedb: %w", err)
			}
			key := identity{r.track.ID.Number, r.track.ID.Database}
			if _, dup := byID[key]; !dup {
				byID[key] = r.track
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("enginedb: %w", err)
		}
	}
	out := make([]*library.Track, 0, len(ids))
	for _, id := range ids {
		if t, ok := byID[id]; ok {
			out = append(out, t)
		}
	}
	return out, nil
}

// run executes a track query and loads its tracks.
func (d *DB) run(ctx context.Context, q *trackQuery) ([]*library.Track, error) {
	ids, err := d.identities(ctx, q)
	if err != nil {
		return nil, err
	}
	return d.tracksFor(ctx, ids)
}

var _ interface {
	library.Library
	library.Writer
	library.TrackQuerier
	library.Searcher
	library.FilterProvider
	library.MediaStater
} = (*DB)(nil)

func unixTime(sec int64) time.Time { return time.Unix(sec, 0).UTC() }
