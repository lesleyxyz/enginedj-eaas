package synth

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"strings"
)

// Fixed timestamps keep the rows deterministic.
const (
	createdAt  = 1700000000
	editedAt   = 1700000000
	listEdited = "2023-11-14 22:13:20"
)

// Populate inserts lib into db, an Engine library database (schema 3.x) that
// Engine DJ created and that is still empty. root is the "Engine Library"
// folder (used for AbsoluteMarker paths). Engine DJ must not be running.
// Rows go through Engine DJ's own triggers, so they look like rows it wrote.
func Populate(ctx context.Context, db *sql.DB, root string, lib *Library) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()
	var uuid string
	if err := tx.QueryRowContext(ctx, `SELECT uuid FROM Information`).Scan(&uuid); err != nil {
		return fmt.Errorf("synth: reading Information.uuid: %w", err)
	}
	for _, table := range []string{"Track", "Playlist", "PlaylistEntity", "Smartlist", "AlbumArt"} {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("synth: table %s is not empty (%d rows); start from a fresh library", table, n)
		}
	}

	for _, a := range lib.Art {
		var blob any
		if a.Blob != nil {
			blob = a.Blob
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO AlbumArt (id, hash, albumArt) VALUES (?, ?, ?)`, a.ID, a.Hash, blob); err != nil {
			return fmt.Errorf("synth: album art %d: %w", a.ID, err)
		}
	}

	rootSlash := strings.ReplaceAll(root, `\`, "/")
	for _, t := range lib.Tracks {
		if err := insertTrack(ctx, tx, uuid, rootSlash, t); err != nil {
			return fmt.Errorf("synth: track %d: %w", t.ID, err)
		}
	}

	if err := insertPlaylists(ctx, tx, uuid, 0, lib.Playlists); err != nil {
		return err
	}
	if err := linkPlaylists(ctx, tx, 0, lib.Playlists); err != nil {
		return err
	}
	if err := insertSmartlists(ctx, tx, lib); err != nil {
		return err
	}
	return tx.Commit()
}

func insertTrack(ctx context.Context, tx *sql.Tx, uuid, root string, t Track) error {
	var p string
	if t.Path != nil {
		p = strings.ReplaceAll(*t.Path, AbsoluteMarker, root)
	}
	filename := path.Base(strings.ReplaceAll(p, `\`, "/"))
	size := int64(0)
	if t.File != "" && !t.emptyFile() {
		size = int64(44 + 2*t.Samples)
	}
	var originDB, originID any
	switch {
	case t.OriginDB != "":
		originDB, originID = t.OriginDB, t.OriginID
	case t.OriginID != 0:
		originDB, originID = uuid, t.OriginID
	}
	var albumArt any
	if t.ArtID != nil {
		albumArt = "image://planck/0"
	}
	var pathArg any
	if t.Path != nil {
		pathArg = p
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO Track (
		id, playOrder, length, bpm, year, path, filename, bitrate, bpmAnalyzed, albumArtId, fileBytes,
		title, artist, album, genre, comment, label, composer, remixer, key, rating, albumArt,
		timeLastPlayed, isPlayed, fileType, isAnalyzed, dateCreated, dateAdded, isAvailable,
		isMetadataOfPackedTrackChanged, isPerfomanceDataOfPackedTrackChanged, playedIndicator,
		isMetadataImported, pdbImportKey, streamingSource, uri, isBeatGridLocked,
		originDatabaseUuid, originTrackId, streamingFlags, explicitLyrics, lastEditTime)
		VALUES (?, NULL, ?, ?, ?, ?, ?, 705, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		NULL, 0, ?, ?, ?, ?, ?, 0, 0, NULL, 1, 0, NULL, NULL, 0, ?, ?, 0, 0, ?)`,
		t.ID, t.Length, t.BPM, t.Year, pathArg, filename, t.BPMAnalyzed, t.ArtID, size,
		t.Title, t.Artist, t.Album, t.Genre, t.Comment, t.Label, t.Composer, t.Remixer, t.Key, t.Rating, albumArt,
		t.FileType, t.Analyzed, createdAt, t.DateAdded, t.Available,
		originDB, originID, editedAt)
	if err != nil {
		return err
	}
	if t.Perf == nil {
		return nil
	}
	blob := func(b []byte) any {
		if b == nil {
			return nil
		}
		return b
	}
	pf := t.Perf
	_, err = tx.ExecContext(ctx, `UPDATE PerformanceData SET trackData = ?, overviewWaveFormData = ?, beatData = ?,
		quickCues = ?, loops = ?, thirdPartySourceId = ?, activeOnLoadLoops = ? WHERE trackId = ?`,
		blob(pf.TrackData), blob(pf.Overview), blob(pf.BeatData), blob(pf.QuickCues), blob(pf.Loops),
		pf.ThirdPartySourceID, pf.ActiveOnLoadLoops, t.ID)
	if err != nil {
		return err
	}
	// The PerformanceData trigger stamps Track.lastEditTime with the clock.
	_, err = tx.ExecContext(ctx, `UPDATE Track SET lastEditTime = ? WHERE id = ?`, editedAt, t.ID)
	return err
}

