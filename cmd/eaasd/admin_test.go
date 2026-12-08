package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enginedj-eaas/library"
)

// call sends a request to the admin API as a local tool does.
func call(t *testing.T, h http.Handler, method, target, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50123"
	req.Host = "127.0.0.1:50099"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "{") {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: invalid JSON %q", method, target, rec.Body)
		}
	}
	return rec.Code, out
}

func TestAdminStoreEndpoints(t *testing.T) {
	ctx := context.Background()
	media := mediaDir(t)
	d, _ := serveDaemon(t, "-store", filepath.Join(t.TempDir(), "lib"), "-import", filepath.Join(media, "root.wav"))
	h := d.admin.handler()
	info, _ := d.store.Info(ctx)

	code, body := call(t, h, "GET", "/status", "")
	if code != 200 || body["mode"] != "store" || body["stats"].(map[string]any)["tracks"].(float64) != 1 ||
		body["library"].(map[string]any)["id"] != info.ID {
		t.Errorf("status = %d %v", code, body)
	}

	code, body = call(t, h, "POST", "/import?path="+filepath.Join(media, "Set"), "")
	if code != 200 || body["added"].(float64) != 2 {
		t.Errorf("import = %d %v", code, body)
	}
	pathJSON, _ := json.Marshal(map[string]string{"path": filepath.Join(media, "Set", "a.wav")})
	if code, body := call(t, h, "POST", "/import", string(pathJSON)); code != 200 || body["updated"].(float64) != 1 {
		t.Errorf("import with a JSON body = %d %v", code, body)
	}
	for target, want := range map[string]int{
		"/import": 400,
		"/import?path=" + filepath.Join(media, "missing"): 404,
	} {
		if code, body := call(t, h, "POST", target, ""); code != want || body["error"] == nil {
			t.Errorf("POST %s = %d %v, want %d with an error", target, code, body, want)
		}
	}

	req := httptest.NewRequest("GET", "/tracks", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:1", "localhost:50099"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var tracks []trackJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &tracks); err != nil || len(tracks) != 3 {
		t.Fatalf("tracks = %s, %v", rec.Body, err)
	}
	if tracks[0].Title != "root" || !strings.HasSuffix(tracks[0].Path, "/root.wav") || tracks[0].Size != int64(len(wav(100))) ||
		tracks[0].Length != 0 || tracks[0].DateAdded == nil || !strings.HasSuffix(tracks[0].ID, " "+info.ID) {
		t.Errorf("first track = %+v", tracks[0])
	}
	var found []trackJSON
	if getJSON(t, h, "/tracks?query=ROOT", &found); len(found) != 1 || found[0].Title != "root" {
		t.Errorf("tracks matching ROOT = %+v", found)
	}

	code, body = call(t, h, "POST", "/playlists", `{"title": "Set"}`)
	if code != 201 || body["id"] == "" {
		t.Fatalf("create = %d %v", code, body)
	}
	set := body["id"].(string)
	code, body = call(t, h, "POST", "/playlists", fmt.Sprintf(`{"parent": %q, "title": "Inner"}`, set))
	if code != 201 {
		t.Fatalf("create nested = %d %v", code, body)
	}
	inner := body["id"].(string)
	for payload, want := range map[string]int{
		`{"title": ""}`:                   400,
		``:                                400,
		`{"parent": "999", "title": "x"}`: 404,
		`{"title": 5}`:                    400,
		`{"title": "x", "color": "red"}`:  400,
		`not json`:                        400,
	} {
		if code, _ := call(t, h, "POST", "/playlists", payload); code != want {
			t.Errorf("POST /playlists %s = %d, want %d", payload, code, want)
		}
	}
	var tree []playlistJSON
	if getJSON(t, h, "/playlists", &tree); len(tree) != 1 || tree[0].ID != set || tree[0].Title != "Set" || tree[0].Type != "playlist" ||
		len(tree[0].Children) != 1 || tree[0].Children[0].ID != inner {
		t.Errorf("tree = %+v", tree)
	}

	code, body = call(t, h, "POST", "/playlists/"+inner+"/tracks", fmt.Sprintf(`{"track_ids": [3, "2", "1 %s"]}`, info.ID))
	if code != 200 {
		t.Fatalf("add tracks = %d %v", code, body)
	}
	members, _ := d.store.PlaylistTracks(ctx, set)
	if fmt.Sprint(numbers(members)) != "[3 2 1]" {
		t.Errorf("members of the parent = %v", members)
	}
	for target, payload := range map[string]string{
		"/playlists/" + inner + "/tracks": `{"track_ids": [99]}`,
		"/playlists/999/tracks":           `{"track_ids": [1]}`,
	} {
		if code, _ := call(t, h, "POST", target, payload); code != 404 {
			t.Errorf("POST %s %s = %d, want 404", target, payload, code)
		}
	}
	if code, _ := call(t, h, "POST", "/playlists/"+inner+"/tracks", `{"track_ids": ["x y"]}`); code != 400 {
		t.Errorf("malformed track id: %d, want 400", code)
	}

	os.Remove(filepath.Join(media, "root.wav"))
	code, body = call(t, h, "POST", "/rescan", "")
	if code != 200 || body["checked"].(float64) != 3 || body["missing"].(float64) != 1 {
		t.Errorf("rescan = %d %v", code, body)
	}

	if code, _ := call(t, h, "DELETE", "/playlists/"+set, ""); code != 200 {
		t.Errorf("delete = %d", code)
	}
	if lists, _ := d.store.Playlists(ctx); len(lists) != 0 {
		t.Errorf("playlists after delete: %v", lists)
	}
	if code, _ := call(t, h, "DELETE", "/playlists/"+set, ""); code != 404 {
		t.Errorf("second delete = %d, want 404", code)
	}
	if code, body := call(t, h, "POST", "/resync", ""); code != 200 || body["streams"].(float64) != 0 {
		t.Errorf("resync = %d %v", code, body)
	}
	if code, _ := call(t, h, "GET", "/resync", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /resync = %d", code)
	}

	// URL parameters work too, and a query fills the new playlist.
	code, body = call(t, h, "POST", "/playlists?title=Picks&query=a.wav", "")
	if code != 201 || body["tracks"].(float64) != 1 {
		t.Fatalf("create from a query = %d %v", code, body)
	}
	if ids, _ := d.store.PlaylistTracks(ctx, body["id"].(string)); len(ids) != 1 {
		t.Errorf("Picks holds %v", ids)
	}
}

