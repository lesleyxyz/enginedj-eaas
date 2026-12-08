package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
)

// lockDir makes dir unreadable until the test ends (skipping the test when
// that is not possible here, e.g. as root).
func lockDir(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		user := os.Getenv("USERNAME")
		if out, err := exec.Command("icacls", dir, "/deny", user+":(RD)").CombinedOutput(); err != nil {
			t.Skipf("cannot lock %s: %v %s", dir, err, out)
		}
		t.Cleanup(func() { exec.Command("icacls", dir, "/remove:d", user).Run() })
	} else {
		if err := os.Chmod(dir, 0); err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) })
	}
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("locked folders stay readable here")
	}
}

// scanned scans root into a new memory library and renders its playlist
// tree ("Title[children]") and track file names.
func scanned(t *testing.T, root string) (tree string, files []string) {
	t.Helper()
	lib := memory.New("", "")
	if _, _, err := scan(lib, root, quiet()); err != nil {
		t.Fatalf("scan: %v", err)
	}
	ctx := context.Background()
	lists, _ := lib.Playlists(ctx)
	var render func([]*library.Playlist) string
	render = func(ls []*library.Playlist) string {
		var parts []string
		for _, l := range ls {
			parts = append(parts, l.Title+"["+render(l.Children)+"]")
		}
		return strings.Join(parts, " ")
	}
	tracks, _ := lib.Tracks(ctx)
	for _, tr := range tracks {
		files = append(files, tr.Filename)
	}
	slices.Sort(files)
	return render(lists), files
}

func writeWAVs(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, wav(100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// An unreadable sub-folder (System Volume Information on a drive root, a
// folder of another user) is skipped instead of failing the whole scan.
func TestDirScanSkipsUnreadableFolders(t *testing.T) {
	root := t.TempDir()
	writeWAVs(t, root, "root.wav", "Set/a.wav", "Locked/z.wav")
	lockDir(t, filepath.Join(root, "Locked"))
	tree, files := scanned(t, root)
	if tree != "Set[]" || !slices.Equal(files, []string{"a.wav", "root.wav"}) {
		t.Errorf("scan = %q %v", tree, files)
	}
}

// As a store import, -dir does not enter hidden or system folders
// ($RECYCLE.BIN, .Trash) and skips macOS resource forks ("._" files).
func TestDirScanSkipsHiddenFoldersAndResourceForks(t *testing.T) {
	root := t.TempDir()
	writeWAVs(t, root, "Set/a.wav", "Set/._a.wav", "._root.wav", ".Trashes/old.wav", "$RECYCLE.BIN/gone.wav")
	tree, files := scanned(t, root)
	if tree != "Set[]" || !slices.Equal(files, []string{"a.wav"}) {
		t.Errorf("scan = %q %v", tree, files)
	}
}

// A linked music folder is served: the walk starts at the link's target.
func TestDirScanFollowsLinkedRoot(t *testing.T) {
	target := t.TempDir()
	writeWAVs(t, target, "Set/a.wav", "b.wav")
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("cannot create symbolic links here:", err)
	}
	if tree, files := scanned(t, link); tree != "Set[]" || len(files) != 2 {
		t.Errorf("scan through a link = %q %v", tree, files)
	}
}
