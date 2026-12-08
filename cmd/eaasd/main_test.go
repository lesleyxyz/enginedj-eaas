package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enginedj-eaas/client"
	"enginedj-eaas/library"
	"enginedj-eaas/server"
	"enginedj-eaas/store"
)

// wav is a silent 16-bit stereo PCM file at 1 kHz lasting ms milliseconds.
func wav(ms int) []byte {
	le := binary.LittleEndian
	format := le.AppendUint16(le.AppendUint16(nil, 1), 2)
	format = le.AppendUint32(le.AppendUint32(format, 1000), 4000)
	format = le.AppendUint16(le.AppendUint16(format, 4), 16)
	body := append([]byte("WAVEfmt "), le.AppendUint32(nil, uint32(len(format)))...)
	body = append(body, format...)
	body = append(append(body, "data"...), le.AppendUint32(nil, uint32(ms*4))...)
	body = append(body, make([]byte, ms*4)...)
	return append(append([]byte("RIFF"), le.AppendUint32(nil, uint32(len(body)))...), body...)
}

// taggedMP3 is an ID3v2.3 tag with text frames (id, value, …) followed by
// a few frames of MPEG-1 layer III audio.
func taggedMP3(frames ...string) []byte {
	var body []byte
	for i := 0; i+1 < len(frames); i += 2 {
		value := append([]byte{0}, frames[i+1]...) // ISO 8859-1
		body = append(body, frames[i]...)
		body = binary.BigEndian.AppendUint32(body, uint32(len(value)))
		body = append(append(body, 0, 0), value...)
	}
	n := len(body)
	tag := append([]byte("ID3\x03\x00\x00"), byte(n>>21&0x7F), byte(n>>14&0x7F), byte(n>>7&0x7F), byte(n&0x7F))
	frame := append([]byte{0xFF, 0xFB, 0x90, 0x00}, make([]byte, 413)...)
	return append(append(tag, body...), bytes.Repeat(frame, 4)...)
}

// mediaDir creates root.wav, Set/a.wav and Set/b.wav.
func mediaDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"root.wav", "Set/a.wav", "Set/b.wav"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, wav(100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestParseFlags(t *testing.T) {
	cfg, err := parseFlags(nil, io.Discard)
	if err != nil || cfg.dir != "." || cfg.storeDir != "" || cfg.discoveryPort != 11224 || cfg.admin != "127.0.0.1:50099" ||
		cfg.grpcPort != server.DefaultGRPCPort || cfg.httpPort != server.DefaultHTTPPort {
		t.Errorf("defaults = %+v, %v", cfg, err)
	}
	cfg, err = parseFlags([]string{"-store", "lib", "-import", "a", "-import", "b", "-folder-playlists", "-id", "6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5"}, io.Discard)
	if err != nil || cfg.storeDir != "lib" || strings.Join(cfg.imports, ",") != "a,b" || !cfg.folderPlaylists {
		t.Errorf("store flags = %+v, %v", cfg, err)
	}
	cfg, err = parseFlags([]string{"-grpc-port", "51010", "-http-port", "51020", "-discovery-port", "-1",
		"-library-id", "{6D2A9B1E0EAA4C0B9E5A50BE0000EAA5}"}, io.Discard)
	if err != nil || cfg.grpcPort != 51010 || cfg.httpPort != 51020 || cfg.discoveryPort != -1 ||
		cfg.libraryID != "6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5" {
		t.Errorf("ports and library id = %+v, %v", cfg, err)
	}
	for _, args := range [][]string{
		{"-store", "lib", "-dir", "music"},
		{"-import", "a"},
		{"-dir", "music", "-folder-playlists"},
		{"-id", "nope"},
		{"-library-id", "nope"},
		{"-grpc-port", "0"},
		{"-http-port", "70000"},
		{"-discovery-port", "0"},
		{"-discovery-port", "-2"},
		{"stray"},
	} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("parseFlags(%q) accepted", args)
		}
	}
	if _, err := parseFlags([]string{"-no-such-flag"}, io.Discard); err != errUsage {
		t.Errorf("unknown flag: %v, want errUsage", err)
	}
}

