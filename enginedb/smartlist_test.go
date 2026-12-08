package enginedb

import (
	"errors"
	"reflect"
	"testing"

	"enginedj-eaas/internal/synth"
)

func TestCompileRules(t *testing.T) {
	type R = [3]string
	for _, tc := range []struct {
		name, rules, sql string
		binds            []any
	}{
		{"report 16 example", synth.Rules("all", R{"ROUND(bpmAnalyzed)", "BETWEEN", "120 AND 130"}, R{"genre", "LIKE", "'%House%'"}),
			"(ROUND(bpmAnalyzed) BETWEEN ? AND ?) AND (genre LIKE ?) ", []any{int64(120), int64(130), "%House%"}},
		{"match other than all is OR", `{"match":"ALL","rules":[{"col":"genre","con":"=","param":"'A'","v":"2.20.0"},{"col":"genre","con":"=","param":"'B'","v":"2.20.0"}]}`,
			"(genre = ?) OR (genre = ?) ", []any{"A", "B"}},
		{"escape", synth.Rules("all", R{"title", "LIKE", `'%100\%%'`}), `(title LIKE ? ESCAPE '\' ) `, []any{`%100\%%`}},
		{"IS has no bind", synth.Rules("all", R{"comment", "IS NOT", "'false'"}), "(comment IS NOT NULL) ", nil},
		{"BEGINSWITH becomes LIKE", synth.Rules("all", R{"title", "BEGINSWITH", "'alpha%'"}), "(title LIKE ?) ", []any{"alpha%"}},
		{"key compatible", synth.Rules("all", R{"key", "IN", "(0,1,22,2)"}), "(key IN (?,?,?,?)) ", []any{int64(0), int64(1), int64(22), int64(2)}},
		{"bool", synth.Rules("all", R{"isAnalyzed", "=", "true"}), "(isAnalyzed = ?) ", []any{true}},
		{"stems", synth.Rules("all", R{"stemsStatus", "=", "true"}), "(stemsStatus NOT LIKE ?) ", []any{int64(0)}},
		{"unknown column is text", synth.Rules("all", R{"filename", "LIKE", "'%t1%'"}), "(filename LIKE ?) ", []any{"%t1%"}},
		{"newer rule skipped", `{"match":"all","rules":[{"col":"title","con":"LIKE","param":"'x'","v":"2.22.0"},{"col":"genre","con":"LIKE","param":"'y'","v":"2.20.0"}]}`,
			"(genre LIKE ?) ", []any{"y"}},
		{"no rules", `{"match":"all","rules":[],"rv":2}`, "", nil},
	} {
		sql, binds, err := compileRules(tc.rules)
		if err != nil || sql != tc.sql || !reflect.DeepEqual(binds, tc.binds) {
			t.Errorf("%s: %q %#v %v; want %q %#v", tc.name, sql, binds, err, tc.sql, tc.binds)
		}
	}
	for _, bad := range []string{`{"match":"all","rules":[`, `{"rules":[]}`, `{"match":"all","rules":[1]}`,
		`{"match":"all","rules":[]} x`, `{"match":"all","rules":[{"col":"key","con":"=","param":"99999999999999999999","v":"2.20.0"}]}`,
		`{"match":"all","rules":[{"col":"title","con":"=","v":"2.20.0"}]}`} {
		if _, _, err := compileRules(bad); !errors.Is(err, errRules) {
			t.Errorf("compileRules(%s) = %v, want a rules error", bad, err)
		}
	}
	if got := numberPlaceholders("(a = ?) AND (b IN (?,?)) ", 3); got != "(a = ?4) AND (b IN (?5,?6)) " {
		t.Errorf("numberPlaceholders = %q", got)
	}
}

func TestVersionAccepted(t *testing.T) {
	for v, want := range map[string]bool{"2.20.0": true, "2.21.0": true, "2.21.1": false, "2.22.0": false, "1.0.0": true,
		"2..0": true, "2.20": false, "2.20.0.1": false, "v2.20.0": false, "": false, "2.1024.0": false} {
		if got := versionAccepted(v); got != want {
			t.Errorf("versionAccepted(%q) = %v, want %v", v, got, want)
		}
	}
}
