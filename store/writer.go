package store

import (
	"context"
	"database/sql"
	"errors"
	"math"

	"enginedj-eaas/library"
)

// PerformanceData returns a track's analysis and annotations as players
// wrote them back, with the tempo Engine DJ reports (the analysed one, else
// the tagged one); nil, nil when there is none of it.
func (s *Store) PerformanceData(ctx context.Context, id library.TrackID) (*library.PerformanceData, error) {
	n, ok := s.trackNumber(id)
	if !ok {
		return nil, library.ErrNotFound
	}
	var (
		bpm     sql.NullFloat64
		hasPerf bool
		mask    sql.NullInt64
		p       library.PerformanceData
	)
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(t.bpm_analyzed, t.bpm), p.track_id IS NOT NULL, p.beat_grid, p.overview,
		p.overview_rgb, p.quick_cues, p.loops, p.active_on_load_loops
		FROM track t LEFT JOIN performance p ON p.track_id = t.id WHERE t.id = ?`, n).
		Scan(&bpm, &hasPerf, &p.BeatGrid, &p.OverviewWaveform, &p.OverviewWaveformRGB, &p.QuickCues, &p.Loops, &mask)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !hasPerf && !bpm.Valid {
		return nil, nil
	}
	if bpm.Valid {
		p.BPM = &bpm.Float64
	}
	p.ActiveOnLoadLoops = mask.Int64
	return &p, nil
}

// UpdateTrackAnalysis stores a tempo (when > 0) and/or key a player
// analysed. Watchers are not told: the server broadcasts PutEvents itself.
func (s *Store) UpdateTrackAnalysis(ctx context.Context, id library.TrackID, u library.AnalysisUpdate) error {
	n, ok := s.trackNumber(id)
	if !ok {
		return library.ErrNotFound
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTrack(ctx, tx, n); err != nil {
			return err
		}
		if u.BPM != nil && *u.BPM > 0 && !math.IsInf(*u.BPM, 0) {
			if _, err := tx.ExecContext(ctx, `UPDATE track SET bpm_analyzed = ? WHERE id = ?`, *u.BPM, n); err != nil {
				return err
			}
		}
		if u.Key != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE track SET musical_key = ? WHERE id = ?`, keyValue(*u.Key), n); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdatePerformanceData stores what a player wrote back with Engine DJ's
// rules (re/findings/13-putevents-perfdata-roundtrip.md): beat grid and
// overview only together (both non-empty, stored verbatim), the RGB
// overview whenever it is non-empty, quick cues, loops and the
// active-on-load mask always. Watchers are not told: the server broadcasts
// PutEvents itself.
func (s *Store) UpdatePerformanceData(ctx context.Context, id library.TrackID, u library.PerformanceUpdate) error {
	n, ok := s.trackNumber(id)
	if !ok {
		return library.ErrNotFound
	}
	var grid, overview, rgb any
	if len(u.BeatGrid) > 0 && len(u.OverviewWaveform) > 0 {
		grid, overview = u.BeatGrid, u.OverviewWaveform
	}
	if len(u.OverviewWaveformRGB) > 0 {
		rgb = u.OverviewWaveformRGB
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTrack(ctx, tx, n); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO performance
			(track_id, beat_grid, overview, overview_rgb, quick_cues, loops, active_on_load_loops)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (track_id) DO UPDATE SET
				beat_grid = COALESCE(excluded.beat_grid, beat_grid),
				overview = COALESCE(excluded.overview, overview),
				overview_rgb = COALESCE(excluded.overview_rgb, overview_rgb),
				quick_cues = excluded.quick_cues,
				loops = excluded.loops,
				active_on_load_loops = excluded.active_on_load_loops`,
			n, grid, overview, rgb, blob(u.QuickCues), blob(u.Loops), u.ActiveOnLoadLoops)
		return err
	})
}

func requireTrack(ctx context.Context, q querier, n int64) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM track WHERE id = ?)`, n).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return library.ErrNotFound
	}
	return nil
}

// blob stores empty byte slices as NULL.
func blob(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}
