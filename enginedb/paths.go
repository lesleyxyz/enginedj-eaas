package enginedb

import (
	"strings"
	"unicode/utf8"
)

// Engine DJ resolves Track.path with Boost.Filesystem (report 17): relative
// paths are appended to the "Engine Library" folder, the result is
// normalised lexically ("." dropped, ".." pops the previous element, no
// filesystem access, no case changes), the drive letter is upper-cased and
// every separator becomes '/'. The /download validator goes the other way:
// it makes the requested path relative to the library folder (element-wise,
// case-sensitive above the folder) and looks for a Track whose path equals
// it ASCII-case-insensitively.

// winPath is a path split the way Boost does on Windows.
type winPath struct {
	name  string   // root name: "C:" or `\\server`, "" when absent
	dir   bool     // a root directory follows the root name
	elems []string // file name elements; separators are not elements
	slash bool     // the path ends with a separator after an element
}

func isSep(c byte) bool { return c == '/' || c == '\\' }

func parsePath(p string) winPath {
	var w winPath
	rest := p
	switch {
	case len(p) >= 2 && p[1] == ':' && isLetter(p[0]):
		w.name, rest = p[:2], p[2:]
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

// upperDrive upper-cases a drive letter, as Engine DJ's root key does.
func upperDrive(name string) string {
	if len(name) == 2 && name[1] == ':' {
		return strings.ToUpper(name[:1]) + ":"
	}
	return name
}

// mediaPath returns the absolute path Engine DJ announces for a Track.path
// (without the angle brackets): the library root joined with relative paths,
// normalised, '/' only, upper-case drive letter. A NULL or empty path gives
// the library folder itself.
func mediaPath(root, dbPath string) string {
	p := dbPath
	if w := parsePath(dbPath); !w.absolute() && !strings.HasPrefix(dbPath, "net://") {
		p = appendPath(root, dbPath)
	}
	w := parsePath(p).normal()
	w.name = upperDrive(w.name)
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
// paths up with: the drive (upper-cased), the leading '/' of a POSIX path,
// or nothing.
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
