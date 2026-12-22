// Package workbook is a versioned file recording one query's optimization: the
// baseline, named variants, their sanitized plans, measurements and how sure
// anybody is that a variant returns the same rows. It is data only — nothing in
// it is ever executed.
package workbook

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/plan"
)

// SchemaVersion versions the file. A newer minor version is read, kept and
// written back with its unknown fields; another major version is refused.
const SchemaVersion = "1.0.0"

// Limits of one file.
const (
	MaxBytes        = 4 << 20
	maxVariants     = 50
	maxMeasurements = 100 // per variant
	maxNotes        = 200
	maxTextBytes    = 20_000
	maxNameBytes    = 80
	maxRevisions    = 200
)

// Correctness of a variant: whether it returns what the baseline returns.
const (
	Unverified = "unverified"
	Equivalent = "equivalent"
	Different  = "different"
)

// Workbook is the file.
type Workbook struct {
	SchemaVersion string     `json:"workbook_schema_version"`
	ID            string     `json:"workbook_id"`
	Title         string     `json:"title"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Query         Query      `json:"query"`
	Baseline      *Variant   `json:"baseline,omitempty"`
	Variants      []Variant  `json:"variants"`
	Notes         []Note     `json:"notes,omitempty"`
	Links         []Link     `json:"links,omitempty"`
	Revisions     []Revision `json:"revisions"`

	extra extras
}

// Query says which statement on which target this is about.
type Query struct {
	QueryID     string `json:"query_id,omitempty"`
	Database    string `json:"database,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	VersionNum  int    `json:"version_num,omitempty"`
	Text        string `json:"text,omitempty"` // normalized and scrubbed

	extra extras
}

// Variant is one way to run the query: a rewrite, an index, a setting.
type Variant struct {
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	SQL          string         `json:"sql,omitempty"` // scrubbed text of the rewrite or DDL
	Plan         *plan.Document `json:"plan,omitempty"`
	Measurements []Measurement  `json:"measurements,omitempty"`
	Correctness  string         `json:"correctness"`
	// CorrectnessBasis says how that is known. Required for anything but unverified.
	CorrectnessBasis string `json:"correctness_basis,omitempty"`

	extra extras
}

// Measurement is one set of timed runs.
type Measurement struct {
	At           time.Time `json:"at"`
	Source       string    `json:"source"` // manual | plan | verify_result
	Runs         int       `json:"runs"`
	MedianMS     *float64  `json:"median_ms,omitempty"`
	MeanMS       *float64  `json:"mean_ms,omitempty"`
	P95MS        *float64  `json:"p95_ms,omitempty"`
	StddevMS     *float64  `json:"stddev_ms,omitempty"`
	SharedBlocks *float64  `json:"shared_blocks,omitempty"`
	Environment  string    `json:"environment,omitempty"`
	ResultDigest string    `json:"result_digest,omitempty"` // of the verify result it came from

	extra extras
}

type Note struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

type Link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Revision is one line of the file's own history.
type Revision struct {
	N    int       `json:"n"`
	At   time.Time `json:"at"`
	What string    `json:"what"`
}

// extras keeps the members of an object this version does not know.
type extras map[string]json.RawMessage

func decodeKeeping(raw []byte, into any) (extras, error) {
	if err := json.Unmarshal(raw, into); err != nil {
		return nil, err
	}
	all := extras{}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	t := reflect.TypeOf(into).Elem()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		for k := range all {
			if strings.EqualFold(k, name) { // encoding/json matches any case
				delete(all, k)
			}
		}
	}
	return all, nil
}

