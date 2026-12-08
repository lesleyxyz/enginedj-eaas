package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"enginedj-eaas/library"
)

// listRow is a playlist or smartlist row.
type listRow struct {
	id     int64
	uuid   sql.NullString // smartlists
	kind   library.ListType
	parent sql.NullInt64
	title  string
}

// publicID is the id players and callers use: the decimal row id of a
// playlist, the UUID of a smartlist.
func (r listRow) publicID() string {
	if r.kind == library.SmartList {
		return r.uuid.String
	}
	return strconv.FormatInt(r.id, 10)
}

const listColumns = `id, uuid, kind, parent_id, title`

func scanList(sc scanner) (listRow, error) {
	var r listRow
	err := sc.Scan(&r.id, &r.uuid, &r.kind, &r.parent, &r.title)
	return r, err
}

// findList resolves a public id: decimal ids name playlists, UUIDs
// smartlists.
func findList(ctx context.Context, q querier, id string) (listRow, error) {
	var row *sql.Row
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		row = q.QueryRowContext(ctx, `SELECT `+listColumns+` FROM list WHERE id = ? AND kind = 1`, n)
	} else {
		row = q.QueryRowContext(ctx, `SELECT `+listColumns+` FROM list WHERE uuid = ? AND kind = 2`, strings.ToLower(id))
	}
	r, err := scanList(row)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("store: playlist %q: %w", id, library.ErrNotFound)
	}
	return r, err
}

// findPlaylist is findList restricted to plain playlists.
func findPlaylist(ctx context.Context, q querier, id string) (listRow, error) {
	r, err := findList(ctx, q, id)
	if err == nil && r.kind != library.PlayList {
		return r, fmt.Errorf("%w: %q is a smartlist", ErrInvalid, id)
	}
	return r, err
}

// parentRow resolves a parent id for creating or moving a list: "" is the
// root (NULL); smartlists cannot hold lists.
func parentRow(ctx context.Context, q querier, parentID string) (sql.NullInt64, error) {
	if parentID == "" {
		return sql.NullInt64{}, nil
	}
	p, err := findPlaylist(ctx, q, parentID)
	if err != nil {
		return sql.NullInt64{}, err
	}
	return sql.NullInt64{Int64: p.id, Valid: true}, nil
}

// loadLists returns every list in sibling order.
func loadLists(ctx context.Context, q querier) ([]listRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+listColumns+` FROM list ORDER BY parent_id, position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []listRow
	for rows.Next() {
		r, err := scanList(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// childrenOf groups lists by parent (0 = the root), keeping sibling order.
func childrenOf(lists []listRow) map[int64][]listRow {
	out := map[int64][]listRow{}
	for _, l := range lists {
		out[l.parent.Int64] = append(out[l.parent.Int64], l)
	}
	return out
}

// Playlists returns the playlist tree in display order, playlists and
// smartlists interleaved.
func (s *Store) Playlists(ctx context.Context) ([]*library.Playlist, error) {
	lists, err := loadLists(ctx, s.db)
	if err != nil {
		return nil, err
	}
	children := childrenOf(lists)
	var build func(parent int64) []*library.Playlist
	build = func(parent int64) []*library.Playlist {
		var out []*library.Playlist
		for _, l := range children[parent] {
			p := &library.Playlist{ID: l.publicID(), Title: l.title, Type: l.kind}
			if l.kind == library.PlayList {
				p.Children = build(l.id)
			}
			out = append(out, p)
		}
		return out
	}
	return build(0), nil
}

// PlaylistTracks returns a playlist's tracks in playlist order followed by
// those of its sub-playlists (depth first, in display order). Unknown ids
// give an empty list.
func (s *Store) PlaylistTracks(ctx context.Context, playlistID string) ([]library.TrackID, error) {
	n, err := strconv.ParseInt(playlistID, 10, 64)
	if err != nil {
		return nil, nil
	}
	var out []library.TrackID
	err = s.read(ctx, func(tx *sql.Tx) error {
		lists, err := loadLists(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(lists, func(l listRow) bool { return l.id == n && l.kind == library.PlayList }) {
			return nil
		}
		children := childrenOf(lists)
		visited := map[int64]bool{} // a damaged tree must not loop
		var walk func(id int64) error
		walk = func(id int64) error {
			if visited[id] {
				return nil
			}
			visited[id] = true
			members, err := playlistMembers(ctx, tx, id)
			if err != nil {
				return err
			}
			for _, m := range members {
				out = append(out, s.trackID(m))
			}
			for _, c := range children[id] {
				if c.kind == library.PlayList {
					if err := walk(c.id); err != nil {
						return err
					}
				}
			}
			return nil
		}
		return walk(n)
	})
	return out, err
}

// playlistMembers returns a playlist's own tracks in order.
func playlistMembers(ctx context.Context, q querier, list int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT track_id FROM list_track WHERE list_id = ? ORDER BY position, track_id`, list)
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

