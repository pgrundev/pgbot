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
	put(Variant{Name: BaselineName, Measurements: []Measurement{{Source: "manual", Runs: 10, MedianMS: ms(100), StddevMS: ms(2)}}})
	put(Variant{Name: name, SQL: "SELECT a FROM t", Correctness: Equivalent, CorrectnessBasis: "compared",
		Measurements: []Measurement{{Source: "manual", Runs: 10, MedianMS: ms(10), StddevMS: ms(1)}}})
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

func timed(t *testing.T, base, v Measurement) (Row, Comparison) {
	t.Helper()
	w := reviewed(t, "v")
	base.Source, v.Source = "manual", "manual"
	w.Baseline.Measurements, w.Variants[0].Measurements = []Measurement{base}, []Measurement{v}
	c := w.Compare()
	return c.Rows[0], c
}

func TestCompare_readsTheSpread(t *testing.T) {
	m := func(runs int, median, sd float64) Measurement {
		return Measurement{Runs: runs, MedianMS: ms(median), StddevMS: ms(sd)}
	}
	bare := func(runs int, median float64) Measurement { return Measurement{Runs: runs, MedianMS: ms(median)} }
	for name, c := range map[string]struct {
		base, v Measurement
		want    string
		why     string
	}{
		"noisy 10% over 5 runs":  {m(5, 100, 15), m(5, 90, 15), StandUndecided, "vary"},
		"steady 10% over 5 runs": {m(5, 100, 1), m(5, 90, 1), StandFaster, ""},
		"noisy 10% slower":       {m(5, 100, 15), m(5, 110, 15), StandUndecided, "vary"},
		"steady 10% slower":      {m(5, 100, 1), m(5, 110, 1), StandSlower, ""},
		"many noisy runs":        {m(500, 100, 15), m(500, 90, 15), StandFaster, ""},
		"noise on one side":      {m(5, 100, 0.1), m(5, 60, 60), StandUndecided, "vary"},
		"no spread":              {bare(20, 100), bare(20, 10), StandUndecided, "no standard deviation"},
		"spread on one side":     {m(20, 100, 1), bare(20, 10), StandUndecided, "no standard deviation"},
		"too few runs":           {m(4, 100, 1), m(50, 10, 1), StandFewRuns, "not decided"},
		"small difference":       {m(20, 100, 1), m(20, 95, 1), StandSame, ""},
		"no variation at all":    {m(5, 100, 0), m(5, 50, 0), StandFaster, ""},
	} {
		r, all := timed(t, c.base, c.v)
		if r.Standing != c.want || !strings.Contains(r.Why, c.why) {
			t.Errorf("%s: %s (%s), want %s", name, r.Standing, r.Why, c.want)
		}
		if (all.Winner != "") != (c.want == StandFaster) {
			t.Errorf("%s: winner %q", name, all.Winner)
		}
		undecided := c.want == StandUndecided || c.want == StandFewRuns
		if undecided != strings.HasPrefix(all.Reason, "not decided: ") {
			t.Errorf("%s: reason %q", name, all.Reason)
		}
	}
}

func TestTCritical(t *testing.T) {
	for df, want := range map[float64]float64{4: 2.776, 8: 2.306, 30: 2.042, 1000: 1.962} {
		if got := tCritical(df); got < want-0.001 || got > want*1.01 {
			t.Errorf("df %v: %.3f, want %.3f", df, got, want)
		}
	}
}