func TestServerConfig(t *testing.T) {
	cfg, _ := parseFlags([]string{"-grpc-port", "51010", "-http-port", "51020", "-discovery-port", "51224", "-answer-self", "-version", "9.9"}, io.Discard)
	id, _ := parseUUID("6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5")
	got := serverConfig(cfg, nil, id, "Name", quiet())
	if got.GRPCPort != 51010 || got.HTTPPort != 51020 || got.DiscoveryPort != 51224 || !got.AnswerOwnAddresses ||
		got.Version != "9.9" || got.ID != id || got.Name != "Name" {
		t.Errorf("server config = %+v", got)
	}
	cfg, _ = parseFlags([]string{"-discovery-port", "-1"}, io.Discard)
	if got := serverConfig(cfg, nil, id, "", quiet()); got.DiscoveryPort >= 0 {
		t.Errorf("-discovery-port -1 gives DiscoveryPort %d; the server needs a negative port to disable discovery", got.DiscoveryPort)
	}
}

func TestSourceIDIsKept(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := sourceID(ctx, st, "")
	if err != nil || first == ([16]byte{}) {
		t.Fatalf("first id %x, %v", first, err)
	}
	if again, _ := sourceID(ctx, st, ""); again != first {
		t.Errorf("second call: %x, want %x", again, first)
	}
	given, _ := sourceID(ctx, st, "6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5")
	if want, _ := parseUUID("6d2a9b1e-0eaa-4c0b-9e5a-50be0000eaa5"); given != want {
		t.Errorf("-id given: %x", given)
	}
	st.Close()
	st, _ = store.Open(dir, store.Options{})
	defer st.Close()
	if reopened, _ := sourceID(ctx, st, ""); reopened != first {
		t.Errorf("after reopening: %x, want %x (an -id flag is not kept)", reopened, first)
	}
	if kept, _ := st.Setting(ctx, sourceIDSetting); kept != formatUUID(first) {
		t.Errorf("kept %q, want %q", kept, formatUUID(first))
	}
}

// serveDaemon builds the daemon cfg describes, runs its imports and serves
// it on loopback listeners (discovery and the admin listener off).
func serveDaemon(t *testing.T, args ...string) (*daemon, *client.Client) {
	t.Helper()
	cfg, err := parseFlags(append(args, "-discovery-port", "-1", "-admin", ""), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d, err := newDaemon(ctx, cfg, quiet())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	d.runImports(ctx)
	grpcLn, _ := net.Listen("tcp4", "127.0.0.1:0")
	httpLn, _ := net.Listen("tcp4", "127.0.0.1:0")
	done := make(chan struct{})
	go func() { d.srv.ServeListeners(ctx, grpcLn, httpLn); close(done) }()
	<-d.srv.Ready()
	c, err := client.Dial(grpcLn.Addr().String(), client.Options{DeviceID: "0b1e5eaa-5c11-4e4a-9d00-c0ffee000003", HTTPPort: httpLn.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); cancel(); <-done; d.close() })
	return d, c
}

func TestStoreModeServes(t *testing.T) {
	ctx := context.Background()
	libDir := filepath.Join(t.TempDir(), "lib")
	media := mediaDir(t)
	d, c := serveDaemon(t, "-store", libDir, "-import", media, "-folder-playlists", "-name", "Daemon Library")
	info, _ := d.store.Info(ctx)
	if info.Name != "Daemon Library" {
		t.Errorf("library name %q", info.Name)
	}
	lists, err := c.Playlists(ctx, "")
	if err != nil || len(lists) != 1 || lists[0].GetTitle() != "Set" {
		t.Fatalf("playlists = %v, %v", lists, err)
	}
	tracks, err := c.Tracks(ctx, client.CollectionRequest())
	if err != nil || len(tracks) != 3 {
		t.Fatalf("tracks = %d, %v", len(tracks), err)
	}
	resp, err := c.Track(ctx, "", tracks[0].GetMetadata().GetId())
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if _, err := c.Download(ctx, resp.GetBlob().GetUrl().GetUrl(), &got); err != nil || got.Len() != len(wav(100)) {
		t.Errorf("download: %d bytes, %v", got.Len(), err)
	}
	kept, _ := d.store.Setting(ctx, sourceIDSetting)
	if id, err := parseUUID(kept); kept == "" || err != nil || id != d.id {
		t.Errorf("announced source id %x, kept in the store: %q", d.id, kept)
	}
}