// getJSON decodes the answer of a GET into v.
func getJSON(t *testing.T, h http.Handler, target string, v any) {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	req.RemoteAddr, req.Host = "127.0.0.1:1", "127.0.0.1:50099"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d %s", target, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
}

func numbers(ids []library.TrackID) []int64 {
	var out []int64
	for _, id := range ids {
		out = append(out, id.Number)
	}
	return out
}

func TestAdminDirMode(t *testing.T) {
	d, _ := serveDaemon(t, "-dir", mediaDir(t))
	h := d.admin.handler()
	if code, body := call(t, h, "GET", "/status", ""); code != 200 || body["mode"] != "dir" {
		t.Errorf("status = %d %v", code, body)
	}
	req := httptest.NewRequest("GET", "/tracks", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:1", "127.0.0.1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var tracks []trackJSON
	if json.Unmarshal(rec.Body.Bytes(), &tracks); len(tracks) != 3 {
		t.Errorf("tracks = %s", rec.Body)
	}
	for _, ep := range [][2]string{{"POST", "/import?path=x"}, {"POST", "/rescan"},
		{"POST", "/playlists/1/tracks"}, {"DELETE", "/playlists/1"}} {
		if code, body := call(t, h, ep[0], ep[1], `{}`); code != http.StatusNotImplemented || body["error"] == nil {
			t.Errorf("%s %s = %d %v, want 501", ep[0], ep[1], code, body)
		}
	}

	// Playlists of matching tracks are added live, as URL parameters or
	// a JSON body.
	ctx := context.Background()
	code, body := call(t, h, "POST", "/playlists?title=Picks&query=root", "")
	if code != 201 || body["tracks"].(float64) != 1 {
		t.Fatalf("POST /playlists?title=Picks&query=root = %d %v", code, body)
	}
	if ids, _ := d.admin.lib.PlaylistTracks(ctx, body["id"].(string)); len(ids) != 1 {
		t.Errorf("Picks holds %v", ids)
	}
	if code, body := call(t, h, "POST", "/playlists", `{"title": "Under Set", "parent": "1"}`); code != 201 {
		t.Errorf("nested playlist = %d %v", code, body)
	}
	if code, _ := call(t, h, "POST", "/playlists", `{"title": "x", "parent": "99"}`); code != 404 {
		t.Errorf("unknown parent = %d, want 404", code)
	}
	var tree []playlistJSON
	if getJSON(t, h, "/playlists", &tree); len(tree) != 2 || tree[0].Title != "Set" || tree[1].Title != "Picks" ||
		len(tree[0].Children) != 1 || tree[0].Children[0].Title != "Under Set" {
		t.Errorf("tree = %+v", tree)
	}
}

func TestAdminAnswersLocalToolsOnly(t *testing.T) {
	d, _ := serveDaemon(t, "-dir", mediaDir(t))
	h := d.admin.handler()
	for _, tc := range []struct {
		remote, host, origin string
		want                 int
	}{
		{"127.0.0.1:1", "127.0.0.1:50099", "", 200},
		{"[::1]:1", "[::1]:50099", "", 200},
		{"127.0.0.1:1", "localhost:50099", "", 200},
		{"192.168.1.20:1", "192.168.1.4:50099", "", 403},       // another host
		{"127.0.0.1:1", "attacker.example:50099", "", 403},     // DNS rebinding
		{"127.0.0.1:1", "127.0.0.1:50099", "http://evil", 403}, // a web page
	} {
		req := httptest.NewRequest("GET", "/status", nil)
		req.RemoteAddr, req.Host = tc.remote, tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("from %s to %s (origin %q): %d, want %d", tc.remote, tc.host, tc.origin, rec.Code, tc.want)
		}
	}
}

// An import cut short because the store closed (eaasd shutting down) is
// reported as such (503), not as a success listing every file as failed.
func TestAdminImportIntoClosedStore(t *testing.T) {
	media := mediaDir(t)
	d, _ := serveDaemon(t, "-store", filepath.Join(t.TempDir(), "lib"))
	h := d.admin.handler()
	d.store.Close()
	if code, body := call(t, h, "POST", "/import?path="+media, ""); code != 503 || body["error"] == nil {
		t.Errorf("import into a closed store = %d %v, want 503 with an error", code, body)
	}
}
