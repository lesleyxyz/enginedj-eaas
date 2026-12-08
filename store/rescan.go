package store

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"enginedj-eaas/library"
)

// RescanResult summarises a Rescan.
type RescanResult struct {
	Checked   int         `json:"checked"`
	Updated   int         `json:"updated"`   // files that changed (or came back) and were read again
	Missing   int         `json:"missing"`   // tracks whose file is gone or empty
	Recovered int         `json:"recovered"` // of Updated: files that were missing before
	Failed    []FileIssue `json:"failed,omitempty"`
}

// knownFile is what Rescan compares a track's file with.
type knownFile struct {
	id          int64
	path        string
	size, mtime int64
	missing     bool
}

// Rescan checks the file of every track. A file whose size or modification
// time changed, or that is back after being missing, is read again like a
// re-import (tags, length, artwork; rating, analysis, cues and playlists
// stay). A file that is gone, empty or no longer a regular file marks its
// track missing: players still list it, but loading it fails with "Could
// not locate track" as with Engine DJ. A file that cannot be read is listed
// in Failed. Watchers hear about every track whose metadata changed or
// that went missing or came back.
//
// Rescan stops early when ctx ends or the store is closed (ErrClosed); the
// result covers the files done.
func (s *Store) Rescan(ctx context.Context) (RescanResult, error) {
	var res RescanResult
	if err := s.stopped(ctx); err != nil {
		return res, err
	}
	known, err := s.knownFiles(ctx)
	if err != nil {
		return res, err
	}
	b := newBatch(s)
	defer b.flush(ctx)
	for _, k := range known {
		if err := s.stopped(ctx); err != nil {
			return res, err
		}
		res.Checked++
		info, err := os.Stat(k.path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			res.Missing++
			if !k.missing {
				if err := s.markMissing(ctx, k.id, &b); err != nil {
					res.Failed = append(res.Failed, FileIssue{k.path, err.Error()})
				}
			}
			continue
		}
		if !k.missing && info.Size() == k.size && info.ModTime().UnixNano() == k.mtime {
			continue
		}
		var changed bool
		m, err := s.readFile(ctx, k.path)
		if err == nil {
			err = s.write(ctx, func(tx *sql.Tx) (err error) {
				changed, err = s.updateTrackFile(ctx, tx, k.id, m)
				return err
			})
		}
		switch {
		case errors.Is(err, library.ErrNotFound): // removed meanwhile
			continue
		case err != nil:
			if err := s.stopped(ctx); err != nil {
				return res, err
			}
			res.Failed = append(res.Failed, FileIssue{k.path, err.Error()})
			continue
		}
		res.Updated++
		if k.missing {
			res.Recovered++
		}
		if changed || k.missing {
			var c changeSet
			c.track(s.trackID(k.id))
			b.add(ctx, &c)
		}
	}
	return res, nil
}

// knownFiles lists the files of every track.
func (s *Store) knownFiles(ctx context.Context) ([]knownFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, path, size, mtime, missing FROM track ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []knownFile
	for rows.Next() {
		var k knownFile
		if err := rows.Scan(&k.id, &k.path, &k.size, &k.mtime, &k.missing); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// markMissing flags a track whose file is gone.
func (s *Store) markMissing(ctx context.Context, id int64, b *batch) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE track SET missing = 1 WHERE id = ?`, id)
		return err
	})
	if err == nil {
		var c changeSet
		c.track(s.trackID(id))
		b.add(ctx, &c)
	}
	return err
}
