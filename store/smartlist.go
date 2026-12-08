package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"enginedj-eaas/library"
)

// Rules define a smartlist: the tracks matching all (or any) of the rules.
// Stored as JSON, e.g.
//
//	{"match": "all", "rules": [
//	  {"field": "genre", "op": "contains", "value": "house"},
//	  {"field": "bpm", "op": "between", "value": 120, "to": 126},
//	  {"field": "date_added", "op": "in_last_days", "value": 30}]}
type Rules struct {
	Match Match  `json:"match"` // empty means MatchAll
	Rules []Rule `json:"rules"`
}

// Match combines rules.
type Match string

const (
	MatchAll Match = "all"
	MatchAny Match = "any"
)

// Rule tests one track field.
//
// Text fields (title, artist, album, genre, comment, label) take contains,
// is and is_not, compared without regard to case. Numbers (bpm, year,
// rating) take is, is_not, less, greater and between (inclusive, upper
// bound in To); bpm is the rounded tempo players show, rating runs 0-100
// (20 per star). key takes is and is_not with a key in any notation
// ParseKey reads ("" = unknown). date_added takes in_last_days (Value =
// days) and is, is_not, less (before), greater (after) and between with
// dates as "2006-01-02" in local time. Unknown values (no tempo, no year,
// no key) only match is_not.
type Rule struct {
	Field Field `json:"field"`
	Op    Op    `json:"op"`
	Value Value `json:"value"`
	To    Value `json:"to,omitempty"`
}

// Field names a track field rules can test.
type Field string

const (
	FieldTitle     Field = "title"
	FieldArtist    Field = "artist"
	FieldAlbum     Field = "album"
	FieldGenre     Field = "genre"
	FieldComment   Field = "comment"
	FieldLabel     Field = "label"
	FieldBPM       Field = "bpm"
	FieldKey       Field = "key"
	FieldYear      Field = "year"
	FieldRating    Field = "rating"
	FieldDateAdded Field = "date_added"
)

// Op is a rule operator.
type Op string

const (
	OpContains   Op = "contains"
	OpIs         Op = "is"
	OpIsNot      Op = "is_not"
	OpLess       Op = "less"
	OpGreater    Op = "greater"
	OpBetween    Op = "between"
	OpInLastDays Op = "in_last_days"
)

// Value is a rule operand; in JSON a string or a number.
type Value string

// UnmarshalJSON accepts strings and numbers.
func (v *Value) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte(`"`)) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*v = Value(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("store: rule value %s is neither a string nor a number", b)
	}
	*v = Value(n)
	return nil
}

// Validate reports whether the rules can be evaluated.
func (r Rules) Validate() error {
	_, err := r.compile(time.Now())
	return err
}

// compile turns the rules into a predicate; now anchors in_last_days.
func (r Rules) compile(now time.Time) (func(*library.Track) bool, error) {
	if r.Match != "" && r.Match != MatchAll && r.Match != MatchAny {
		return nil, fmt.Errorf("%w: match %q is neither %q nor %q", ErrInvalid, r.Match, MatchAll, MatchAny)
	}
	if len(r.Rules) == 0 {
		return nil, fmt.Errorf("%w: a smartlist needs at least one rule", ErrInvalid)
	}
	tests := make([]func(*library.Track) bool, len(r.Rules))
	for i, rule := range r.Rules {
		test, err := rule.compile(now)
		if err != nil {
			return nil, fmt.Errorf("%w: rule %d (%s %s): %v", ErrInvalid, i+1, rule.Field, rule.Op, err)
		}
		tests[i] = test
	}
	matchAny := r.Match == MatchAny
	return func(t *library.Track) bool {
		for _, test := range tests {
			if test(t) == matchAny {
				return matchAny
			}
		}
		return !matchAny
	}, nil
}

