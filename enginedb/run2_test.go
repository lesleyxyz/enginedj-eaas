package enginedb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // Europe/Brussels on any test machine

	"enginedj-eaas/conformance"
	"enginedj-eaas/internal/synth"
	"enginedj-eaas/server"
)

// Live run 2 recorded Engine DJ 5.1.0 serving the synthetic library of
// internal/synth from "C:/Users/Lesle/Music/Engine Library". These helpers
// rebuild that library in a temporary folder and serve it with this
// package, so that the recorded cases can be replayed and compared.

const (
	run2Dir = "../re/evidence/live/enginedj-5.1.0-run2"
	// recordedRoot is the library folder Engine DJ served in run 2; it is in
	// the HTTP case paths and in every track URL it answered.
	recordedRoot = "C:/Users/Lesle/Music/Engine Library"
	run2UUID     = "f8dcd4b1-fcc9-48f3-9428-8bd9a5aaafbd"
)

// run2Library rebuilds the run-2 library under t.TempDir() and returns its
// "Engine Library" folder: the pristine library Engine DJ created, the
// synthetic rows, media and external stores, and the analysis Engine DJ
// itself ran on track 13 (the only unanalysed track) before the recordings.
func run2Library(t *testing.T) string {
	t.Helper()
	fresh := filepath.Join(run2Dir, "library-fresh")
	if _, err := os.Stat(filepath.Join(fresh, "Database2", "m.db")); err != nil {
		t.Skipf("run-2 evidence not present: %v", err)
	}
	root := filepath.Join(t.TempDir(), "Engine Library")
	if err := copyTree(fresh, root); err != nil {
		t.Fatal(err)
	}
	lib := synth.Synthetic()
	if err := synth.WriteMedia(root, lib); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(root, "Database2", "m.db"))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := synth.Populate(ctx, db, root, lib); err != nil {
		t.Fatal(err)
	}
	if err := synth.WriteStores(root, run2UUID, lib); err != nil {
		t.Fatal(err)
	}
	applyEngineAnalysisOfTrack13(t, db, root)
	return root
}

// applyEngineAnalysisOfTrack13 copies what Engine DJ's own background
// analysis wrote for track 13 after the library was populated (its bpm,
// key, analysed flag, PerformanceData row and RGB overview file) from the
// library Engine DJ left behind (library-after-writes; the write cases never
// touch track 13). The phase-a recording already shows the analysed track.
func applyEngineAnalysisOfTrack13(t *testing.T, db *sql.DB, root string) {
	t.Helper()
	after := filepath.Join(run2Dir, "library-after-writes")
	src, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(after, "m.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var bpm, key, analysed any
	if err := src.QueryRow(`SELECT bpmAnalyzed, key, isAnalyzed FROM Track WHERE id = 13`).Scan(&bpm, &key, &analysed); err != nil {
		t.Fatal(err)
	}
	var trackData, overview, beat, cues, loops, active any
	if err := src.QueryRow(`SELECT trackData, overviewWaveFormData, beatData, quickCues, loops, activeOnLoadLoops
		FROM PerformanceData WHERE trackId = 13`).Scan(&trackData, &overview, &beat, &cues, &loops, &active); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE Track SET bpmAnalyzed = ?, key = ?, isAnalyzed = ? WHERE id = 13`, bpm, key, analysed); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE PerformanceData SET trackData = ?, overviewWaveFormData = ?, beatData = ?, quickCues = ?,
		loops = ?, activeOnLoadLoops = ? WHERE trackId = 13`, trackData, overview, beat, cues, loops, active); err != nil {
		t.Fatal(err)
	}
	rgb, err := os.ReadFile(filepath.Join(after, "OverviewData", run2UUID, "13.rgb"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Database2", "OverviewData", run2UUID, "13.rgb"), rgb, 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// serveRun2 opens root with this package and serves it on loopback
// ephemeral ports; it returns the gRPC address and the HTTP base URL.
func serveRun2(t *testing.T, root string) (*DB, string, string) {
	t.Helper()
	// Engine DJ rendered DATE_ADDED searches in the recording computer's
	// zone (Central European Time, e.g. "24/10/2024" for 2024-10-23 23:00
	// UTC); use it whatever zone the test runs in.
	brussels, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(root, Options{Location: brussels})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv, err := server.New(server.Config{Library: db, Name: "run2", DiscoveryPort: -1})
	if err != nil {
		t.Fatal(err)
	}
	grpcLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.ServeListeners(ctx, grpcLn, httpLn); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	<-srv.Ready()
	return db, grpcLn.Addr().String(), "http://" + httpLn.Addr().String()
}

func loadJSON(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(run2Dir, name))
	if err != nil {
		t.Skipf("run-2 evidence not present: %v", err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// rootSubstitution is the one place where the recorded library folder is
// swapped for the temporary one: in the HTTP case paths before replaying
// (in every spelling the cases use: as recorded, with backslashes, lower
// and upper case, percent-encoded or with literal slashes) and back in the
// answers (track URLs) before comparing.
type rootSubstitution struct{ recorded, local string }

func (r rootSubstitution) casePath(p string) string {
	variants := [][2]string{
		{r.recorded, r.local},
		{strings.ReplaceAll(r.recorded, "/", `\`), strings.ReplaceAll(r.local, "/", `\`)},
		{strings.ToLower(r.recorded), strings.ToLower(r.local)},
		{strings.ToUpper(r.recorded), strings.ToUpper(r.local)},
	}
	for _, v := range variants {
		from, to := percentEncode(v[0]), percentEncode(v[1])
		p = strings.ReplaceAll(p, from, to)
		p = strings.ReplaceAll(p, strings.ReplaceAll(from, "%2F", "/"), strings.ReplaceAll(to, "%2F", "/"))
	}
	return p
}

func (r rootSubstitution) answer(m json.RawMessage) json.RawMessage {
	return bytes.ReplaceAll(m, []byte(r.local), []byte(r.recorded))
}

// percentEncode encodes like Engine OS and the run-2 cases: everything but
// unreserved characters as %XX.
func percentEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[c>>4])+string("0123456789abcdef"[c&15])))
		}
	}
	return b.String()
}

func normaliseResults(sub rootSubstitution, results []conformance.Result) {
	for i := range results {
		for j, m := range results[i].Messages {
			results[i].Messages[j] = sub.answer(m)
		}
	}
}
