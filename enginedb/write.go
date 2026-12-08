package enginedb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"enginedj-eaas/library"
)

// descriptiveColumns are the Track text columns Engine DJ's Track::save
// rewrites; it stores empty strings as NULL (live run 2: a metadata write on a track
// with empty strings left NULLs behind).
var descriptiveColumns = []string{"title", "artist", "album", "genre", "comment", "label", "composer", "remixer"}

// UpdateTrackAnalysis stores an analysed tempo and/or key the way Engine
// DJ's putTrackMetadata does: bpmAnalyzed when the BPM is positive, key as
// the number written (UnnamedKey is -1). Nothing is written when neither
// differs from what is stored (Track::save finds nothing dirty).
func (d *DB) UpdateTrackAnalysis(ctx context.Context, id library.TrackID, u library.AnalysisUpdate) error {
	if d.ro {
		return ErrReadOnly
	}
	d.write.Lock()
	defer d.write.Unlock()
	var local int64
	var bpm sql.NullFloat64
	var key sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `SELECT id, bpmAnalyzed, key FROM Track WHERE originTrackId = ? AND originDatabaseUuid = ?`,
		id.Number, id.Database).Scan(&local, &bpm, &key)
	if err == sql.ErrNoRows {
		return library.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("enginedb: %w", err)
	}
	dirty := false
	if u.BPM != nil && *u.BPM > 0 && (!bpm.Valid || bpm.Float64 != *u.BPM) {
		bpm, dirty = sql.NullFloat64{Float64: *u.BPM, Valid: true}, true
	}
	if u.Key != nil {
		k := sql.NullInt64{Int64: int64(*u.Key), Valid: *u.Key != library.NoKey}
		if *u.Key == library.UnnamedKey {
			k.Int64 = -1
		}
		if k != key {
			key, dirty = k, true
		}
	}
	if !dirty {
		return nil
	}
	set := "bpmAnalyzed = ?, key = ?"
	for _, c := range descriptiveColumns {
		set += ", " + c + " = NULLIF(" + c + ", '')"
	}
	if _, err := d.sql.ExecContext(ctx, `UPDATE Track SET `+set+` WHERE id = ?`, bpm, key, local); err != nil {
		return fmt.Errorf("enginedb: %w", err)
	}
	return nil
}

// UpdatePerformanceData stores performance data with Engine DJ's rules
// (report 13): beat grid and overview only together (both non-empty), the
// RGB overview (any non-empty bytes) in its OverviewData file, quick cues,
// loops and the active-on-load mask always.
func (d *DB) UpdatePerformanceData(ctx context.Context, id library.TrackID, u library.PerformanceUpdate) error {
	if d.ro {
		return ErrReadOnly
	}
	d.write.Lock()
	defer d.write.Unlock()
	var local int64
	err := d.sql.QueryRowContext(ctx, `SELECT id FROM Track WHERE originTrackId = ? AND originDatabaseUuid = ?`,
		id.Number, id.Database).Scan(&local)
	if err == sql.ErrNoRows {
		return library.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("enginedb: %w", err)
	}
	set, args := "quickCues = ?, loops = ?, activeOnLoadLoops = ?", []any{u.QuickCues, u.Loops, u.ActiveOnLoadLoops}
	if len(u.BeatGrid) > 0 && len(u.OverviewWaveform) > 0 {
		set += ", beatData = ?, overviewWaveFormData = ?"
		args = append(args, u.BeatGrid, u.OverviewWaveform)
	}
	res, err := d.sql.ExecContext(ctx, `UPDATE PerformanceData SET `+set+` WHERE trackId = ?`, append(args, local)...)
	if err != nil {
		return fmt.Errorf("enginedb: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound // no PerformanceData row
	}
	if len(u.OverviewWaveformRGB) > 0 {
		file := d.rgbFile(local)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return fmt.Errorf("enginedb: %w", err)
		}
		if err := os.WriteFile(file, u.OverviewWaveformRGB, 0o644); err != nil {
			return fmt.Errorf("enginedb: %w", err)
		}
	}
	return nil
}
