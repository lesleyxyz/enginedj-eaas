package enginedb

import (
	"strings"
	"unicode/utf8"
)

// Engine DJ resolves Track.path with Boost.Filesystem (report 17): relative
// paths are appended to the "Engine Library" folder, the result is
// normalised lexically ("." dropped, ".." pops the previous element, no
// filesystem access, no case changes), the root name's first character is
// upper-cased and every separator becomes '/'. The /download validator goes the other way:
// it makes the requested path relative to the library folder (element-wise,
// case-sensitive above the folder) and looks for a Track whose path equals
// it ASCII-case-insensitively.

// winPath is a path split the way Boost does on Windows.
type winPath struct {
	name  string   // root name: "C:", "streaming:" or `\\server`, "" when absent
	dir   bool     // a root directory follows the root name
	elems []string // file name elements; separators are not elements
	slash bool     // the path ends with a separator after an element
}

func isSep(c byte) bool { return c == '/' || c == '\\' }

// A root name is a device name, [A-Za-z][A-Za-z0-9$]*: (a drive letter, but
// also "streaming:" or "net:", report 17), or `\\server`.
func parsePath(p string) winPath {
	var w winPath
	rest := p
	switch {
	case deviceNameLen(p) > 0:
		n := deviceNameLen(p)
		w.name, rest = p[:n], p[n:]
	case len(p) >= 3 && isSep(p[0]) && isSep(p[1]) && !isSep(p[2]):
		end := 2
		for end < len(p) && !isSep(p[end]) {
			end++
		}
		w.name, rest = p[:end], p[end:]
	}
	if rest != "" && isSep(rest[0]) {
		w.dir = true
	}
	for _, e := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' }) {
		w.elems = append(w.elems, e)
	}
	w.slash = len(w.elems) > 0 && isSep(rest[len(rest)-1])
	return w
}

func isLetter(c byte) bool { u := c &^ 0x20; return 'A' <= u && u <= 'Z' }

// deviceNameLen is the length of a leading [A-Za-z][A-Za-z0-9$]*: (colon
// included), 0 when there is none.
func deviceNameLen(p string) int {
	if p == "" || !isLetter(p[0]) {
		return 0
	}
	for i := 1; i < len(p); i++ {
		switch c := p[i]; {
		case c == ':':
			return i + 1
		case !isLetter(c) && !('0' <= c && c <= '9') && c != '$':
			return 0
		}
	}
	return 0
}

// absolute reports Boost's Windows is_absolute: a root name and a root
// directory (a leading separator alone is "root-relative").
func (w winPath) absolute() bool { return w.name != "" && w.dir }

// generic renders the path with '/' separators.
func (w winPath) generic() string {
	var b strings.Builder
	b.WriteString(strings.ReplaceAll(w.name, `\`, "/"))
	if w.dir {
		b.WriteByte('/')
	}
	b.WriteString(strings.Join(w.elems, "/"))
	return b.String()
}

// normal is Boost's lexically_normal: "." elements are dropped, ".." removes
// the previous element unless there is none (or it is ".." itself), and a
// trailing separator leaves a final ".".
func (w winPath) normal() winPath {
	out := winPath{name: w.name, dir: w.dir}
	for _, e := range w.elems {
		switch {
		case e == ".":
		case e == ".." && len(out.elems) > 0 && out.elems[len(out.elems)-1] != "..":
			out.elems = out.elems[:len(out.elems)-1]
		default:
			out.elems = append(out.elems, e)
		}
	}
	if w.slash || (len(w.elems) > 0 && w.elems[len(w.elems)-1] == ".") {
		out.elems = append(out.elems, ".")
	}
	if out.name == "" && !out.dir && len(out.elems) == 0 {
		out.elems = []string{"."}
	}
	return out
}

// upperRootName upper-cases the first character of a root name ("c:" ->
// "C:", "streaming:" -> "Streaming:"), as Engine DJ's root key does; a
// `\\server` name is unchanged.
func upperRootName(name string) string {
	if name != "" && isLetter(name[0]) {
		return strings.ToUpper(name[:1]) + name[1:]
	}
	return name
}

// mediaPath returns the absolute path Engine DJ announces for a Track.path
// (without the angle brackets): the library root joined with relative paths,
// normalised, '/' only, the root name's first character upper-cased. A NULL
// or empty path gives the library folder itself. A net:// path keeps its
// spelling, and Engine DJ puts back the '/' that normalising drops.
// Streaming tracks (Engine DJ 5.4.0 stores their streaming:// URI as the
// path, report 26) come out as "Streaming:/<service>/Track/<id>".
func mediaPath(root, dbPath string) string {
	if strings.HasPrefix(dbPath, "net://") {
		g := parsePath(dbPath).normal().generic() // "net:/host/x"
		return g[:4] + "/" + g[4:]
	}
	p := dbPath
	if !parsePath(dbPath).absolute() {
		p = appendPath(root, dbPath)
	}
	w := parsePath(p).normal()
	w.name = upperRootName(w.name)
	return w.generic()
}

// appendPath is Boost v3 path::append: no separator is added when the
// appended path starts with one (or the base ends with one, or ':').
func appendPath(base, p string) string {
	switch {
	case p == "":
		return base
	case isSep(p[0]), base == "", isSep(base[len(base)-1]), base[len(base)-1] == ':':
		return base + p
	}
	return base + `\` + p
}

// lowerBeforeColon lower-cases what precedes the first ':' (the drive
// letter); without a ':' the whole string is lowered (Engine DJ's volume id).
func lowerBeforeColon(s string) string {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return strings.ToLower(s[:i]) + s[i:]
	}
	return strings.ToLower(s)
}

// rootKey is the key Engine DJ registers a library under and looks request
// paths up with: the root name (upper-cased), the leading '/' of a POSIX
// path, or nothing. Engine DJ upper-cases only the first character; the two
// agree for drive letters, so a request is matched with the same result for
// any library on a drive.
func rootKey(p string) string {
	w := parsePath(p)
	switch {
	case w.name != "":
		return strings.ToUpper(strings.ReplaceAll(w.name, `\`, "/"))
	case w.dir:
		return "/"
	}
	return ""
}

// relativeToRoot returns the Track.path a /download request names: the
// request made relative to the library root with Boost's lexically_relative
// (element-wise and case-sensitive except for the drive letter, ".."
// segments are not resolved), '/' separators. ok is false when the request
// cannot belong to this library (invalid UTF-8, another volume, not
// absolute).
func relativeToRoot(root, request string) (rel string, ok bool) {
	if !utf8.ValidString(request) || rootKey(request) == "" || rootKey(request) != rootKey(root) {
		return "", false
	}
	p, base := parsePath(lowerBeforeColon(request)), parsePath(lowerBeforeColon(root))
	if p.name != base.name || p.dir != base.dir {
		return "", false
	}
	i := 0
	for i < len(p.elems) && i < len(base.elems) && p.elems[i] == base.elems[i] {
		i++
	}
	n := 0
	for _, e := range base.elems[i:] {
		switch e {
		case "..":
			n--
		case ".":
		default:
			n++
		}
	}
	if n < 0 {
		return "", false
	}
	parts := make([]string, 0, n+len(p.elems)-i)
	for ; n > 0; n-- {
		parts = append(parts, "..")
	}
	parts = append(parts, p.elems[i:]...)
	if len(parts) == 0 {
		return ".", true
	}
	return strings.Join(parts, "/"), true
}
