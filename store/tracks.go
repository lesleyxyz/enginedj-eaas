package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"enginedj-eaas/library"
)

// TrackFile is a track together with what only the store knows about its
// file.
type TrackFile struct {
	Track   library.Track
	Path    string // absolute, in the operating system's form
	Missing bool   // the file was not found by the last Rescan
}

// trackColumns are the columns scanTrack reads, in order.
const trackColumns = `id, path, filename, size, missing, title, artist, album, genre, comment, label,
	composer, remixer, musical_key, rating, year, length, bpm, bpm_analyzed, date_added, artwork_id`

type scanner interface{ Scan(dest ...any) error }

func (s *Store) scanTrack(sc scanner) (TrackFile, error) {
	var (
		f              TrackFile
		t              = &f.Track
		number, added  int64
		key, artwork   sql.NullInt64
		bpm, analyzed  sql.NullFloat64
		missing        bool
		size, rating   int64
		year, duration int64
	)
	err := sc.Scan(&number, &f.Path, &t.Filename, &size, &missing, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Comment, &t.Label,
		&t.Composer, &t.Remixer, &key, &rating, &year, &duration, &bpm, &analyzed, &added, &artwork)
	if err != nil {
		return f, err
	}
	t.ID = s.trackID(number)
	t.Key = library.NoKey
	if key.Valid {
		t.Key = library.Key(key.Int64)
	}
	t.Rating, t.Year, t.Length = int(rating), int(year), int(duration)
	switch { // Engine: COALESCE(bpmAnalyzed, bpm)
	case analyzed.Valid:
		t.BPM = &analyzed.Float64
	case bpm.Valid:
		t.BPM = &bpm.Float64
	}
	if added > 0 {
		t.DateAdded = time.Unix(added, 0)
	}
	if artwork.Valid {
		t.ArtworkID = strconv.FormatInt(artwork.Int64, 10)
	}
	t.Media = library.Media{Path: announcedPath(f.Path), Size: size}
	f.Missing = missing
	return f, nil
}

