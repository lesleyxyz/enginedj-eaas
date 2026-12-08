package enginedb

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"enginedj-eaas/library"
)

// GetLibrary's playlist query (FUN_140e30780, single database): the
// sibling chains walked from their last list (nextListId = 0) up, only
// persisted lists.
const playlistSQL = `WITH OrderedList AS (
	SELECT id, title, parentListId, isExplicitlyExported, 1 AS Position FROM Playlist
	WHERE nextListId = 0
	UNION ALL
	SELECT c.id, c.title, c.parentListId, c.isExplicitlyExported, l.Position + 1 FROM Playlist c
	INNER JOIN OrderedList l ON c.nextListId = l.id
)
, PlaylistPersist AS (
	SELECT id, isPersisted FROM main.Playlist
)
SELECT OrderedList.id, title, parentListId, sum(isPersisted) AS allPersistCount, isExplicitlyExported
FROM OrderedList
LEFT JOIN PlaylistPersist
ON PlaylistPersist.id = OrderedList.id
GROUP BY (PlaylistPersist.id)
HAVING allPersistCount > 0
ORDER BY Position ASC`

// The smartlist query (FUN_140e11000): chains walked from their last
// smartlist (an empty nextListUuid), parents and "next" playlists resolved
// through the PlaylistPath view.
const smartlistSQL = `WITH OrderedSList AS (
	SELECT listUuid, nextListUuid, 1 AS Position FROM Smartlist WHERE nextListUuid = ''
	UNION ALL
	SELECT data.listUuid, data.nextListUuid, recursive.Position + 1 FROM Smartlist data
	INNER JOIN OrderedSList recursive ON data.nextListUuid = recursive.listUuid
)
SELECT Smartlist.listUuid, Smartlist.title, Smartlist.parentPlaylistPath, parent.id as parentId,
	Smartlist.nextListUuid, next.id as nextListId, Smartlist.rules
FROM OrderedSList INNER JOIN Smartlist USING(listUuid)
LEFT JOIN PlaylistPath as parent ON parentPlaylistPath = parent.path
LEFT JOIN PlaylistPath as next ON nextPlaylistPath = next.path
ORDER BY (OrderedSList.nextListUuid = '') DESC, OrderedSList.Position ASC`

type smartRow struct {
	id, title string
	parent    int64
	next      string // decimal playlist id or smartlist uuid
}

// Playlists returns the tree as Engine DJ's GetLibrary builds it: each
// parent's playlists in UI order (the query lists them last-first), then
// each smartlist inserted before the sibling it names as next (appended when
// there is none). Unpersisted lists and their subtrees are left out;
// smartlists whose chain does not end in an empty nextListUuid are not listed at all.
func (d *DB) Playlists(ctx context.Context) ([]*library.Playlist, error) {
	byParent := map[int64][]*library.Playlist{}
	rows, err := d.sql.QueryContext(ctx, playlistSQL)
	if err != nil {
		return nil, fmt.Errorf("enginedb: playlists: %w", err)
	}
	ids := map[*library.Playlist]int64{}
	for rows.Next() {
		var id, parent, persisted, exported sql.NullInt64
		var title sql.NullString
		if err := rows.Scan(&id, &title, &parent, &persisted, &exported); err != nil {
			rows.Close()
			return nil, fmt.Errorf("enginedb: playlists: %w", err)
		}
		if !id.Valid || !title.Valid || !parent.Valid || !persisted.Valid || !exported.Valid {
			continue // Engine DJ skips rows with a NULL column
		}
		p := &library.Playlist{ID: strconv.FormatInt(id.Int64, 10), Title: title.String, Type: library.PlayList}
		ids[p] = id.Int64
		byParent[parent.Int64] = append(byParent[parent.Int64], p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("enginedb: playlists: %w", err)
	}

	var smart []smartRow
	rows, err = d.sql.QueryContext(ctx, smartlistSQL)
	if err != nil {
		return nil, fmt.Errorf("enginedb: smartlists: %w", err)
	}
	for rows.Next() {
		var uuid, title, parentPath, nextUUID, rules sql.NullString
		var parentID, nextID sql.NullInt64
		if err := rows.Scan(&uuid, &title, &parentPath, &parentID, &nextUUID, &nextID, &rules); err != nil {
			rows.Close()
			return nil, fmt.Errorf("enginedb: smartlists: %w", err)
		}
		if !uuid.Valid || !title.Valid || !rules.Valid {
			rows.Close()
			return nil, fmt.Errorf("enginedb: smartlist with a NULL uuid, title or rules")
		}
		s := smartRow{id: uuid.String, title: title.String, parent: parentID.Int64, next: nextUUID.String}
		if nextID.Valid {
			s.next = strconv.FormatInt(nextID.Int64, 10)
		}
		smart = append(smart, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("enginedb: smartlists: %w", err)
	}

	visited := map[int64]bool{}
	var build func(parent int64) []*library.Playlist
	build = func(parent int64) []*library.Playlist {
		if visited[parent] {
			return nil // a parent cycle in a damaged database
		}
		visited[parent] = true
		lists := byParent[parent]
		out := make([]*library.Playlist, 0, len(lists))
		for i := len(lists) - 1; i >= 0; i-- {
			p := lists[i]
			p.Children = build(ids[p])
			out = append(out, p)
		}
		for _, s := range smart {
			if s.parent != parent {
				continue
			}
			node := &library.Playlist{ID: s.id, Title: s.title, Type: library.SmartList}
			at := len(out)
			for i, sib := range out {
				if sib.ID == s.next {
					at = i
					break
				}
			}
			out = append(out[:at], append([]*library.Playlist{node}, out[at:]...)...)
		}
		return out
	}
	return build(0), nil
}