// insertPlaylists inserts the lists parent-first with unique placeholder
// nextListId values (so Engine DJ's insert triggers leave them alone) and
// their entities; linkPlaylists then sets the real sibling order.
func insertPlaylists(ctx context.Context, tx *sql.Tx, uuid string, parent int64, lists []Playlist) error {
	for _, p := range lists {
		_, err := tx.ExecContext(ctx, `INSERT INTO Playlist (id, title, parentListId, isPersisted, nextListId, lastEditTime, isExplicitlyExported)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, p.ID, p.Title, parent, p.Persisted, -(1000 + p.ID), listEdited, p.Exported)
		if err != nil {
			return fmt.Errorf("synth: playlist %d: %w", p.ID, err)
		}
		// Entity ids run against the list order so that order must come
		// from the nextEntityId chain.
		ids := make([]int64, len(p.Entries))
		for i := range p.Entries {
			ids[i] = p.ID*100 + int64(len(p.Entries)-i)
		}
		for i, e := range p.Entries {
			next := int64(0)
			if i+1 < len(ids) {
				next = ids[i+1]
			}
			db := e.DB
			if db == "" {
				db = uuid
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO PlaylistEntity (id, listId, trackId, databaseUuid, nextEntityId, membershipReference)
				VALUES (?, ?, ?, ?, ?, ?)`, ids[i], p.ID, e.TrackID, db, next, e.Membership)
			if err != nil {
				return fmt.Errorf("synth: playlist %d entry %d: %w", p.ID, i, err)
			}
		}
		if err := insertPlaylists(ctx, tx, uuid, p.ID, p.Children); err != nil {
			return err
		}
	}
	return nil
}

func linkPlaylists(ctx context.Context, tx *sql.Tx, parent int64, lists []Playlist) error {
	for i, p := range lists {
		next := int64(0)
		if i+1 < len(lists) {
			next = lists[i+1].ID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE Playlist SET nextListId = ? WHERE id = ?`, next, p.ID); err != nil {
			return fmt.Errorf("synth: linking playlist %d: %w", p.ID, err)
		}
		if err := linkPlaylists(ctx, tx, p.ID, p.Children); err != nil {
			return err
		}
	}
	return nil
}

// playlistPath returns the PlaylistPath view's path ("A;B;") of a playlist.
func playlistPath(lists []Playlist, id int64, prefix string) (string, bool) {
	for _, p := range lists {
		here := prefix + p.Title + ";"
		if p.ID == id {
			return here, true
		}
		if s, ok := playlistPath(p.Children, id, here); ok {
			return s, true
		}
	}
	return "", false
}

func insertSmartlists(ctx context.Context, tx *sql.Tx, lib *Library) error {
	for _, s := range lib.Smartlists {
		parent := ""
		if s.Parent != 0 {
			p, ok := playlistPath(lib.Playlists, s.Parent, "")
			if !ok {
				return fmt.Errorf("synth: smartlist %s: unknown parent %d", s.UUID, s.Parent)
			}
			parent = p
		}
		nextPath, nextUUID := "", ""
		if s.Before != "" {
			if p, ok := playlistPath(lib.Playlists, parseID(s.Before), ""); ok && parseID(s.Before) != 0 {
				nextPath = p
			} else {
				nextUUID = s.Before
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO Smartlist (listUuid, title, parentPlaylistPath, nextPlaylistPath, nextListUuid, rules, lastEditTime)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, s.UUID, s.Title, parent, nextPath, nextUUID, s.Rules, listEdited)
		if err != nil {
			return fmt.Errorf("synth: smartlist %s: %w", s.UUID, err)
		}
	}
	return nil
}

func parseID(s string) int64 {
	var v int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		v = v*10 + int64(c-'0')
	}
	return v
}