// TrackFiles returns every track with its file details, in collection
// order.
func (s *Store) TrackFiles(ctx context.Context) ([]TrackFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+trackColumns+` FROM track ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrackFile
	for rows.Next() {
		f, err := s.scanTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Tracks returns every track of the collection in import order. Media.Size
// is the file size seen by the last import or rescan.
func (s *Store) Tracks(ctx context.Context) ([]*library.Track, error) {
	files, err := s.TrackFiles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*library.Track, len(files))
	for i := range files {
		out[i] = &files[i].Track
	}
	return out, nil
}

// Track returns one track or library.ErrNotFound. A track whose file is
// missing is still returned (Engine DJ lists such tracks and only fails to
// load them: OpenMedia reports the file as not found). Media.Size is the
// current size of the file when it can be read.
func (s *Store) Track(ctx context.Context, id library.TrackID) (*library.Track, error) {
	f, err := s.trackFile(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(f.Path); err == nil && info.Mode().IsRegular() {
		f.Track.Media.Size = info.Size()
	}
	return &f.Track, nil
}

func (s *Store) trackFile(ctx context.Context, q querier, id library.TrackID) (TrackFile, error) {
	n, ok := s.trackNumber(id)
	if !ok {
		return TrackFile{}, library.ErrNotFound
	}
	f, err := s.scanTrack(q.QueryRowContext(ctx, `SELECT `+trackColumns+` FROM track WHERE id = ?`, n))
	if errors.Is(err, sql.ErrNoRows) {
		return TrackFile{}, library.ErrNotFound
	}
	return f, err
}

// UpdateTrack edits a track's metadata: edit receives the current track
// and may change Title, Artist, Album, Genre, Comment, Label, Composer,
// Remixer, Key, Rating (0-100), Year and BPM. A new BPM replaces the
// analysed tempo too, so that it shows; a nil BPM clears both. Other fields
// are kept. Changed values are validated (ErrInvalid). edit runs inside the
// write transaction: it must not modify the store itself, and if it panics
// nothing is changed.
func (s *Store) UpdateTrack(ctx context.Context, id library.TrackID, edit func(*library.Track)) error {
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		f, err := s.trackFile(ctx, tx, id)
		if err != nil {
			return err
		}
		before := f.Track
		after := before
		if before.BPM != nil {
			bpm := *before.BPM
			after.BPM = &bpm
		}
		edit(&after)
		if !metadataChanged(&before, &after) {
			return nil
		}
		if err := validateEdit(&before, &after); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE track SET title = ?, artist = ?, album = ?, genre = ?, comment = ?, label = ?,
			composer = ?, remixer = ?, musical_key = ?, rating = ?, year = ? WHERE id = ?`,
			after.Title, after.Artist, after.Album, after.Genre, after.Comment, after.Label,
			after.Composer, after.Remixer, keyValue(after.Key), after.Rating, after.Year, id.Number)
		if err != nil {
			return err
		}
		if !sameBPM(before.BPM, after.BPM) {
			_, err = tx.ExecContext(ctx, `UPDATE track SET bpm = ?1,
				bpm_analyzed = CASE WHEN bpm_analyzed IS NULL THEN NULL ELSE ?1 END WHERE id = ?2`, bpmValue(after.BPM), id.Number)
			if err != nil {
				return err
			}
		}
		changes.track(s.trackID(id.Number))
		return s.smartlistsChanged(ctx, tx, &changes)
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// validateEdit checks the fields an edit changed.
func validateEdit(before, after *library.Track) error {
	switch {
	case after.Rating != before.Rating && (after.Rating < 0 || after.Rating > 100):
		return fmt.Errorf("%w: rating %d is outside 0-100", ErrInvalid, after.Rating)
	case after.Year != before.Year && (after.Year < 0 || after.Year > 9999):
		return fmt.Errorf("%w: year %d is outside 0-9999", ErrInvalid, after.Year)
	case after.Key != before.Key && after.Key != library.NoKey && (after.Key < 0 || after.Key > 23):
		return fmt.Errorf("%w: key %d is not an Engine key index", ErrInvalid, after.Key)
	case !sameBPM(before.BPM, after.BPM) && after.BPM != nil && !(*after.BPM > 0 && *after.BPM < 1000):
		return fmt.Errorf("%w: bpm %v is outside (0, 1000)", ErrInvalid, *after.BPM)
	}
	return nil
}

func metadataChanged(a, b *library.Track) bool {
	return a.Title != b.Title || a.Artist != b.Artist || a.Album != b.Album || a.Genre != b.Genre ||
		a.Comment != b.Comment || a.Label != b.Label || a.Composer != b.Composer || a.Remixer != b.Remixer ||
		a.Key != b.Key || a.Rating != b.Rating || a.Year != b.Year || !sameBPM(a.BPM, b.BPM)
}

func sameBPM(a, b *float64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// keyValue stores library.NoKey as NULL.
func keyValue(k library.Key) any {
	if k == library.NoKey {
		return nil
	}
	return int64(k)
}

// bpmValue stores an unknown or unusable tempo as NULL.
func bpmValue(bpm *float64) any {
	if bpm == nil || math.IsNaN(*bpm) || math.IsInf(*bpm, 0) {
		return nil
	}
	return *bpm
}

// RemoveTrack deletes a track from the collection and from every playlist
// (its file is left alone).
func (s *Store) RemoveTrack(ctx context.Context, id library.TrackID) error {
	n, ok := s.trackNumber(id)
	if !ok {
		return library.ErrNotFound
	}
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		lists, err := listsContaining(ctx, tx, n)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM track WHERE id = ?`, n)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return library.ErrNotFound
		}
		changes.list("0")
		for _, l := range lists {
			if err := listChanged(ctx, tx, &changes, l); err != nil {
				return err
			}
		}
		if err := s.smartlistsChanged(ctx, tx, &changes); err != nil {
			return err
		}
		return collectArtwork(ctx, tx)
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// listsContaining returns the playlists a track belongs to.
func listsContaining(ctx context.Context, q querier, track int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT list_id FROM list_track WHERE track_id = ? ORDER BY list_id`, track)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
