package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"enginedj-eaas/audioinfo"
	"enginedj-eaas/library"
)

// audioExtensions are the file types Import takes (case-insensitive).
var audioExtensions = map[string]bool{
	".mp3": true, ".m4a": true, ".mp4": true, ".aac": true, ".flac": true, ".wav": true,
	".aif": true, ".aiff": true, ".ogg": true, ".alac": true,
}

// flushInterval spaces out the changes a long import or rescan reports,
// so that players refresh now and then rather than once per file.
const flushInterval = 2 * time.Second

// ImportResult summarises an Import.
type ImportResult struct {
	Added            int         `json:"added"`
	Updated          int         `json:"updated"`
	PlaylistsCreated int         `json:"playlists_created"`
	Skipped          []FileIssue `json:"skipped,omitempty"` // not audio, empty, …
	Failed           []FileIssue `json:"failed,omitempty"`  // unreadable, …
}

// FileIssue names a file Import or Rescan did not take, and why.
type FileIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Import adds an audio file, or every audio file below a folder, to the
// library: tags (title falling back to the file name), length, embedded
// artwork. A file already in the library is re-read and updated in place;
// its rating, date added, analysis, cues and playlists are kept. With
// Options.FolderPlaylists a folder import mirrors its sub-folders as
// nested playlists (the folder's own files join none), reusing playlists of
// the same name.
//
// Files that cannot be taken are listed in the result; only a failure to
// reach path, ctx ending or the store closing (ErrClosed) is an error. The
// result then covers the files done.
func (s *Store) Import(ctx context.Context, path string) (ImportResult, error) {
	var res ImportResult
	if err := s.stopped(ctx); err != nil {
		return res, err
	}
	root, err := absPath(path)
	if err != nil {
		return res, fmt.Errorf("store: import %s: %w", path, err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return res, fmt.Errorf("store: import: %w", err)
	}
	imp := &importer{batch: newBatch(s), res: &res}
	defer imp.flush(ctx)
	if !info.IsDir() {
		if !isAudioFile(root) {
			res.Skipped = append(res.Skipped, FileIssue{root, "not an audio file"})
			return res, nil
		}
		return res, imp.file(ctx, root, "")
	}
	if link, err := os.Lstat(root); err == nil && !link.IsDir() {
		// A link to a folder: WalkDir does not enter link roots.
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			if root, err = absPath(resolved); err != nil {
				return res, fmt.Errorf("store: import %s: %w", path, err)
			}
		}
	}
	for _, file := range imp.walk(root) {
		folder := ""
		if s.opts.FolderPlaylists {
			if rel, err := filepath.Rel(root, filepath.Dir(file)); err == nil && rel != "." {
				folder = filepath.ToSlash(rel)
			}
		}
		if err := imp.file(ctx, file, folder); err != nil {
			return res, err
		}
	}
	return res, nil
}

func isAudioFile(name string) bool {
	return audioExtensions[strings.ToLower(filepath.Ext(name))] && !strings.HasPrefix(filepath.Base(name), "._")
}

// importer carries the state of one Import.
type importer struct {
	batch
	res *ImportResult
}

// walk lists the audio files below root in tree order (each folder's
// entries by name), noting the rest. Hidden and system folders ("." or "$"
// prefix) are not entered.
func (imp *importer) walk(root string) []string {
	var files []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			imp.res.Failed = append(imp.res.Failed, FileIssue{p, err.Error()})
		case d.IsDir():
			if p != root && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "$")) {
				return filepath.SkipDir
			}
		case strings.HasPrefix(d.Name(), "._"):
			imp.res.Skipped = append(imp.res.Skipped, FileIssue{p, "macOS resource fork"})
		case !isAudioFile(p):
			imp.res.Skipped = append(imp.res.Skipped, FileIssue{p, "not an audio file"})
		default:
			files = append(files, p)
		}
		return nil
	})
	return files
}

// file imports one file; only a cancelled ctx or a closed store stops the
// import.
func (imp *importer) file(ctx context.Context, path, folder string) error {
	if err := imp.s.stopped(ctx); err != nil {
		return err
	}
	m, err := imp.s.readFile(ctx, path)
	switch {
	case errors.Is(err, errEmptyFile):
		imp.res.Skipped = append(imp.res.Skipped, FileIssue{path, err.Error()})
		return nil
	case err != nil:
		if err := imp.s.stopped(ctx); err != nil {
			return err
		}
		imp.res.Failed = append(imp.res.Failed, FileIssue{path, err.Error()})
		return nil
	}
	var (
		changes changeSet
		update  fileUpdate
		created int
	)
	err = imp.s.write(ctx, func(tx *sql.Tx) error {
		var (
			id  int64
			err error
		)
		changes, created = changeSet{}, 0
		if id, update, err = imp.s.upsertTrack(ctx, tx, m); err != nil {
			return err
		}
		switch update {
		case trackAdded:
			changes.list("0")
		case trackUpdated:
			changes.track(imp.s.trackID(id))
		}
		if folder == "" {
			return nil
		}
		list, n, err := folderPlaylist(ctx, tx, folder)
		if err != nil {
			return err
		}
		created, changes.hierarchy = n, n > 0
		if k, err := appendMembers(ctx, tx, list, []int64{id}); err != nil || k == 0 {
			return err
		}
		return listChanged(ctx, tx, &changes, list)
	})
	if err != nil {
		if err := imp.s.stopped(ctx); err != nil {
			return err
		}
		imp.res.Failed = append(imp.res.Failed, FileIssue{path, err.Error()})
		return nil
	}
	if update == trackAdded {
		imp.res.Added++
	} else {
		imp.res.Updated++
	}
	imp.res.PlaylistsCreated += created
	imp.add(ctx, &changes)
	return nil
}

