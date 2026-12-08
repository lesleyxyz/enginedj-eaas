package synth

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

const schemaFile = "../../re/evidence/enginedb/m.db-schema-3.0.2.sql"

// newEngineDB creates an empty database with Engine DJ 5.1.0's schema
// (tables, views and triggers) and an Information row.
func newEngineDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	schema, err := os.ReadFile(schemaFile)
	if err != nil {
		t.Skipf("schema not available: %v", err)
	}
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "m.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// sqlite_sequence is created by SQLite itself for AUTOINCREMENT tables.
	ddl := strings.Replace(string(schema), "CREATE TABLE sqlite_sequence(name,seq);", "", 1)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	const uuid = "0f0e0d0c-0b0a-4908-8706-050403020100"
	if _, err := db.Exec(`INSERT INTO Information (uuid, schemaVersionMajor, schemaVersionMinor, schemaVersionPatch, currentPlayedIndiciator) VALUES (?, 3, 0, 2, 0)`, uuid); err != nil {
		t.Fatal(err)
	}
	return db, uuid
}

func TestPopulate(t *testing.T) {
	db, uuid := newEngineDB(t)
	lib := Synthetic()
	root := t.TempDir()
	if err := Populate(context.Background(), db, root, lib); err != nil {
		t.Fatal(err)
	}

	var n int
	db.QueryRow(`SELECT count(*) FROM Track`).Scan(&n)
	if n != len(lib.Tracks) {
		t.Errorf("%d tracks, want %d", n, len(lib.Tracks))
	}
	db.QueryRow(`SELECT count(*) FROM PerformanceData`).Scan(&n)
	if n != len(lib.Tracks) {
		t.Errorf("%d PerformanceData rows, want one per track (%d)", n, len(lib.Tracks))
	}

	// Origins: own tracks get the library uuid from the trigger.
	for id, want := range map[int64]string{1: "1 " + uuid, 27: "900 " + ForeignDB, 28: "28 " + ForeignUpperDB, 29: "3300 " + uuid} {
		var oid int64
		var odb string
		if err := db.QueryRow(`SELECT originTrackId, originDatabaseUuid FROM Track WHERE id = ?`, id).Scan(&oid, &odb); err != nil {
			t.Fatal(err)
		}
		got := strings.Join([]string{itoa(oid), odb}, " ")
		if got != want {
			t.Errorf("track %d origin %q, want %q", id, got, want)
		}
		for _, tr := range lib.Tracks {
			if tr.ID == id && TrackID(tr, uuid) != want {
				t.Errorf("TrackID(%d) = %q, want %q", id, TrackID(tr, uuid), want)
			}
		}
	}

	// Absolute paths use the root with forward slashes.
	var p string
	db.QueryRow(`SELECT path FROM Track WHERE id = 22`).Scan(&p)
	if want := filepath.ToSlash(root) + "/" + MediaDir + "/absolute.wav"; p != want {
		t.Errorf("absolute path %q, want %q", p, want)
	}

	// Sibling order through Engine DJ's own GetLibrary query (finding 04).
	rows, err := db.Query(`WITH OrderedList AS (
		SELECT id, title, parentListId, isExplicitlyExported, 1 AS Position FROM Playlist WHERE nextListId = 0
		UNION ALL
		SELECT c.id, c.title, c.parentListId, c.isExplicitlyExported, l.Position + 1 FROM Playlist c
		INNER JOIN OrderedList l ON c.nextListId = l.id)
		, PlaylistPersist AS (SELECT id, isPersisted FROM main.Playlist)
		SELECT OrderedList.id, parentListId, sum(isPersisted) AS allPersistCount FROM OrderedList
		LEFT JOIN PlaylistPersist ON PlaylistPersist.id = OrderedList.id
		GROUP BY (PlaylistPersist.id) HAVING allPersistCount > 0 ORDER BY Position ASC`)
	if err != nil {
		t.Fatal(err)
	}
	byParent := map[int64][]int64{}
	for rows.Next() {
		var id, parent, persisted int64
		rows.Scan(&id, &parent, &persisted)
		byParent[parent] = append([]int64{id}, byParent[parent]...) // reversed, as Engine DJ's tree builder
	}
	rows.Close()
	want := map[int64][]int64{0: {3, 1, 10, 2, 7, 11, 12}, 3: {5, 4}, 5: {6}}
	for parent, ids := range want {
		if strings.Join(itoas(byParent[parent]), ",") != strings.Join(itoas(ids), ",") {
			t.Errorf("children of %d = %v, want %v", parent, byParent[parent], ids)
		}
	}

	// Entity order follows the nextEntityId chain, not the ids.
	rows, err = db.Query(`WITH PlaylistOrder AS (
		SELECT id AS entityId, nextEntityId, 1 AS reverseOrder, trackId FROM PlaylistEntity WHERE nextEntityId = 0 AND listId = 1
		UNION ALL SELECT c.id, c.nextEntityId, l.reverseOrder + 1, c.trackId FROM PlaylistEntity c JOIN PlaylistOrder l ON c.nextEntityId = l.entityId)
		SELECT trackId FROM PlaylistOrder ORDER BY reverseOrder DESC`)
	if err != nil {
		t.Fatal(err)
	}
	var order []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		order = append(order, id)
	}
	rows.Close()
	if got := strings.Join(itoas(order), ","); got != "5,1,3,2,900,3300" {
		t.Errorf("playlist 1 order %s", got)
	}

	// PlaylistPath view gives the smartlist parent paths.
	db.QueryRow(`SELECT path FROM PlaylistPath WHERE id = 6`).Scan(&p)
	if want := "Folder;Child B;Grandchild;"; p != want {
		t.Errorf("PlaylistPath(6) = %q, want %q", p, want)
	}
}

func TestWriteMediaIsDeterministic(t *testing.T) {
	lib := Synthetic()
	a, b := t.TempDir(), t.TempDir()
	if err := WriteMedia(a, lib); err != nil {
		t.Fatal(err)
	}
	if err := WriteMedia(b, lib); err != nil {
		t.Fatal(err)
	}
	for _, tr := range lib.Tracks {
		if tr.File == "" {
			continue
		}
		x, err := os.ReadFile(filepath.Join(a, filepath.FromSlash(tr.File)))
		if err != nil {
			t.Fatal(err)
		}
		y, _ := os.ReadFile(filepath.Join(b, filepath.FromSlash(tr.File)))
		if string(x) != string(y) {
			t.Errorf("%s differs between runs", tr.File)
		}
		if want := 44 + 2*tr.Samples; !tr.emptyFile() && len(x) != want {
			t.Errorf("%s is %d bytes, want %d", tr.File, len(x), want)
		}
	}
}

func itoas(v []int64) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = itoa(x)
	}
	return out
}

func TestArtFileName(t *testing.T) {
	lib := Synthetic()
	if len(lib.ArtFiles) == 0 {
		t.Fatal("no art files")
	}
	for name := range lib.ArtFiles {
		// Engine DJ's cleanup keeps only 31-character *.jpg names.
		if len(name) != 31 || !strings.HasSuffix(name, ".jpg") {
			t.Errorf("art file %q would be deleted by Engine DJ's cleanup", name)
		}
	}
	if got := Rules("all", [3]string{"ROUND(bpmAnalyzed)", "<=", "100"}); got != `{"match":"all","rules":[{"col":"ROUND(bpmAnalyzed)","con":"<=","param":"100","v":"2.20.0"}],"rv":2}` {
		t.Errorf("Rules = %s", got)
	}
}
