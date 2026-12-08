package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"enginedj-eaas/library"
)

// OpenMedia opens the audio file of the track whose Media.Path is exactly
// path. Any other path is forbidden (library.ErrForbidden); a track whose
// file is missing, not a regular file or empty is not found
// (library.ErrNotFound), as Engine DJ answers 404 for library tracks it
// cannot read. The file is checked now, not as of the last Rescan.
func (s *Store) OpenMedia(ctx context.Context, path string) (library.MediaFile, error) {
	var stored string
	err := s.db.QueryRowContext(ctx, `SELECT path FROM track WHERE path = ?`, filepath.FromSlash(path)).Scan(&stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, library.ErrForbidden
	case err != nil:
		return nil, err
	case announcedPath(stored) != path:
		return nil, library.ErrForbidden
	}
	f, err := os.Open(stored)
	if err != nil {
		return nil, library.ErrNotFound
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		f.Close()
		return nil, library.ErrNotFound
	}
	return &mediaFile{File: f, info: info}, nil
}

// mediaFile is an open audio file.
type mediaFile struct {
	*os.File
	info os.FileInfo
}

func (f *mediaFile) Size() int64        { return f.info.Size() }
func (f *mediaFile) ModTime() time.Time { return f.info.ModTime() }

// announcedPath is the form players see and request back: the absolute
// path with forward slashes, as Engine DJ announces it ("C:/Music/x.mp3").
func announcedPath(path string) string { return filepath.ToSlash(path) }

// absPath makes path absolute and clean; a Windows drive letter is
// upper-cased, as Engine DJ announces it.
func absPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if vol := filepath.VolumeName(abs); len(vol) == 2 && vol[1] == ':' {
		abs = strings.ToUpper(vol) + abs[2:]
	}
	return abs, nil
}

// pathKey identifies a file for duplicate detection: file names are
// case-insensitive on Windows and (by default) macOS.
func pathKey(path string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}