func (r Rule) compile(now time.Time) (func(*library.Track) bool, error) {
	switch r.Field {
	case FieldTitle:
		return r.text(func(t *library.Track) string { return t.Title })
	case FieldArtist:
		return r.text(func(t *library.Track) string { return t.Artist })
	case FieldAlbum:
		return r.text(func(t *library.Track) string { return t.Album })
	case FieldGenre:
		return r.text(func(t *library.Track) string { return t.Genre })
	case FieldComment:
		return r.text(func(t *library.Track) string { return t.Comment })
	case FieldLabel:
		return r.text(func(t *library.Track) string { return t.Label })
	case FieldBPM:
		return r.number(func(t *library.Track) (float64, bool) {
			b, ok := t.RoundedBPM()
			return float64(b), ok
		})
	case FieldYear:
		return r.number(func(t *library.Track) (float64, bool) { return float64(t.Year), t.Year != 0 })
	case FieldRating:
		return r.number(func(t *library.Track) (float64, bool) { return float64(t.Rating), true })
	case FieldKey:
		return r.key()
	case FieldDateAdded:
		return r.date(now)
	}
	return nil, fmt.Errorf("unknown field %q", r.Field)
}

func (r Rule) text(field func(*library.Track) string) (func(*library.Track) bool, error) {
	want := string(r.Value)
	switch r.Op {
	case OpContains:
		lower := strings.ToLower(want)
		return func(t *library.Track) bool { return strings.Contains(strings.ToLower(field(t)), lower) }, nil
	case OpIs:
		return func(t *library.Track) bool { return strings.EqualFold(field(t), want) }, nil
	case OpIsNot:
		return func(t *library.Track) bool { return !strings.EqualFold(field(t), want) }, nil
	}
	return nil, fmt.Errorf("operator %q does not apply to text", r.Op)
}

func (r Rule) number(field func(*library.Track) (float64, bool)) (func(*library.Track) bool, error) {
	v, err := strconv.ParseFloat(string(r.Value), 64)
	if err != nil {
		return nil, fmt.Errorf("value %q is not a number", r.Value)
	}
	var match func(float64) bool
	switch r.Op {
	case OpIs:
		match = func(x float64) bool { return x == v }
	case OpIsNot:
		return func(t *library.Track) bool { x, ok := field(t); return !ok || x != v }, nil
	case OpLess:
		match = func(x float64) bool { return x < v }
	case OpGreater:
		match = func(x float64) bool { return x > v }
	case OpBetween:
		to, err := strconv.ParseFloat(string(r.To), 64)
		if err != nil {
			return nil, fmt.Errorf("upper bound %q is not a number", r.To)
		}
		match = func(x float64) bool { return v <= x && x <= to }
	default:
		return nil, fmt.Errorf("operator %q does not apply to numbers", r.Op)
	}
	return func(t *library.Track) bool { x, ok := field(t); return ok && match(x) }, nil
}

func (r Rule) key() (func(*library.Track) bool, error) {
	want := library.NoKey
	if r.Value != "" {
		if want = ParseKey(string(r.Value)); want == library.NoKey {
			return nil, fmt.Errorf("value %q is not a key", r.Value)
		}
	}
	switch r.Op {
	case OpIs:
		return func(t *library.Track) bool { return t.Key == want }, nil
	case OpIsNot:
		return func(t *library.Track) bool { return t.Key != want }, nil
	}
	return nil, fmt.Errorf("operator %q does not apply to keys", r.Op)
}

func (r Rule) date(now time.Time) (func(*library.Track) bool, error) {
	if r.Op == OpInLastDays {
		days, err := strconv.Atoi(string(r.Value))
		if err != nil || days < 0 {
			return nil, fmt.Errorf("value %q is not a number of days", r.Value)
		}
		// Beyond a million days (2700 years) AddDate overflows; the
		// rule then means every dated track anyway.
		since := now.AddDate(0, 0, -min(days, 1_000_000))
		return func(t *library.Track) bool { return !t.DateAdded.IsZero() && !t.DateAdded.Before(since) }, nil
	}
	day, err := time.ParseInLocation(time.DateOnly, string(r.Value), time.Local)
	if err != nil {
		return nil, fmt.Errorf("value %q is not a date (YYYY-MM-DD)", r.Value)
	}
	from, until := day, day.AddDate(0, 0, 1) // [from, until)
	var match func(time.Time) bool
	switch r.Op {
	case OpIs:
		match = func(d time.Time) bool { return !d.Before(from) && d.Before(until) }
	case OpIsNot:
		return func(t *library.Track) bool {
			return t.DateAdded.IsZero() || t.DateAdded.Before(from) || !t.DateAdded.Before(until)
		}, nil
	case OpLess:
		match = func(d time.Time) bool { return d.Before(from) }
	case OpGreater:
		match = func(d time.Time) bool { return !d.Before(until) }
	case OpBetween:
		last, err := time.ParseInLocation(time.DateOnly, string(r.To), time.Local)
		if err != nil {
			return nil, fmt.Errorf("upper bound %q is not a date (YYYY-MM-DD)", r.To)
		}
		end := last.AddDate(0, 0, 1)
		match = func(d time.Time) bool { return !d.Before(from) && d.Before(end) }
	default:
		return nil, fmt.Errorf("operator %q does not apply to dates", r.Op)
	}
	return func(t *library.Track) bool { return !t.DateAdded.IsZero() && match(t.DateAdded) }, nil
}