// batch collects the changes of a long operation (Import, Rescan) and
// tells watchers every flushInterval and at the end, so that players
// refresh now and then rather than once per file.
type batch struct {
	s       *Store
	pending changeSet
	flushed time.Time
	touched bool // tracks changed since the last flush: smartlists may have too
}

func newBatch(s *Store) batch { return batch{s: s, flushed: time.Now()} }

// add records the changes of one file.
func (b *batch) add(ctx context.Context, c *changeSet) {
	b.pending.merge(c)
	b.touched = b.touched || len(c.tracks) > 0 || c.listSeen["0"]
	if time.Since(b.flushed) >= flushInterval {
		b.flush(ctx)
	}
}

// flush tells watchers what changed since the last flush (every smartlist
// when tracks changed).
func (b *batch) flush(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	if b.touched {
		if err := b.s.smartlistsChanged(ctx, b.s.db, &b.pending); err != nil {
			b.s.log.Warn("listing smartlists", "err", err)
		}
	}
	b.s.publish(&b.pending)
	b.flushed, b.touched = time.Now(), false
}

// folderPlaylist returns the playlist mirroring folder (slash-separated,
// relative to the import root), creating the missing playlists along the
// way; n counts those created.
func folderPlaylist(ctx context.Context, tx *sql.Tx, folder string) (id int64, n int, err error) {
	var parent sql.NullInt64
	for _, name := range strings.Split(folder, "/") {
		err = tx.QueryRowContext(ctx, `SELECT id FROM list WHERE parent_id IS ? AND kind = 1 AND title = ? ORDER BY position, id LIMIT 1`,
			parent, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = insertList(ctx, tx, library.PlayList, "", parent, name, "")
			n++
		}
		if err != nil {
			return 0, n, err
		}
		parent = sql.NullInt64{Int64: id, Valid: true}
	}
	return id, n, nil
}

// errEmptyFile marks files that are skipped rather than failed.
var errEmptyFile = errors.New("empty file")

// fileMeta is what Import and Rescan read from an audio file.
type fileMeta struct {
	path    string
	size    int64
	mtime   int64 // unix nanoseconds
	tags    fileTags
	length  int // seconds
	picture *picture
}

// readFile reads an audio file's tags, length and artwork. Unreadable tags,
// unsupported formats and undecodable pictures only lose that information.
func (s *Store) readFile(ctx context.Context, path string) (*fileMeta, error) {
	m, err := readMeta(path, s.log)
	if err != nil {
		return nil, err
	}
	if m.picture, err = s.preparePicture(ctx, m.tags.picture); err != nil {
		if err := s.stopped(ctx); err != nil {
			return nil, err
		}
		s.log.Warn("artwork skipped", "path", path, "err", err)
	}
	m.tags.picture = nil
	return m, nil
}