func encodeKeeping(v any, more extras) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(more) == 0 {
		return raw, err
	}
	names := make([]string, 0, len(more))
	for k := range more {
		names = append(names, k)
	}
	slices.Sort(names)
	b := bytes.NewBuffer(bytes.TrimSuffix(raw, []byte("}")))
	for _, k := range names {
		name, _ := json.Marshal(k)
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(b, "%s:%s", name, more[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type (
	plainWorkbook    Workbook
	plainQuery       Query
	plainVariant     Variant
	plainMeasurement Measurement
)

func (w *Workbook) UnmarshalJSON(b []byte) (err error) {
	w.extra, err = decodeKeeping(b, (*plainWorkbook)(w))
	return err
}
func (w Workbook) MarshalJSON() ([]byte, error) { return encodeKeeping(plainWorkbook(w), w.extra) }
func (q *Query) UnmarshalJSON(b []byte) (err error) {
	q.extra, err = decodeKeeping(b, (*plainQuery)(q))
	return err
}
func (q Query) MarshalJSON() ([]byte, error) { return encodeKeeping(plainQuery(q), q.extra) }
func (v *Variant) UnmarshalJSON(b []byte) (err error) {
	v.extra, err = decodeKeeping(b, (*plainVariant)(v))
	return err
}
func (v Variant) MarshalJSON() ([]byte, error) { return encodeKeeping(plainVariant(v), v.extra) }
func (m *Measurement) UnmarshalJSON(b []byte) (err error) {
	m.extra, err = decodeKeeping(b, (*plainMeasurement)(m))
	return err
}
func (m Measurement) MarshalJSON() ([]byte, error) {
	return encodeKeeping(plainMeasurement(m), m.extra)
}

// New starts a workbook.
func New(title string, q Query, now time.Time) (*Workbook, error) {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	q.Text = conn.ScrubQueryText(q.Text)
	w := &Workbook{SchemaVersion: SchemaVersion, ID: "wb_" + hex.EncodeToString(b[:]), Title: title,
		CreatedAt: now.UTC().Truncate(time.Second), Query: q, Variants: []Variant{}}
	w.revise("created", now)
	return w, w.Validate()
}

func (w *Workbook) revise(what string, now time.Time) {
	n := 1
	if len(w.Revisions) > 0 {
		n = w.Revisions[len(w.Revisions)-1].N + 1
	}
	w.UpdatedAt = now.UTC().Truncate(time.Second)
	w.Revisions = append(w.Revisions, Revision{N: n, At: w.UpdatedAt, What: what})
	if extra := len(w.Revisions) - maxRevisions; extra > 0 {
		w.Revisions = w.Revisions[extra:]
	}
}

// BaselineName addresses the baseline where a variant name is expected.
const BaselineName = "baseline"

// Put adds a variant, or extends the one of that name: empty fields keep what
// was there and measurements accumulate.
func (w *Workbook) Put(v Variant, now time.Time) error {
	v.SQL = conn.ScrubQueryText(v.SQL)
	var cur *Variant
	if v.Name == BaselineName {
		if w.Baseline == nil {
			w.Baseline = &Variant{Name: BaselineName, Correctness: Equivalent, CorrectnessBasis: "it is the reference"}
		}
		if v.Correctness != "" && v.Correctness != Equivalent {
			return errors.New("the baseline is the reference; correctness applies to variants")
		}
		v.Correctness, v.CorrectnessBasis = "", ""
		cur = w.Baseline
	} else if i := slices.IndexFunc(w.Variants, func(x Variant) bool { return x.Name == v.Name }); i >= 0 {
		cur = &w.Variants[i]
	} else {
		w.Variants = append(w.Variants, Variant{Name: v.Name, Correctness: Unverified})
		cur = &w.Variants[len(w.Variants)-1]
	}
	if v.Description != "" {
		cur.Description = v.Description
	}
	if v.SQL != "" && v.SQL != cur.SQL {
		if cur.SQL != "" && v.Name == BaselineName {
			// Another reference: nothing was compared with this one yet.
			cur.Measurements, cur.Plan = nil, nil
			for i := range w.Variants {
				w.Variants[i].Correctness, w.Variants[i].CorrectnessBasis = Unverified, ""
			}
		}
		if cur.SQL != "" && v.Name != BaselineName {
			// Another text: what was proved or timed about the old one no longer holds.
			cur.Correctness, cur.CorrectnessBasis = Unverified, ""
			cur.Measurements, cur.Plan = nil, nil
		}
		cur.SQL = v.SQL
	}
	if v.Plan != nil {
		cur.Plan = v.Plan
	}
	if v.Correctness != "" {
		cur.Correctness, cur.CorrectnessBasis = v.Correctness, v.CorrectnessBasis
	}
	cur.Measurements = append(cur.Measurements, v.Measurements...)
	w.revise("updated "+v.Name, now)
	return w.Validate()
}

// Annotate adds a note, a link, or both.
func (w *Workbook) Annotate(note string, link *Link, now time.Time) error {
	if note != "" {
		w.Notes = append(w.Notes, Note{At: now.UTC().Truncate(time.Second), Text: note})
	}
	if link != nil {
		w.Links = append(w.Links, *link)
	}
	w.revise("annotated", now)
	return w.Validate()
}

// Read parses and checks a file. Plans go through the sanitizer again.
func Read(raw []byte) (*Workbook, error) {
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("workbook is %d bytes, limit %d", len(raw), MaxBytes)
	}
	var v struct {
		Version string `json:"workbook_schema_version"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, errors.New("workbook is not valid JSON")
	}
	if m, _, _ := strings.Cut(v.Version, "."); m != "1" {
		return nil, fmt.Errorf("workbook_schema_version %q is not supported (this build reads 1.x)", clip(v.Version, 20))
	}
	var w Workbook
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("workbook: %w", err)
	}
	all := w.all()
	for _, x := range all {
		x.SQL = conn.ScrubQueryText(x.SQL)
		if x.Plan == nil {
			continue
		}
		doc, err := json.Marshal(x.Plan)
		if err != nil {
			return nil, err
		}
		if x.Plan, err = plan.DecodeDocument(doc); err != nil {
			return nil, fmt.Errorf("variant %q: %w", clip(x.Name, maxNameBytes), err)
		}
	}
	w.Query.Text = conn.ScrubQueryText(w.Query.Text)
	return &w, w.Validate()
}

// Encode writes the file form.
func (w *Workbook) Encode() ([]byte, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(w); err != nil {
		return nil, err
	}
	if b.Len() > MaxBytes {
		return nil, fmt.Errorf("workbook would be %d bytes, limit %d", b.Len(), MaxBytes)
	}
	return b.Bytes(), nil
}

func (w *Workbook) all() []*Variant {
	var out []*Variant
	if w.Baseline != nil {
		out = append(out, w.Baseline)
	}
	for i := range w.Variants {
		out = append(out, &w.Variants[i])
	}
	return out
}

var (
	reID = regexp.MustCompile(`^wb_[0-9a-f]{16}$`)
	// Markup or URLs that a viewer could run.
	reActive = regexp.MustCompile(`(?i)<\s*/?\s*(script|iframe|object|embed|svg|style|link|meta|form|img)\b|\b(javascript|vbscript)\s*:|\bdata\s*:\s*text/html`)
)

// Validate enforces the limits and refuses active content.
func (w *Workbook) Validate() error {
	if !reID.MatchString(w.ID) {
		return errors.New("workbook_id is malformed")
	}
	if err := checkText("title", w.Title, 200, true); err != nil {
		return err
	}
	if len(w.Revisions) == 0 {
		return errors.New("workbook has no revisions")
	}
	if len(w.Variants) > maxVariants || len(w.Notes) > maxNotes || len(w.Links) > maxNotes || len(w.Revisions) > maxRevisions {
		return errors.New("workbook has too many entries")
	}
	for name, s := range map[string]string{"query text": w.Query.Text, "database": w.Query.Database, "query_id": w.Query.QueryID} {
		if err := checkText(name, s, maxTextBytes, false); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, v := range w.all() {
		if err := v.validate(); err != nil {
			return fmt.Errorf("variant %q: %w", clip(v.Name, maxNameBytes), err)
		}
		if seen[v.Name] {
			return fmt.Errorf("two variants are named %q", v.Name)
		}
		seen[v.Name] = true
	}
	for _, n := range w.Notes {
		if err := checkText("note", n.Text, maxTextBytes, true); err != nil {
			return err
		}
	}
	for _, l := range w.Links {
		u, err := url.Parse(l.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil {
			return errors.New("links must be plain http(s) URLs without credentials")
		}
		if err := checkText("link", l.Title+l.URL, 2000, true); err != nil {
			return err
		}
	}
	return nil
}

func (v *Variant) validate() error {
	if err := checkText("name", v.Name, maxNameBytes, true); err != nil {
		return err
	}
	for name, s := range map[string]string{"description": v.Description, "sql": v.SQL, "correctness_basis": v.CorrectnessBasis} {
		if err := checkText(name, s, maxTextBytes, false); err != nil {
			return err
		}
	}
	switch v.Correctness {
	case Unverified:
	case Equivalent, Different:
		if v.CorrectnessBasis == "" {
			return errors.New("say how correctness was checked (correctness_basis)")
		}
	default:
		return errors.New("correctness must be unverified, equivalent or different")
	}
	if len(v.Measurements) > maxMeasurements {
		return errors.New("too many measurements")
	}
	for _, m := range v.Measurements {
		if m.Runs < 1 || !slices.Contains([]string{"manual", "plan", "verify_result"}, m.Source) {
			return errors.New("a measurement needs runs >= 1 and a source of manual, plan or verify_result")
		}
		for _, f := range []*float64{m.MedianMS, m.MeanMS, m.P95MS, m.StddevMS, m.SharedBlocks} {
			if f != nil && (*f < 0 || math.IsNaN(*f) || math.IsInf(*f, 0)) {
				return errors.New("a measurement is negative or not a number")
			}
		}
		if m.P95MS != nil && m.Runs < 100 {
			return errors.New("p95 needs at least 100 runs")
		}
		if err := checkText("environment", m.Environment, 500, false); err != nil {
			return err
		}
	}
	return nil
}

func checkText(field, s string, limit int, required bool) error {
	switch {
	case required && strings.TrimSpace(s) == "":
		return fmt.Errorf("%s is empty", field)
	case len(s) > limit:
		return fmt.Errorf("%s is longer than %d bytes", field, limit)
	case strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	}):
		return fmt.Errorf("%s contains control characters", field)
	case reActive.MatchString(s):
		return fmt.Errorf("%s contains active content", field)
	}
	return nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
