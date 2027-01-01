package workbook

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/plan"
)

var now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func f(v float64) *float64 { return &v }

func runs(n int, median float64) []Measurement {
	return []Measurement{{At: now, Source: "manual", Runs: n, MedianMS: f(median), StddevMS: f(median / 50)}}
}

func book(t *testing.T) *Workbook {
	t.Helper()
	w, err := New("Orders by customer", Query{QueryID: "42", Database: "shop", Text: "SELECT * FROM orders WHERE email = 'a@b.c'"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Put(Variant{Name: BaselineName, Measurements: runs(20, 100)}, now); err != nil {
		t.Fatal(err)
	}
	return w
}

func put(t *testing.T, w *Workbook, v Variant) {
	t.Helper()
	if err := w.Put(v, now); err != nil {
		t.Fatal(err)
	}
}

func TestSpeedNeverOutranksCorrectness(t *testing.T) {
	w := book(t)
	put(t, w, Variant{Name: "wrong", Measurements: runs(50, 1), Correctness: Different, CorrectnessBasis: "3 rows missing"})
	put(t, w, Variant{Name: "unknown", Measurements: runs(50, 2)})
	put(t, w, Variant{Name: "lucky", Measurements: runs(1, 3), Correctness: Equivalent, CorrectnessBasis: "row hash"})
	c := w.Compare()
	if c.Winner != "" {
		t.Fatalf("no winner expected, got %+v", c)
	}
	for i, want := range []string{StandIncorrect, StandUnverified, StandFewRuns} {
		if c.Rows[i].Standing != want {
			t.Errorf("%s: %s, want %s", c.Rows[i].Name, c.Rows[i].Standing, want)
		}
	}
	put(t, w, Variant{Name: "good", Measurements: runs(20, 60), Correctness: Equivalent, CorrectnessBasis: "row hash"})
	if c = w.Compare(); c.Winner != "good" {
		t.Errorf("%+v", c)
	}
	// A new text is a new variant as far as proof goes.
	put(t, w, Variant{Name: "good", SQL: "SELECT 1"})
	put(t, w, Variant{Name: "good", SQL: "SELECT id FROM orders"})
	if c = w.Compare(); c.Winner != "" {
		t.Errorf("edited SQL kept its verification: %+v", c)
	}
}

func TestDifferentEnvironmentsAreNotCompared(t *testing.T) {
	w := book(t)
	m := runs(20, 10)
	m[0].Environment = "laptop"
	put(t, w, Variant{Name: "v", Measurements: m, Correctness: Equivalent, CorrectnessBasis: "x"})
	if c := w.Compare(); c.Rows[0].Standing != StandNoData {
		t.Errorf("%+v", c)
	}
}

func TestRoundTripKeepsUnknownFieldsAndRedacts(t *testing.T) {
	w := book(t)
	if strings.Contains(w.Query.Text, "a@b.c") {
		t.Fatal("literal kept")
	}
	put(t, w, Variant{Name: "v"})
	raw, err := w.Encode()
	if err != nil {
		t.Fatal(err)
	}
	newer := strings.NewReplacer(`"workbook_schema_version": "1.0.0"`, `"workbook_schema_version": "1.7.0", "future": {"a": 1}`,
		`"name": "v"`, `"name": "v", "colour": "blue"`, `"runs": 20`, `"runs": 20, "cpu_ms": 7`).Replace(string(raw))
	got, err := Read([]byte(newer))
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Annotate("seen", nil, now); err != nil {
		t.Fatal(err)
	}
	again, err := got.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var flat map[string]any
	if err := json.Unmarshal(again, &flat); err != nil {
		t.Fatal(err)
	}
	if flat["future"] == nil || flat["workbook_schema_version"] != "1.7.0" || !strings.Contains(string(again), `"colour": "blue"`) || !strings.Contains(string(again), `"cpu_ms": 7`) {
		t.Errorf("unknown fields were lost:\n%s", again)
	}
}

func TestRefusesUnsafeContent(t *testing.T) {
	for name, edit := range map[string]func(*Workbook){
		"script":         func(w *Workbook) { w.Title = "<script>alert(1)</script>" },
		"script url":     func(w *Workbook) { w.Links = []Link{{"x", "javascript:alert(1)"}} },
		"file url":       func(w *Workbook) { w.Links = []Link{{"x", "file:///etc/passwd"}} },
		"credential url": func(w *Workbook) { w.Links = []Link{{"x", "https://u:p@example.com/"}} },
		"escape codes":   func(w *Workbook) { w.Notes = []Note{{now, "\x1b[2J"}} },
		"bad id":         func(w *Workbook) { w.ID = "../../etc" },
		"too long":       func(w *Workbook) { w.Notes = []Note{{now, strings.Repeat("x", maxTextBytes+1)}} },
		"claim without basis": func(w *Workbook) {
			w.Variants = []Variant{{Name: "v", Correctness: Equivalent}}
		},
		"p95 of 20 runs": func(w *Workbook) { w.Baseline.Measurements[0].P95MS = f(1) },
	} {
		w := book(t)
		edit(w)
		if _, err := w.Encode(); err == nil {
			t.Errorf("%s: accepted on write", name)
		}
		if raw, err := json.Marshal(w); err != nil {
			t.Fatal(err)
		} else if _, err := Read(raw); err == nil {
			t.Errorf("%s: accepted on read", name)
		}
	}
	if _, err := Read([]byte(`{"workbook_schema_version":"2.0.0"}`)); err == nil {
		t.Error("another major version")
	}
	if _, err := Read(make([]byte, MaxBytes+1)); err == nil {
		t.Error("oversize")
	}
}

func TestMarkdownShowsTheFileAsText(t *testing.T) {
	js, err := os.ReadFile("../plan/testdata/pg16_after.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := plan.Import(js, plan.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w := book(t)
	put(t, w, Variant{Name: "a|b", SQL: "SELECT ```", Plan: d})
	if err := w.Annotate("see [x](http://evil) <b>", &Link{"ticket", "https://example.com/1"}, now); err != nil {
		t.Fatal(err)
	}
	md := w.Markdown()
	for _, want := range []string{`a\|b`, "````sql", `\[x\](http://evil) &lt;b&gt;`, "Index Scan", "<https://example.com/1>", "unverified"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}