// encodeRules validates rules and returns their stored form.
func encodeRules(r Rules) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	if r.Match == "" {
		r.Match = MatchAll
	}
	b, err := json.Marshal(r)
	return string(b), err
}

// CreateSmartlist adds a smartlist at the end of parentID's children (""
// for the root) and returns its id (a UUID).
func (s *Store) CreateSmartlist(ctx context.Context, parentID, title string, rules Rules) (string, error) {
	title, err := listTitle(title)
	if err != nil {
		return "", err
	}
	encoded, err := encodeRules(rules)
	if err != nil {
		return "", err
	}
	id := newUUID()
	err = s.write(ctx, func(tx *sql.Tx) error {
		parent, err := parentRow(ctx, tx, parentID)
		if err != nil {
			return err
		}
		_, err = insertList(ctx, tx, library.SmartList, id, parent, title, encoded)
		return err
	})
	if err != nil {
		return "", err
	}
	s.publish(&changeSet{hierarchy: true})
	return id, nil
}

// UpdateSmartlist replaces a smartlist's rules.
func (s *Store) UpdateSmartlist(ctx context.Context, id string, rules Rules) error {
	encoded, err := encodeRules(rules)
	if err != nil {
		return err
	}
	var changes changeSet
	err = s.write(ctx, func(tx *sql.Tx) error {
		l, err := findList(ctx, tx, id)
		if err != nil {
			return err
		}
		if l.kind != library.SmartList {
			return fmt.Errorf("%w: %q is a playlist", ErrInvalid, id)
		}
		changes.list(l.publicID())
		_, err = tx.ExecContext(ctx, `UPDATE list SET rules = ? WHERE id = ?`, encoded, l.id)
		return err
	})
	if err == nil {
		s.publish(&changes)
	}
	return err
}

// SmartlistRules returns a smartlist's rules.
func (s *Store) SmartlistRules(ctx context.Context, id string) (Rules, error) {
	var (
		rules Rules
		text  string
	)
	err := s.db.QueryRowContext(ctx, `SELECT rules FROM list WHERE uuid = ? AND kind = 2`, strings.ToLower(id)).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return rules, fmt.Errorf("store: smartlist %q: %w", id, library.ErrNotFound)
	}
	if err != nil {
		return rules, err
	}
	if err := json.Unmarshal([]byte(text), &rules); err != nil {
		return rules, fmt.Errorf("store: smartlist %q: stored rules: %w", id, err)
	}
	return rules, nil
}

// SmartlistTracks returns the tracks matching a smartlist's rules in
// collection order, or library.ErrNotFound.
func (s *Store) SmartlistTracks(ctx context.Context, smartlistID string) ([]library.TrackID, error) {
	rules, err := s.SmartlistRules(ctx, smartlistID)
	if err != nil {
		return nil, err
	}
	match, err := rules.compile(s.now())
	if err != nil {
		return nil, err
	}
	tracks, err := s.Tracks(ctx)
	if err != nil {
		return nil, err
	}
	var out []library.TrackID
	for _, t := range tracks {
		if match(t) {
			out = append(out, t.ID)
		}
	}
	return out, nil
}

// smartlistsChanged records every smartlist as changed: their members
// depend on track metadata.
func (s *Store) smartlistsChanged(ctx context.Context, q querier, c *changeSet) error {
	rows, err := q.QueryContext(ctx, `SELECT uuid FROM list WHERE kind = 2 ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		c.list(id)
	}
	return rows.Err()
}
