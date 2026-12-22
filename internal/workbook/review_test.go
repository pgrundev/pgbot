package workbook

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func ms(v float64) *float64 { return &v }

func reviewed(t *testing.T, name string) *Workbook {
	t.Helper()
	w, err := New("t", Query{Text: "SELECT 1"}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	put := func(v Variant) {
		if err := w.Put(v, time.Unix(2, 0)); err != nil {
			t.Fatal(err)
		}
	}
	put(Variant{Name: BaselineName, Measurements: []Measurement{{Source: "manual", Runs: 10, MedianMS: ms(100)}}})
	put(Variant{Name: name, SQL: "SELECT a FROM t", Correctness: Equivalent, CorrectnessBasis: "compared",
		Measurements: []Measurement{{Source: "manual", Runs: 10, MedianMS: ms(10)}}})
	return w
}

func TestNewTextDropsOldTimingsEvenWhenItsCorrectnessIsGiven(t *testing.T) {
	w := reviewed(t, "v")
	if err := w.Put(Variant{Name: "v", SQL: "SELECT b FROM t", Correctness: Equivalent, CorrectnessBasis: "compared"}, time.Unix(3, 0)); err != nil {
		t.Fatal(err)
	}
	if c := w.Compare(); c.Winner != "" {
		t.Errorf("the timings of the old text made the new one win: %+v", c)
	}
}

func TestMarkdown_survivesForeignFiles(t *testing.T) {
	if md := reviewed(t, "école").Markdown(); !utf8.ValidString(md) || !strings.Contains(md, "cole returns the same rows") {
		t.Errorf("a name starting with an accent breaks the result line:\n%s", md)
	}
	w, err := Read([]byte(`{"workbook_schema_version":"1.0.0","workbook_id":"wb_0123456789abcdef","title":"x"}`))
	if err == nil {
		_ = w.Markdown() // must not panic without revisions
	}
}
