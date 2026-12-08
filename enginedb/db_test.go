package enginedb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"enginedj-eaas/library"
)

func TestOpenMissingDatabase(t *testing.T) {
	if _, err := Open(t.TempDir(), Options{}); err == nil {
		t.Fatal("Open of a folder without Database2/m.db succeeded")
	}
}

func TestReadOnlyAndWriter(t *testing.T) {
	root := run2Library(t)
	ctx := context.Background()
	id := library.TrackID{Number: 2, Database: run2UUID}

	ro, err := Open(root, Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	bpm := 130.0
	if err := ro.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: &bpm}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("read-only write: %v", err)
	}
	ro.Close()

	db, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if info, _ := db.Info(ctx); info.ID != run2UUID || info.Name != "Engine Library" {
		t.Errorf("info %+v", info)
	}
	key := library.UnnamedKey
	if err := db.UpdateTrackAnalysis(ctx, id, library.AnalysisUpdate{BPM: &bpm, Key: &key}); err != nil {
		t.Fatal(err)
	}
	tr, err := db.Track(ctx, id)
	if err != nil || *tr.BPM != 130 || tr.Key != library.UnnamedKey {
		t.Fatalf("after write: %+v %v", tr, err)
	}
	var stored int
	db.sql.QueryRow(`SELECT key FROM Track WHERE id = 2`).Scan(&stored)
	if stored != -1 {
		t.Errorf("UnnamedKey stored as %d, want -1", stored)
	}
	missing := library.TrackID{Number: 9999, Database: run2UUID}
	if err := db.UpdateTrackAnalysis(ctx, missing, library.AnalysisUpdate{BPM: &bpm}); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unknown track: %v", err)
	}

	rgb := []byte{0, 0, 0, 0}
	if err := db.UpdatePerformanceData(ctx, id, library.PerformanceUpdate{OverviewWaveformRGB: rgb, BeatGrid: []byte("grid")}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "Database2", "OverviewData", run2UUID, "2.rgb")); err != nil || string(got) != string(rgb) {
		t.Errorf("rgb file %x %v", got, err)
	}
	p, _ := db.PerformanceData(ctx, id)
	if string(p.BeatGrid) == "grid" {
		t.Error("a beat grid without an overview was stored")
	}
	if string(p.OverviewWaveformRGB) != string(rgb) {
		t.Errorf("RGB read back %x", p.OverviewWaveformRGB)
	}
}
