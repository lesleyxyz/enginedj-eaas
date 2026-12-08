package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"enginedj-eaas/library"
	"enginedj-eaas/library/memory"
)

var audioExtensions = map[string]bool{
	".mp3": true, ".m4a": true, ".mp4": true, ".aac": true, ".flac": true, ".wav": true,
	".aif": true, ".aiff": true, ".ogg": true, ".alac": true,
}

// scan adds every audio file under root with its tags, duration and
// artwork (see describe); files directly in a sub-folder join that folder's
// playlist (nested folders nest playlists). As a store import, it does not
// enter hidden and system folders ("." or "$" prefix) and skips macOS
// resource forks ("._" files); a sub-folder that cannot be read is skipped
// with a warning. Only an unreadable root is an error.
func scan(lib *memory.Library, root string, logger *slog.Logger) (int, int, error) {
	if link, err := os.Lstat(root); err == nil && !link.IsDir() {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved // WalkDir does not enter a linked root
		}
	}
	playlists := map[string]string{} // folder -> playlist id
	var tracks, lists int
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		switch {
		case err != nil:
			if path == root {
				return err
			}
			logger.Warn("not served", "path", path, "err", err)
		case d.IsDir():
			if path != root && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "$")) {
				return filepath.SkipDir
			}
		case strings.HasPrefix(d.Name(), "._"):
		case audioExtensions[strings.ToLower(filepath.Ext(path))]:
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	sort.Strings(paths)
	members := map[string][]library.TrackID{}
	for _, path := range paths {
		t, art := describe(path)
		id, err := lib.AddTrack(t, memory.Media{File: path}, art, nil)
		if err != nil {
			return 0, 0, err
		}
		tracks++
		folder := filepath.Dir(path)
		if rel, _ := filepath.Rel(root, folder); rel != "." {
			members[folder] = append(members[folder], id)
		}
	}
	var folders []string
	for folder := range members {
		for f := folder; ; f = filepath.Dir(f) {
			if rel, _ := filepath.Rel(root, f); rel == "." || strings.HasPrefix(rel, "..") {
				break
			}
			folders = append(folders, f)
		}
	}
	sort.Strings(folders)
	for _, folder := range folders {
		if _, done := playlists[folder]; done {
			continue
		}
		parent := playlists[filepath.Dir(folder)]
		id, err := lib.AddPlaylist(parent, filepath.Base(folder), members[folder]...)
		if err != nil {
			return 0, 0, err
		}
		playlists[folder] = id
		lists++
	}
	return tracks, lists, nil
}