// readMeta reads an audio file's tags and length; the embedded picture is
// left in m.tags.picture.
func readMeta(path string, log *slog.Logger) (*fileMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case !st.Mode().IsRegular():
		return nil, fmt.Errorf("not a regular file")
	case st.Size() == 0:
		return nil, errEmptyFile
	}
	m := &fileMeta{path: path, size: st.Size(), mtime: st.ModTime().UnixNano()}
	if m.tags, err = readTags(f, st.Size()); err != nil {
		log.Debug("no tags", "path", path, "err", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err == nil {
		if info, err := audioinfo.Read(f); err == nil {
			m.length = int(info.Duration / time.Second)
		} else {
			log.Debug("no length", "path", path, "err", err)
		}
	}
	return m, nil
}

// ReadTrack reads what Import takes from an audio file, for backends that
// keep their tracks themselves: the track (Title, falling back to the file
// name, Artist, Album, Genre, Comment, Label, Composer, Remixer, Year, Key,
// BPM from the tags; Filename; Length in whole seconds; Media with the
// announced absolute path and the file size) and the embedded picture as
// the file stores it (JPEG, PNG, …; nil when there is none). ID, Rating,
// DateAdded and ArtworkID are left for the backend to assign. Damaged or
// missing tags only lose that information; an error means the file could
// not be read, is not a regular file or is empty.
func ReadTrack(path string) (library.Track, []byte, error) {
	abs, err := absPath(path)
	if err != nil {
		return library.Track{}, nil, fmt.Errorf("store: %s: %w", path, err)
	}
	m, err := readMeta(abs, slog.New(slog.DiscardHandler))
	if err != nil {
		return library.Track{}, nil, fmt.Errorf("store: %s: %w", path, err)
	}
	t := &m.tags
	return library.Track{
		Title: title(m), Artist: t.artist, Album: t.album, Genre: t.genre, Comment: t.comment, Label: t.label,
		Composer: t.composer, Remixer: t.remixer, Filename: filepath.Base(abs), Key: t.key, Year: t.year,
		Length: m.length, BPM: t.bpm, Media: library.Media{Path: announcedPath(abs), Size: m.size},
	}, t.picture, nil
}

// fileUpdate is what writing a file's metadata did to the library.
type fileUpdate int

const (
	trackUnchanged fileUpdate = iota // a known track, read again, with the same metadata
	trackUpdated                     // a known track whose metadata changed
	trackAdded                       // a new track
)

// upsertTrack inserts a new file or updates the track already holding it.
func (s *Store) upsertTrack(ctx context.Context, tx *sql.Tx, m *fileMeta) (int64, fileUpdate, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM track WHERE path_key = ?`, pathKey(m.path)).Scan(&id)
	switch {
	case err == nil:
		changed, err := s.updateTrackFile(ctx, tx, id, m)
		if changed {
			return id, trackUpdated, err
		}
		return id, trackUnchanged, err
	case !errors.Is(err, sql.ErrNoRows):
		return 0, 0, err
	}
	art, err := storePicture(ctx, tx, m.picture)
	if err != nil {
		return 0, 0, err
	}
	t := &m.tags
	res, err := tx.ExecContext(ctx, `INSERT INTO track (path, path_key, filename, size, mtime, title, artist, album, genre,
		comment, label, composer, remixer, musical_key, year, length, bpm, date_added, artwork_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.path, pathKey(m.path), filepath.Base(m.path), m.size, m.mtime, title(m), t.artist, t.album, t.genre,
		t.comment, t.label, t.composer, t.remixer, keyValue(t.key), t.year, m.length, bpmValue(t.bpm), s.now().Unix(), art)
	if err != nil {
		return 0, 0, err
	}
	id, err = res.LastInsertId()
	return id, trackAdded, err
}

// updateTrackFile replaces what a track took from its file (and the path's
// spelling, which may differ in case) and reports whether any of it
// changed; the file's size and modification time do not count. The
// rating, date added, analysed tempo and a key the tags do not replace
// stay. A picture the track no longer uses is deleted at once unless
// another track uses it. A track that no longer exists is
// library.ErrNotFound.
func (s *Store) updateTrackFile(ctx context.Context, tx *sql.Tx, id int64, m *fileMeta) (bool, error) {
	var oldArt sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT artwork_id FROM track WHERE id = ?`, id).Scan(&oldArt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, library.ErrNotFound
	case err != nil:
		return false, err
	}
	art, err := storePicture(ctx, tx, m.picture)
	if err != nil {
		return false, err
	}
	t := &m.tags
	res, err := tx.ExecContext(ctx, `UPDATE track SET path = ?1, filename = ?2, title = ?3, artist = ?4, album = ?5,
		genre = ?6, comment = ?7, label = ?8, composer = ?9, remixer = ?10, musical_key = COALESCE(?11, musical_key),
		year = ?12, length = ?13, bpm = ?14, artwork_id = ?15
		WHERE id = ?16 AND (path IS NOT ?1 OR filename IS NOT ?2 OR title IS NOT ?3 OR artist IS NOT ?4
			OR album IS NOT ?5 OR genre IS NOT ?6 OR comment IS NOT ?7 OR label IS NOT ?8 OR composer IS NOT ?9
			OR remixer IS NOT ?10 OR musical_key IS NOT COALESCE(?11, musical_key) OR year IS NOT ?12
			OR length IS NOT ?13 OR bpm IS NOT ?14 OR artwork_id IS NOT ?15)`,
		m.path, filepath.Base(m.path), title(m), t.artist, t.album, t.genre, t.comment, t.label, t.composer, t.remixer,
		keyValue(t.key), t.year, m.length, bpmValue(t.bpm), art, id)
	if err != nil {
		return false, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	res, err = tx.ExecContext(ctx, `UPDATE track SET size = ?, mtime = ?, missing = 0 WHERE id = ?`, m.size, m.mtime, id)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, cmp.Or(err, library.ErrNotFound)
	}
	if oldArt.Valid && oldArt != art {
		if err := dropArtwork(ctx, tx, oldArt.Int64); err != nil {
			return false, err
		}
	}
	return changed > 0, nil
}

// title is the tagged title or the file name without its extension.
func title(m *fileMeta) string {
	if m.tags.title != "" {
		return m.tags.title
	}
	base := filepath.Base(m.path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}
