package enginedb

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"enginedj-eaas/library"
)

// Artwork returns IFNULL(AlbumArt.albumArt, GET_ALBUM_ART(AlbumArt.hash))
// for an AlbumArt id (report 14): the stored blob as is (an empty blob
// stays empty), otherwise for a 20-byte BLOB hash the file
// "Artwork/<base64url(hash)>.jpg" of the library folder. TEXT hashes never
// resolve to files.
func (d *DB) Artwork(ctx context.Context, artworkID string) ([]byte, error) {
	var blob, hash any
	err := d.sql.QueryRowContext(ctx, `SELECT albumArt, hash FROM AlbumArt WHERE id = ?`, artworkID).Scan(&blob, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	switch b := blob.(type) {
	case []byte:
		return b, nil
	case string:
		return []byte(b), nil
	}
	h, ok := hash.([]byte)
	if !ok || len(h) != 20 {
		return nil, library.ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(filepath.FromSlash(d.root), "Artwork", base64.RawURLEncoding.EncodeToString(h)+".jpg"))
	if err != nil || len(data) == 0 {
		return nil, library.ErrNotFound
	}
	return data, nil
}

// rgbFile is where Engine DJ keeps a track's RGB overview:
// Database2/OverviewData/<Information.uuid>/<Track.id>.rgb.
func (d *DB) rgbFile(local int64) string {
	return filepath.Join(d.dbDir, "OverviewData", d.uuid, strconv.FormatInt(local, 10)+".rgb")
}

// PerformanceData returns a track's PerformanceData row with its RGB
// overview file; BPM is bpmAnalyzed, else bpm.
func (d *DB) PerformanceData(ctx context.Context, id library.TrackID) (*library.PerformanceData, error) {
	r, err := d.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	var beat, overview, cues, loops []byte
	var source, active sql.NullInt64
	err = d.sql.QueryRowContext(ctx, `SELECT beatData, overviewWaveFormData, quickCues, loops, thirdPartySourceId, activeOnLoadLoops
		FROM PerformanceData WHERE trackId = ?`, r.local).Scan(&beat, &overview, &cues, &loops, &source, &active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	p := &library.PerformanceData{
		BeatGrid: beat, OverviewWaveform: overview, QuickCues: cues, Loops: loops,
		ActiveOnLoadLoops: active.Int64, BPM: r.track.BPM,
	}
	if rgb, err := os.ReadFile(d.rgbFile(r.local)); err == nil && len(rgb) > 0 {
		p.OverviewWaveformRGB = rgb
	}
	if source.Valid {
		// thirdPartySourceId 0/1/2 are Serato/Rekordbox/Traktor (1/2/3 on the
		// wire); other values are sent as UNSPECIFIED.
		p.HasInitialImportSource = true
		if source.Int64 >= 0 && source.Int64 <= 2 {
			p.InitialImportSource = int(source.Int64) + 1
		}
	}
	return p, nil
}

// StatMedia checks a track's media like Engine DJ's GetTrack
// (QFileInfo::exists and size): any existing path counts, an empty file or
// a directory too (library.MediaStater).
func (d *DB) StatMedia(_ context.Context, path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, library.ErrNotFound
	}
	return fi.Size(), nil
}

// OpenMedia serves a /download request like Engine DJ (report 17): the
// path must name a track of this library — relative to the library folder
// (case-sensitive above it) it must equal some Track.path ASCII
// case-insensitively — else ErrForbidden (403); a file that cannot be
// opened, or is empty, is ErrNotFound (404). The request is opened as
// written.
func (d *DB) OpenMedia(ctx context.Context, path string) (library.MediaFile, error) {
	rel, ok := relativeToRoot(d.root, path)
	if !ok {
		return nil, library.ErrForbidden
	}
	if len(rel) > 0 && rel[0] == '/' {
		rel = "." + rel
	}
	var one int
	err := d.sql.QueryRowContext(ctx, `SELECT 1 FROM Track WHERE UPPER(path) = UPPER(?) LIMIT 1`, rel).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrForbidden
	}
	if err != nil {
		return nil, fmt.Errorf("enginedb: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, library.ErrNotFound
	}
	fi, err := f.Stat()
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		f.Close()
		return nil, library.ErrNotFound
	}
	return &mediaFile{File: f, info: fi}, nil
}

type mediaFile struct {
	*os.File
	info os.FileInfo
}

func (m *mediaFile) Size() int64        { return m.info.Size() }
func (m *mediaFile) ModTime() time.Time { return m.info.ModTime() }
