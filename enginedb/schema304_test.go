package enginedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"enginedj-eaas/conformance"
	"enginedj-eaas/library"
)

// Engine DJ 5.4.0 migrates m.db from schema 3.0.2 to 3.0.4 (report 26):
// these are its two migration steps, as in EngineDJ-5.4.0.exe.
const (
	migrate303 = `CREATE TABLE OfflineStreamingMetadata (
	trackId INTEGER PRIMARY KEY,
	offlineValidUntil INTEGER,
	offlineRevalidateAt INTEGER,
	manifestHash TEXT,
	licenseSecurityToken TEXT,
	productId TEXT,
	productType TEXT,
	audioQuality TEXT,
	audioMode TEXT,
	FOREIGN KEY(trackId) REFERENCES Track(id) ON DELETE CASCADE ON UPDATE CASCADE
)`
	migrate304 = `UPDATE Track SET path = uri WHERE uri LIKE 'streaming://%'`
)

const streamingURI = "streaming://Beatport%20LINK/Track/12345"

// migrateTo304 adds a streaming track (saved to the library before the
// upgrade: uri set, path NULL) to the run-2 library at root and migrates
// it the way Engine DJ 5.4.0 does. It returns the new track's id.
func migrateTo304(t *testing.T, root string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(root, "Database2", "m.db"))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id int64
	if err := db.QueryRow(`SELECT MAX(id) + 1 FROM Track`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		fmt.Sprintf(`INSERT INTO Track (id, title, artist, streamingSource, uri, isAnalyzed, isAvailable,
			originDatabaseUuid, originTrackId, dateAdded) VALUES (%d, 'Streaming Only', 'Cloud Artist',
			'Beatport LINK', '%s', 0, 1, '%s', %d, 1700000000)`, id, streamingURI, run2UUID, id),
		migrate303,
		migrate304,
		fmt.Sprintf(`INSERT INTO OfflineStreamingMetadata (trackId, productId, productType, audioQuality)
			VALUES (%d, '12345', 'track', 'HIGH')`, id),
		`UPDATE Information SET schemaVersionMajor = 3, schemaVersionMinor = 0, schemaVersionPatch = 4`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	var path sql.NullString
	if err := db.QueryRow(`SELECT path FROM Track WHERE id = ?`, id).Scan(&path); err != nil || path.String != streamingURI {
		t.Fatalf("migrated path %q %v", path.String, err)
	}
	return id
}

// TestSchema304 serves the run-2 library as Engine DJ 5.4.0 leaves it: a
// streaming track is listed and searchable, but has no media (GetTrack
// "Could not locate track", /download 403, report 26); local tracks are
// unaffected.
func TestSchema304(t *testing.T) {
	root := run2Library(t)
	n := migrateTo304(t, root)
	db, grpcAddr, httpBase := serveRun2(t, root)
	ctx := context.Background()
	id := library.TrackID{Number: n, Database: run2UUID}

	all, err := db.Tracks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, tr := range all {
		listed = listed || tr.ID == id
	}
	if !listed {
		t.Error("streaming track not in the collection")
	}
	tr, err := db.Track(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	const media = "Streaming:/Beatport%20LINK/Track/12345"
	if tr.Media.Path != media {
		t.Errorf("media path %q, want %q", tr.Media.Path, media)
	}

	trackID := fmt.Sprintf("%d %s", n, run2UUID)
	local := filepath.ToSlash(root) + "/EAASSynth/t1.wav"
	download := func(p string) string { return "/download/" + percentEncode("<"+p+">") }
	cases := []conformance.Case{
		{Name: "streaming/get", Method: "GetTrack", Request: []byte(`{"trackId": "` + trackID + `"}`)},
		{Name: "streaming/search", Method: "SearchTracks",
			Request: []byte(`{"pageSize": 50, "query": "streaming only", "queryFields": ["SEARCH_QUERY_FIELD_TITLE"]}`)},
		{Name: "streaming/download-uri", HTTPPath: download(streamingURI)},
		{Name: "streaming/download-media", HTTPPath: download(media)},
		{Name: "local/get", Method: "GetTrack", Request: []byte(`{"trackId": "1 ` + run2UUID + `"}`)},
		{Name: "local/download", HTTPPath: download(local)},
	}
	got, err := conformance.Record(ctx, grpcAddr, httpBase, cases)
	if err != nil {
		t.Fatal(err)
	}
	r := map[string]conformance.Result{}
	for _, res := range got {
		r[res.Name] = res
	}
	first := func(res conformance.Result) string {
		if len(res.Messages) == 0 {
			return ""
		}
		return string(res.Messages[0])
	}
	if g := r["streaming/get"]; g.Code != "Aborted" || g.Message != "Could not locate track" {
		t.Errorf("GetTrack of the streaming track: %s %q", g.Code, g.Message)
	}
	if g := r["streaming/search"]; g.Code != "OK" || !strings.Contains(first(g), `"`+trackID+`"`) {
		t.Errorf("search did not find the streaming track: %s %s", g.Code, first(g))
	}
	for _, name := range []string{"streaming/download-uri", "streaming/download-media"} {
		if h := r[name].HTTP; h == nil || h.Status != 403 {
			t.Errorf("%s: %+v", name, h)
		}
	}
	url, _ := json.Marshal("<" + local + ">") // escaped like the recorded answer
	if g := r["local/get"]; g.Code != "OK" || !strings.Contains(first(g), string(url)) {
		t.Errorf("GetTrack of a local track: %s %.300s", g.Code, first(g))
	}
	if h := r["local/download"].HTTP; h == nil || h.Status != 200 {
		t.Errorf("download of a local track: %+v", h)
	}
	if _, err := db.StatMedia(ctx, tr.Media.Path); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("StatMedia(%q): %v", tr.Media.Path, err)
	}
}