// CreatePlaylist adds a playlist holding tracks (none: an empty one;
// duplicates keep their first position) at the end of parentID's children
// ("" for the root) and returns its id. It is created only if every track
// is in the library (library.ErrNotFound otherwise).
func (s *Store) CreatePlaylist(ctx context.Context, parentID, title string, tracks ...library.TrackID) (string, error) {
	title, err := listTitle(title)
	if err != nil {
		return "", err
	}
	changes := changeSet{hierarchy: true}
	var id int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		parent, err := parentRow(ctx, tx, parentID)
		if err != nil {
			return err
		}
		numbers, err := s.existingTracks(ctx, tx, tracks)
		if err != nil {
			return err
		}
		if id, err = insertList(ctx, tx, library.PlayList, "", parent, title, ""); err != nil {
			return err
		}
		if added, err := appendMembers(ctx, tx, id, numbers); err != nil || added == 0 {
			return err
		}
		return listChanged(ctx, tx, &changes, id)
	})
	if err != nil {
		return "", err
	}
	s.publish(&changes)
	return strconv.FormatInt(id, 10), nil
}

// insertList appends a list to its parent's children.
func insertList(ctx context.Context, tx *sql.Tx, kind library.ListType, uuid string, parent sql.NullInt64, title, rules string) (int64, error) {
	var (
		uuidValue  = sql.NullString{String: uuid, Valid: uuid != ""}
		rulesValue = sql.NullString{String: rules, Valid: kind == library.SmartList}
	)
	res, err := tx.ExecContext(ctx, `INSERT INTO list (uuid, kind, parent_id, position, title, rules)
		VALUES (?, ?, ?, (SELECT COALESCE(MAX(position), -1) + 1 FROM list WHERE parent_id IS ?), ?, ?)`,
		uuidValue, int(kind), parent, parent, title, rulesValue)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func listTitle(title string) (string, error) {
	if title = strings.TrimSpace(title); title == "" {
		return "", fmt.Errorf("%w: empty title", ErrInvalid)
	}
	return title, nil
}

// RenamePlaylist changes the title of a playlist or smartlist.
func (s *Store) RenamePlaylist(ctx context.Context, id, title string) error {
	title, err := listTitle(title)
	if err != nil {
		return err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		l, err := findList(ctx, tx, id)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE list SET title = ? WHERE id = ?`, title, l.id)
		return err
	})
	if err == nil {
		s.publish(&changeSet{hierarchy: true})
	}
	return err
}

// MovePlaylist moves a playlist or smartlist under parentID ("" for the
// root), before its child beforeID ("" for the end). Moving a list before
// itself keeps its place.
func (s *Store) MovePlaylist(ctx context.Context, id, parentID, beforeID string) error {
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		l, err := findList(ctx, tx, id)
		if err != nil {
			return err
		}
		parent, err := parentRow(ctx, tx, parentID)
		if err != nil {
			return err
		}
		if parent.Valid {
			chain, err := ancestry(ctx, tx, parent.Int64)
			if err != nil {
				return err
			}
			if slices.Contains(chain, l.id) {
				return fmt.Errorf("%w: cannot move playlist %q into itself", ErrInvalid, id)
			}
		}
		siblings, err := siblingIDs(ctx, tx, parent, l.id)
		if err != nil {
			return err
		}
		playlistsBefore, err := playlistChildren(ctx, tx, parent)
		if err != nil {
			return err
		}
		at := len(siblings)
		if beforeID != "" {
			before, err := findList(ctx, tx, beforeID)
			if err != nil {
				return err
			}
			switch {
			case before.id == l.id && l.parent == parent:
				return nil // already in place
			case before.id == l.id || before.parent != parent:
				return fmt.Errorf("%w: %q is not a child of the target", ErrInvalid, beforeID)
			}
			at = slices.Index(siblings, before.id)
		}
		siblings = slices.Insert(siblings, at, l.id)
		for pos, sib := range siblings {
			if _, err := tx.ExecContext(ctx, `UPDATE list SET parent_id = ?, position = ? WHERE id = ?`, parent, pos, sib); err != nil {
				return err
			}
		}
		changes.hierarchy = true
		if l.kind != library.PlayList {
			return nil // smartlists are not part of a folder's tracks
		}
		// Folders list their descendants' tracks in display order: both
		// sides of a move changed, and so did a folder whose playlists
		// were reordered.
		affected := []sql.NullInt64{l.parent, parent}
		if l.parent == parent {
			playlistsAfter, err := playlistChildren(ctx, tx, parent)
			if err != nil {
				return err
			}
			if slices.Equal(playlistsBefore, playlistsAfter) {
				affected = nil
			}
		}
		for _, p := range affected {
			if p.Valid {
				if err := listChanged(ctx, tx, &changes, p.Int64); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// siblingIDs lists the children of parent in order, without exclude.
func siblingIDs(ctx context.Context, q querier, parent sql.NullInt64, exclude int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM list WHERE parent_id IS ? AND id != ? ORDER BY position, id`, parent, exclude)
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

// playlistChildren lists the plain playlists among parent's children in
// display order: the order in which a folder lists their tracks.
func playlistChildren(ctx context.Context, q querier, parent sql.NullInt64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM list WHERE parent_id IS ? AND kind = 1 ORDER BY position, id`, parent)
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

// ancestry returns a list's id followed by its ancestors' ids.
func ancestry(ctx context.Context, q querier, id int64) ([]int64, error) {
	var out []int64
	for len(out) < 10000 {
		out = append(out, id)
		var parent sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT parent_id FROM list WHERE id = ?`, id).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !parent.Valid {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		id = parent.Int64
	}
	return out, fmt.Errorf("store: playlist tree too deep")
}

// listChanged records that a playlist's members changed, which changes
// the listings of all its ancestors too.
func listChanged(ctx context.Context, q querier, c *changeSet, id int64) error {
	chain, err := ancestry(ctx, q, id)
	for _, l := range chain {
		c.list(strconv.FormatInt(l, 10))
	}
	return err
}

// DeletePlaylist deletes a playlist with everything below it, or a
// smartlist.
func (s *Store) DeletePlaylist(ctx context.Context, id string) error {
	changes := changeSet{hierarchy: true}
	err := s.write(ctx, func(tx *sql.Tx) error {
		l, err := findList(ctx, tx, id)
		if err != nil {
			return err
		}
		if l.kind == library.PlayList && l.parent.Valid {
			if err := listChanged(ctx, tx, &changes, l.parent.Int64); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM list WHERE id = ?`, l.id)
		return err
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// SetPlaylistTracks replaces a playlist's tracks (duplicates keep their
// first position).
func (s *Store) SetPlaylistTracks(ctx context.Context, id string, tracks []library.TrackID) error {
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		l, err := findPlaylist(ctx, tx, id)
		if err != nil {
			return err
		}
		numbers, err := s.existingTracks(ctx, tx, tracks)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM list_track WHERE list_id = ?`, l.id); err != nil {
			return err
		}
		for pos, n := range numbers {
			if _, err := tx.ExecContext(ctx, `INSERT INTO list_track (list_id, track_id, position) VALUES (?, ?, ?)`, l.id, n, pos); err != nil {
				return err
			}
		}
		return listChanged(ctx, tx, &changes, l.id)
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// AddToPlaylist appends tracks to a playlist; tracks already in it stay
// where they are.
func (s *Store) AddToPlaylist(ctx context.Context, id string, tracks ...library.TrackID) error {
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		l, err := findPlaylist(ctx, tx, id)
		if err != nil {
			return err
		}
		numbers, err := s.existingTracks(ctx, tx, tracks)
		if err != nil {
			return err
		}
		added, err := appendMembers(ctx, tx, l.id, numbers)
		if err != nil || added == 0 {
			return err
		}
		return listChanged(ctx, tx, &changes, l.id)
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// appendMembers adds tracks at the end of a playlist, skipping members.
func appendMembers(ctx context.Context, tx *sql.Tx, list int64, tracks []int64) (int, error) {
	var next int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM list_track WHERE list_id = ?`, list).Scan(&next); err != nil {
		return 0, err
	}
	added := 0
	for _, n := range tracks {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO list_track (list_id, track_id, position) VALUES (?, ?, ?)`, list, n, next)
		if err != nil {
			return added, err
		}
		if k, _ := res.RowsAffected(); k == 1 {
			next++
			added++
		}
	}
	return added, nil
}

// RemoveFromPlaylist removes tracks from a playlist (tracks not in it are
// ignored).
func (s *Store) RemoveFromPlaylist(ctx context.Context, id string, tracks ...library.TrackID) error {
	var changes changeSet
	err := s.write(ctx, func(tx *sql.Tx) error {
		l, err := findPlaylist(ctx, tx, id)
		if err != nil {
			return err
		}
		removed := int64(0)
		for _, t := range tracks {
			n, ok := s.trackNumber(t)
			if !ok {
				continue
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM list_track WHERE list_id = ? AND track_id = ?`, l.id, n)
			if err != nil {
				return err
			}
			k, _ := res.RowsAffected()
			removed += k
		}
		if removed == 0 {
			return nil
		}
		return listChanged(ctx, tx, &changes, l.id)
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// existingTracks maps track ids to row ids, dropping repeats; a track that
// is not in this library is an error.
func (s *Store) existingTracks(ctx context.Context, q querier, tracks []library.TrackID) ([]int64, error) {
	seen := map[int64]bool{}
	var out []int64
	for _, t := range tracks {
		n, ok := s.trackNumber(t)
		if ok && !seen[n] {
			err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM track WHERE id = ?)`, n).Scan(&ok)
			if err != nil {
				return nil, err
			}
		}
		if !ok {
			return nil, fmt.Errorf("store: track %q: %w", t.String(), library.ErrNotFound)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}
