package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enginedj-eaas/client"
	"enginedj-eaas/internal/synth"

	_ "modernc.org/sqlite"
)

const engineSchema = "../../re/evidence/enginedb/m.db-schema-3.0.2.sql"

// engineLibrary builds an "Engine Library" folder in a temporary directory
// (never the user's music folder): Engine DJ 5.1.0's schema, the synthetic
// library of internal/synth, its media and external stores.
func engineLibrary(t *testing.T) (root, uuid string) {
	t.Helper()
	schema, err := os.ReadFile(engineSchema)
	if err != nil {
		t.Skipf("schema not available: %v", err)
	}
	root = filepath.Join(t.TempDir(), "Engine Library")
	if err := os.MkdirAll(filepath.Join(root, "Database2"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(root, "Database2", "m.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddl := strings.Replace(string(schema), "CREATE TABLE sqlite_sequence(name,seq);", "", 1)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	uuid = "0f0e0d0c-0b0a-4908-8706-050403020100"
	if _, err := db.Exec(`INSERT INTO Information (uuid, schemaVersionMajor, schemaVersionMinor, schemaVersionPatch, currentPlayedIndiciator) VALUES (?, 3, 0, 2, 0)`, uuid); err != nil {
		t.Fatal(err)
	}
	lib := synth.Synthetic()
	if err := synth.Populate(context.Background(), db, root, lib); err != nil {
		t.Fatal(err)
	}
	if err := synth.WriteMedia(root, lib); err != nil {
		t.Fatal(err)
	}
	if err := synth.WriteStores(root, uuid, lib); err != nil {
		t.Fatal(err)
	}
	return root, uuid
}

func TestEngineModeServes(t *testing.T) {
	ctx := context.Background()
	root, uuid := engineLibrary(t)
	d, c := serveDaemon(t, "-engine", root, "-name", "Engine Host")
	if formatUUID(d.id) != uuid {
		t.Errorf("announced source %s, want the library's uuid %s", formatUUID(d.id), uuid)
	}
	lists, err := c.Playlists(ctx, "")
	if err != nil || len(lists) == 0 || lists[0].GetTitle() != "Folder" {
		t.Fatalf("playlists = %v, %v", lists, err)
	}
	tracks, err := c.Tracks(ctx, client.CollectionRequest())
	if err != nil || len(tracks) != 48 {
		t.Fatalf("tracks = %d, %v", len(tracks), err)
	}
	resp, err := c.Track(ctx, "", "1 "+uuid)
	if err != nil {
		t.Fatal(err)
	}
	url := resp.GetBlob().GetUrl().GetUrl()
	if want := "<" + filepath.ToSlash(root) + "/" + synth.MediaDir + "/t1.wav>"; !strings.EqualFold(url, want) {
		t.Errorf("url %q, want %q", url, want)
	}
	var got bytes.Buffer
	if _, err := c.Download(ctx, url, &got); err != nil || got.Len() != len(synth.WAV(1, 4410*2)) {
		t.Errorf("download: %d bytes, %v", got.Len(), err)
	}
	if code, body := call(t, d.admin.handler(), "GET", "/status", ""); code != 200 || body["mode"] != "engine" {
		t.Errorf("status = %d %v", code, body)
	}
	if code, _ := call(t, d.admin.handler(), "POST", "/playlists?title=x", ""); code != 501 {
		t.Errorf("POST /playlists in -engine mode = %d, want 501", code)
	}
}

func TestEngineModeFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-engine", "x", "-store", "y"},
		{"-engine", "x", "-dir", "y"},
		{"-engine", "x", "-library-id", "0f0e0d0c-0b0a-4908-8706-050403020100"},
	} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("parseFlags(%q) accepted", args)
		}
	}
	cfg, _ := parseFlags([]string{"-engine", filepath.Join(t.TempDir(), "missing"), "-discovery-port", "-1"}, io.Discard)
	if _, err := newDaemon(context.Background(), cfg, quiet()); err == nil {
		t.Error("a folder without Database2/m.db was accepted")
	}
}