// The store keeps the library across restarts: same identity, same tracks,
// and the announced name it was created with.
func TestStoreModeRestart(t *testing.T) {
	ctx := context.Background()
	libDir := filepath.Join(t.TempDir(), "lib")
	first, _ := serveDaemon(t, "-store", libDir, "-import", mediaDir(t), "-name", "Kept Name")
	firstInfo, _ := first.store.Info(ctx)
	firstID := first.id
	first.close()

	cfg, _ := parseFlags([]string{"-store", libDir, "-discovery-port", "-1"}, io.Discard)
	d, err := newDaemon(ctx, cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	info, _ := d.store.Info(ctx)
	if d.id != firstID || info != firstInfo {
		t.Errorf("after a restart: source %x library %+v, want %x %+v", d.id, info, firstID, firstInfo)
	}
	if code, body := call(t, d.admin.handler(), "GET", "/status", ""); code != 200 ||
		body["source"].(map[string]any)["name"] != "Kept Name" || body["stats"].(map[string]any)["tracks"].(float64) != 3 {
		t.Errorf("status after a restart = %d %v", code, body)
	}
}

func TestStoreModeFailsOnMissingImport(t *testing.T) {
	cfg, _ := parseFlags([]string{"-store", t.TempDir(), "-import", filepath.Join(t.TempDir(), "missing")}, io.Discard)
	if _, err := newDaemon(context.Background(), cfg, quiet()); err == nil {
		t.Error("a missing -import path was accepted")
	}
}

func TestDirModeServes(t *testing.T) {
	ctx := context.Background()
	_, c := serveDaemon(t, "-dir", mediaDir(t), "-name", "Folder")
	lists, err := c.Playlists(ctx, "")
	if err != nil || len(lists) != 1 || lists[0].GetTitle() != "Set" {
		t.Fatalf("playlists = %v, %v", lists, err)
	}
	if tracks, err := c.Tracks(ctx, client.CollectionRequest()); err != nil || len(tracks) != 3 {
		t.Errorf("tracks = %d, %v", len(tracks), err)
	}
}

// wavWithTitle is wav(ms) with a LIST/INFO chunk naming the title.
func wavWithTitle(ms int, title string) []byte {
	le := binary.LittleEndian
	value := append([]byte(title), 0)
	field := append(le.AppendUint32([]byte("INAM"), uint32(len(value))), value...)
	if len(value)%2 == 1 {
		field = append(field, 0)
	}
	list := append([]byte("INFO"), field...)
	data := append(wav(ms), le.AppendUint32([]byte("LIST"), uint32(len(list)))...)
	data = append(data, list...)
	le.PutUint32(data[4:8], uint32(len(data)-8))
	return data
}

// -dir reads tags, duration and keys (in any notation) from the files, as
// a store import reads them (RIFF INFO titles included).
func TestDirModeReadsTags(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	files := map[string][]byte{
		"tagged.mp3":  taggedMP3("TIT2", "Tagged Title", "TPE1", "Some Artist", "TKEY", "F#m", "TBPM", "124.5", "TPUB", "Label"),
		"camelot.mp3": taggedMP3("TIT2", "Camelot", "TKEY", "08A"),
		"plain.wav":   wav(2500),
		"info.wav":    wavWithTitle(1000, "Info Title"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := serveDaemon(t, "-dir", dir)
	tracks, err := d.admin.lib.Tracks(ctx)
	if err != nil || len(tracks) != 4 {
		t.Fatalf("tracks = %v, %v", tracks, err)
	}
	byFile := map[string]*library.Track{}
	for _, tr := range tracks {
		byFile[tr.Filename] = tr
	}
	if tr := byFile["tagged.mp3"]; tr.Title != "Tagged Title" || tr.Artist != "Some Artist" || tr.Key != 7 || tr.Label != "Label" ||
		tr.BPM == nil || *tr.BPM != 124.5 {
		t.Errorf("tagged.mp3 = %+v", tr)
	}
	if tr := byFile["camelot.mp3"]; tr.Key != 1 {
		t.Errorf("camelot.mp3 key = %d, want 1 (8A)", tr.Key)
	}
	if tr := byFile["plain.wav"]; tr.Title != "plain" || tr.Length != 2 || tr.Key != library.NoKey {
		t.Errorf("plain.wav = %+v", tr)
	}
	if tr := byFile["info.wav"]; tr.Title != "Info Title" || tr.Length != 1 {
		t.Errorf("info.wav = %+v", tr)
	}
	// The memory library announces the files' paths itself.
	if tr := byFile["plain.wav"]; !strings.HasSuffix(tr.Media.Path, "/plain.wav") || tr.Media.Size != int64(len(wav(2500))) {
		t.Errorf("plain.wav media = %+v", tr.Media)
	}
}
