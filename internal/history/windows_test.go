package history

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// counted is a minute whose statement counters were read too.
func counted(at time.Time, calls int64, ms float64) *telemetry.Batch {
	b := minute(at, 1, 60)
	b.Queries = []telemetry.QueryDelta{{QueryID: "7", TopLevel: true, Text: "SELECT ?", Calls: calls, TotalMS: ms}}
	b.Metrics = append(b.Metrics, telemetry.Metric{Name: "pg_statement_calls", Kind: "delta", Unit: "calls",
		At: at.Add(30 * time.Second), IntervalSeconds: 60, Value: float64(calls)})
	return b
}

func TestWindows_neverClaimsTimeBeforeCollection(t *testing.T) {
	now := t0.Add(25 * time.Minute)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{})
	begin := t0.Add(20 * time.Second) // not on a minute
	for i := range 24 {
		at := begin.Add(time.Duration(i) * time.Minute)
		if i == 4 || i == 5 { // the collector was stopped
			continue
		}
		ms := 100.0
		if i >= 14 {
			ms = 900
		}
		write(t, s, counted(at, 10, ms))
	}
	p, err := s.Windows("f1", now, 10*time.Minute)
	if err != nil || p.Unavailable != "" {
		t.Fatal(p, err)
	}
	base, cur := p.Baseline, p.Current
	// Four times ten minutes were wanted; only what was collected is claimed.
	if !base.From.Equal(begin) || !base.To.Equal(t0.Add(14*time.Minute)) || !cur.From.Equal(base.To) || !cur.To.Equal(begin.Add(24*time.Minute)) {
		t.Errorf("baseline %+v, current %+v", base, cur)
	}
	if base.CoveredSeconds != 720 || len(base.Weak) != 1 || !strings.Contains(base.Weak[0], "88% of the period was observed (1 gap(s), the first: the collector was not running)") {
		t.Errorf("the gap is not visible: %v %q", base.CoveredSeconds, base.Weak)
	}
	if q := base.Queries[0]; q.Calls != 120 || q.TotalMS != 1200 || q.Text != "SELECT ?" {
		t.Errorf("baseline %+v", q)
	}
	if q := cur.Queries[0]; q.Calls != 100 || q.TotalMS != 9000 {
		t.Errorf("current %+v", q)
	}
	if l := base.Load[0]; l.Samples != 12 || l.QueryID != "7" {
		t.Errorf("load %+v", l)
	}

	for name, c := range map[string]struct {
		now    time.Time
		length time.Duration
		want   string
	}{
		"too short a past": {now, 20 * time.Minute, "too late for a baseline"},
		"stopped long ago": {now.Add(3 * time.Hour), 10 * time.Minute, "says nothing about now"},
	} {
		p, err := s.Windows("f1", c.now, c.length)
		if err != nil || p.Baseline != nil || p.Current != nil || !strings.Contains(p.Unavailable, c.want) {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	if _, err := s.Windows("other", now, time.Minute); !errors.Is(err, ErrNoHistory) {
		t.Errorf("another database: %v", err)
	}
}

func TestWindows_withoutStatementCounters(t *testing.T) {
	now := t0.Add(30 * time.Minute)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{})
	for i := range 30 {
		b := minute(t0.Add(time.Duration(i)*time.Minute), 1, 60)
		b.Queries = nil
		write(t, s, b)
	}
	if p, err := s.Windows("f1", now, 10*time.Minute); err != nil || !strings.Contains(p.Unavailable, "no pg_stat_statements counters") {
		t.Errorf("%+v %v", p, err)
	}
}

// Old minutes are folded into hours; a window then starts on a whole hour, so
// no hour is counted on both sides.
func TestWindows_foldedHours(t *testing.T) {
	now := t0.Add(5*time.Hour + 30*time.Minute)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{Detail: 2 * time.Hour})
	total := int64(0)
	for i := range 330 {
		write(t, s, counted(t0.Add(time.Duration(i)*time.Minute), 1, 5))
		total++
	}
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	p, err := s.Windows("f1", now, 170*time.Minute)
	if err != nil || p.Unavailable != "" {
		t.Fatal(p, err)
	}
	base, cur := p.Baseline, p.Current
	if !base.To.Equal(t0.Add(2*time.Hour)) || !base.From.Equal(t0) || !cur.From.Equal(base.To) {
		t.Errorf("%+v %+v", base, cur)
	}
	if n := base.Queries[0].Calls + cur.Queries[0].Calls; n != total || base.Queries[0].Calls != 120 {
		t.Errorf("%d of %d calls, baseline %d", n, total, base.Queries[0].Calls)
	}
	if len(base.Weak)+len(cur.Weak) != 0 {
		t.Errorf("hours look like gaps: %q %q", base.Weak, cur.Weak)
	}
}

func TestPlansAround(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "h.db"), t0, Limits{})
	rec := func(id string, min int, q, hash string) telemetry.PlanRecord {
		return telemetry.PlanRecord{PlanID: id, ObservedAt: t0.Add(time.Duration(min) * time.Minute), QueryID: q, StructureHash: hash, Plan: json.RawMessage(`{}`)}
	}
	if _, _, err := s.ImportLogs(telemetry.Target{Fingerprint: "f1"}, nil, []telemetry.PlanRecord{
		rec("plan_old", 1, "7", "a"), rec("plan_a", 12, "7", "a"), rec("plan_a2", 13, "7", "a"), rec("plan_last", 18, "7", "a"),
		rec("plan_n1", 21, "7", "a"), rec("plan_n2", 22, "7", "a"), rec("plan_new", 25, "7", "b"), rec("plan_new2", 26, "7", "b"),
		rec("plan_late", 41, "7", "c"), rec("plan_8", 2, "8", "x"), rec("plan_unlinked", 19, "", "z"),
	}); err != nil {
		t.Fatal(err)
	}
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	recs, err := s.PlansAround("f1", at(10), at(20), at(40))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range recs {
		ids = append(ids, r.PlanID)
	}
	if want := []string{"plan_new", "plan_n1", "plan_last", "plan_a", "plan_8"}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}
	if p, err := s.Plan("plan_late"); err != nil || p == nil || p.StructureHash != "c" {
		t.Errorf("%+v %v", p, err)
	}
	if _, err := s.Plan("plan_n"); err == nil {
		t.Error("an ambiguous prefix was accepted")
	}
	if p, err := s.Plan("plan_zz"); p != nil || err != nil {
		t.Errorf("%+v %v", p, err)
	}
}

func TestOpenExisting_createsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "h.db")
	if _, err := OpenExisting(path); !errors.Is(err, ErrNoHistory) {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Error("reading created a directory")
	}
}
