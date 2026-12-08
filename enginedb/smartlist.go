package enginedb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Smartlist rules are compiled to an SQL fragment exactly as Engine DJ 5.1.0
// does (report 16): each rule's "col" and "con" are spliced verbatim, the
// "param" becomes bound values according to the column's kind, and the
// fragment is run by SQLite against the Track table. Whatever SQLite thinks
// of the result (a syntax error, an unknown column) is what Engine DJ
// answers too, so the outcome of hand-written or broken rules matches.

// paramKind classifies how a rule's param is bound.
type paramKind int

const (
	kindNumeric paramKind = iota // every integer becomes an int64 bind
	kindText                     // one TEXT bind (quotes stripped)
	kindBool                     // isAnalyzed / stemsStatus
)

// ruleColumns are the column strings Engine DJ knows; any other column is
// compiled as text (FilterType 15 has the text kind).
var ruleColumns = map[string]paramKind{
	"title": kindText, "artist": kindText, "album": kindText, "length": kindNumeric,
	"key": kindNumeric, "IFNULL(rating, 0)": kindNumeric, "comment": kindText, "label": kindText,
	"ROUND(bpmAnalyzed)": kindNumeric, "isAnalyzed": kindBool, "genre": kindText, "year": kindNumeric,
	"fileType": kindText, "dateAdded": kindNumeric, "stemsStatus": kindBool,
}

var ruleNumber = regexp.MustCompile(`\b\d+\b`)

// errRules wraps every rule error; Engine DJ turns them all into ABORTED
// "Unable to read tracks".
var errRules = errors.New("enginedb: smartlist rules")

// compileRules returns the SQL fragment of a Smartlist.rules value with
// unnumbered '?' placeholders and its binds in placeholder order.
func compileRules(rules string) (string, []any, error) {
	if rules == "" {
		return "", nil, nil
	}
	var top map[string]json.RawMessage
	if err := strictJSON(rules, &top); err != nil {
		return "", nil, fmt.Errorf("%w: %v", errRules, err)
	}
	var match string
	if err := field(top, "match", &match); err != nil {
		return "", nil, err
	}
	joiner := "OR "
	if match == "all" {
		joiner = "AND "
	}
	raw, ok := top["rules"]
	if !ok {
		return "", nil, fmt.Errorf("%w: key 'rules' not found", errRules)
	}
	list, err := ruleElements(raw)
	if err != nil {
		return "", nil, err
	}
	var out strings.Builder
	var binds []any
	first := true
	for _, r := range list {
		var rule map[string]json.RawMessage
		if err := json.Unmarshal(r, &rule); err != nil || rule == nil {
			return "", nil, fmt.Errorf("%w: rule is not an object", errRules)
		}
		var v, col, con, param string
		if err := field(rule, "v", &v); err != nil {
			return "", nil, err
		}
		if !versionAccepted(v) {
			continue // newer rule versions are skipped silently
		}
		for _, f := range []struct {
			name string
			dst  *string
		}{{"col", &col}, {"param", &param}, {"con", &con}} {
			if err := field(rule, f.name, f.dst); err != nil {
				return "", nil, err
			}
		}
		if !first {
			out.WriteString(joiner)
		}
		first = false
		kind, known := ruleColumns[col]
		if !known {
			kind = kindText
		}
		escape := false
		switch kind {
		case kindNumeric:
			for _, m := range ruleNumber.FindAllString(param, -1) {
				n, err := strconv.ParseInt(m, 10, 64)
				if err != nil {
					return "", nil, fmt.Errorf("%w: Smartlist rule value is out of range %s", errRules, m)
				}
				binds = append(binds, n)
			}
			param = ruleNumber.ReplaceAllString(param, "?")
		case kindText:
			if len(param) > 1 && param[0] == '\'' && param[len(param)-1] == '\'' {
				param = param[1 : len(param)-1]
			}
			escape = strings.Contains(param, `\`)
			if con == "IS NOT" || con == "IS" {
				param = "NULL"
			} else {
				if strings.Contains(con, "WITH") {
					con = "LIKE"
				}
				binds = append(binds, param)
				param = "?"
			}
		case kindBool:
			if col == "stemsStatus" {
				if param == "true" {
					con = "NOT LIKE"
				} else {
					con = "LIKE"
				}
				binds = append(binds, int64(0))
			} else {
				// std::boolalpha extraction; on failure Engine DJ binds an
				// uninitialised bool, here false.
				binds = append(binds, strings.HasPrefix(param, "true"))
			}
			param = "?"
		}
		out.WriteString("(" + col + " " + con + " " + param)
		if escape {
			out.WriteString(` ESCAPE '\' ) `)
		} else {
			out.WriteString(") ")
		}
	}
	return out.String(), binds, nil
}

// strictJSON parses like nlohmann::json::parse: one value, nothing after it.
func strictJSON(s string, v any) error {
	dec := json.NewDecoder(strings.NewReader(s))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err == nil {
		return errors.New("trailing data")
	}
	return nil
}

// field reads a string member, failing like json::at(key).get<string>().
func field(obj map[string]json.RawMessage, key string, dst *string) error {
	raw, ok := obj[key]
	if !ok {
		return fmt.Errorf("%w: key '%s' not found", errRules, key)
	}
	if err := json.Unmarshal(raw, dst); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("%w: type of '%s' must be string", errRules, key)
	}
	return nil
}

// ruleElements iterates "rules" the nlohmann way: null has no elements, an
// array its items, an object its values in key order, a primitive itself.
func ruleElements(raw json.RawMessage) ([]json.RawMessage, error) {
	t := bytes.TrimSpace(raw)
	switch {
	case bytes.Equal(t, []byte("null")):
		return nil, nil
	case len(t) > 0 && t[0] == '[':
		var list []json.RawMessage
		err := json.Unmarshal(t, &list)
		return list, err
	case len(t) > 0 && t[0] == '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(t, &obj); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		list := make([]json.RawMessage, len(keys))
		for i, k := range keys {
			list[i] = obj[k]
		}
		return list, nil
	}
	return []json.RawMessage{t}, nil
}

// versionAccepted is Engine DJ's per-rule "v" gate: "A.B.C" with digits
// only, exactly two dots, components below 1024, at most 2.21.0.
func versionAccepted(v string) bool {
	if v == "" || strings.Count(v, ".") != 2 {
		return false
	}
	var parts [3]uint64
	for i, p := range strings.Split(v, ".") {
		for _, c := range p {
			if c < '0' || c > '9' {
				return false
			}
			parts[i] = parts[i]*10 + uint64(c-'0')
			if parts[i] >= 1024 {
				return false
			}
		}
	}
	return parts[0]<<20|parts[1]<<10|parts[2] < 0x205401
}

// numberPlaceholders appends N (counting from after first) to every '?' of
// a fragment, as Engine DJ's query builder does when it splices rules in.
func numberPlaceholders(frag string, first int) string {
	var b strings.Builder
	n := first
	for i := 0; i < len(frag); i++ {
		b.WriteByte(frag[i])
		if frag[i] == '?' {
			n++
			b.WriteString(strconv.Itoa(n))
		}
	}
	return b.String()
}
