package enginedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"enginedj-eaas/library"
)

// Tracks returns the collection in Engine DJ's unsorted order.
func (d *DB) Tracks(ctx context.Context) ([]*library.Track, error) {
	return d.run(ctx, &trackQuery{})
}

// QueryTracks answers GetTracks with Engine DJ's SQL (library.TrackQuerier).
func (d *DB) QueryTracks(ctx context.Context, lq library.ListQuery) ([]*library.Track, error) {
	q := &trackQuery{filters: lq.Filters, sorts: lq.Sorts}
	switch {
	case lq.Type == library.SmartList:
		rules, err := d.smartlistRules(ctx, lq.ID)
		if err != nil {
			return nil, err
		}
		q.smart, q.rules, q.stems = true, rules, strings.Contains(rules, "stems")
	case lq.ID != "":
		n, err := strconv.ParseInt(lq.ID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("enginedb: playlist id %q: %w", lq.ID, err)
		}
		q.listID = n
	}
	return d.run(ctx, q)
}

// smartlistRules reads a smartlist's rules; a missing smartlist, a NULL
// title or NULL/empty rules is an error (Engine DJ: "Could not locate
// smartlist rules for list id").
func (d *DB) smartlistRules(ctx context.Context, id string) (string, error) {
	var title, rules sql.NullString
	err := d.sql.QueryRowContext(ctx, `SELECT title, rules FROM Smartlist WHERE listUuid = ?`, id).Scan(&title, &rules)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", library.ErrNotFound
	case err != nil:
		return "", fmt.Errorf("enginedb: %w", err)
	case !title.Valid || !rules.Valid || rules.String == "":
		return "", fmt.Errorf("enginedb: smartlist %s has no rules", id)
	}
	return rules.String, nil
}

// PlaylistTracks returns a playlist's tracks in playlist order (entities
// whose track is not in the library are skipped).
func (d *DB) PlaylistTracks(ctx context.Context, playlistID string) ([]library.TrackID, error) {
	n, err := strconv.ParseInt(playlistID, 10, 64)
	if err != nil || n <= 0 {
		return nil, nil
	}
	ids, err := d.identities(ctx, &trackQuery{listID: n, sorts: []library.Sort{{Column: library.ColumnPlaylistOrder}}})
	return trackIDs(ids), err
}

// SmartlistTracks evaluates a smartlist's rules.
func (d *DB) SmartlistTracks(ctx context.Context, smartlistID string) ([]library.TrackID, error) {
	rules, err := d.smartlistRules(ctx, smartlistID)
	if err != nil {
		return nil, err
	}
	ids, err := d.identities(ctx, &trackQuery{smart: true, rules: rules, stems: strings.Contains(rules, "stems")})
	return trackIDs(ids), err
}

func trackIDs(ids []identity) []library.TrackID {
	out := make([]library.TrackID, len(ids))
	for i, id := range ids {
		out[i] = library.TrackID{Number: id.n, Database: id.uuid}
	}
	return out
}

// SearchTracks answers SearchTracks with Engine DJ's SQL (library.Searcher):
// AND across words, OR across fields, SQLite LIKE '%word%'. A BPM field
// fails, as on a single-database Engine DJ.
func (d *DB) SearchTracks(ctx context.Context, sq library.SearchQuery) ([]*library.Track, error) {
	return d.run(ctx, &trackQuery{search: true, words: splitWords(sq.Text), fields: sq.Fields,
		filters: sq.Filters, sorts: sq.Sorts})
}

// SearchFilters answers GetSearchFilters (library.FilterProvider): five
// DISTINCT queries over the tracks matching the search, each ordered by
// its own column like Engine DJ (NULL and the empty string are separate entries; a NULL
// BPM is left out).
func (d *DB) SearchFilters(ctx context.Context, sq library.SearchQuery) (library.FilterOptions, error) {
	q := &trackQuery{search: true, words: splitWords(sq.Text), fields: sq.Fields, zone: d.zone}
	var opts library.FilterOptions
	text := func(col string, c library.Column) ([]string, error) {
		return d.filterValues(ctx, q, "Track."+col, c, func(v any) (string, bool) {
			s, _ := v.(string)
			return s, true
		})
	}
	var err error
	if opts.Genres, err = text("genre", library.ColumnGenre); err != nil {
		return opts, err
	}
	if opts.Artists, err = text("artist", library.ColumnArtist); err != nil {
		return opts, err
	}
	if opts.Albums, err = text("album", library.ColumnAlbum); err != nil {
		return opts, err
	}
	opts.BPMs, err = d.filterValues(ctx, q, combinedBPM+" as combinedBPM", library.ColumnBPM, func(v any) (string, bool) {
		n, ok := v.(int64)
		return strconv.FormatInt(n, 10), ok
	})
	if err != nil {
		return opts, err
	}
	opts.Keys, err = d.filterValues(ctx, q, "Track.key", library.ColumnKey, func(v any) (string, bool) {
		n, ok := v.(int64)
		if !ok || n < 0 || n > 23 {
			return "", true
		}
		return library.Key(n).Camelot(), true
	})
	return opts, err
}

func (d *DB) filterValues(ctx context.Context, q *trackQuery, col string, c library.Column, render func(any) (string, bool)) ([]string, error) {
	stmt, binds, err := q.sql(col, []library.Sort{{Column: c}})
	if err != nil {
		return nil, err
	}
	rows, err := d.sql.QueryContext(ctx, stmt, binds...)
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("enginedb: %w", err)
		}
		if s, ok := render(v); ok {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}
