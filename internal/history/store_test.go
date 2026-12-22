package history

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, path string, now time.Time, l Limits) *Store {
	t.Helper()
	s, err := Open(path, l)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	t.Cleanup(func() { s.Close() })
	return s
}

// minute is one batch covering [at, at+1m) with aas sessions during covered seconds.
func minute(at time.Time, aas, covered float64) *telemetry.Batch {
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: fmt.Sprintf("b%d", at.Unix()), CollectorID: "c", Epoch: "e",
		Target: telemetry.Target{Fingerprint: "f1", Database: "app"}, Mode: "eco", Start: at, End: at.Add(time.Minute),
		Coverage: telemetry.Coverage{WallSeconds: 60, CoveredSeconds: covered, Polls: int(covered / 10)}}
	if covered > 0 {
		b.Load = []telemetry.LoadSample{{WaitClass: "none", QueryID: "7", Seconds: aas * covered, Samples: 1}}
		b.Queries = []telemetry.QueryDelta{{QueryID: "7", TopLevel: true, Text: "SELECT ?", Calls: 10, TotalMS: 50}}
		b.Metrics = []telemetry.Metric{{Name: "pg_commits", Kind: "delta", Unit: "transactions", At: at.Add(30 * time.Second), IntervalSeconds: 60, Value: 120}}
	} else {
		b.Collectors = []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusUnreachable, Reason: "connection failed"}}
	}
	return b
}

func write(t *testing.T, s *Store, bs ...*telemetry.Batch) {
	t.Helper()
	for _, b := range bs {
		if err := s.Write(context.Background(), sampler.Envelope{Batch: b}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReportGapsAndPrevious(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	now := t0.Add(20 * time.Minute)
	s := open(t, path, now, Limits{})
	for i := 0; i < 20; i++ {
		at := t0.Add(time.Duration(i) * time.Minute)
		switch {
		case i < 10:
			write(t, s, minute(at, 1, 60))
		case i == 12:
			write(t, s, minute(at, 0, 0)) // source unreachable
		case i == 13 || i == 14: // collector not running
		default:
			write(t, s, minute(at, 2, 60))
		}
	}
	write(t, s, minute(t0, 1, 60)) // the same batch again
	s.Close()

	s = open(t, path, now, Limits{}) // everything below survives a restart
	r, err := s.Report(Options{From: t0.Add(10 * time.Minute), To: now})
	if err != nil {
		t.Fatal(err)
	}
	if r.Coverage.CoveredSeconds != 420 || math.Abs(r.Coverage.Ratio-0.7) > 1e-9 {
		t.Errorf("coverage %+v", r.Coverage)
	}
	if len(r.Gaps) != 2 || !strings.Contains(r.Gaps[0].Reason, "source_unreachable") || r.Gaps[1].Reason != "the collector was not running" ||
		!r.Gaps[1].To.Equal(t0.Add(15*time.Minute)) {
		t.Errorf("gaps %+v", r.Gaps)
	}
	if *r.Load.AAS != 2 || *r.Load.PreviousAAS != 1 {
		t.Errorf("AAS %v, previous %v: a gap was averaged in", *r.Load.AAS, *r.Load.PreviousAAS)
	}
	if b := r.Load.Buckets[3]; b.AAS != nil || b.CoveredSeconds != 0 {
		t.Errorf("an unobserved minute has a value: %+v", b)
	}
	q := r.Queries.Top[0]
	if *q.Calls != 70 || *q.MeanMS != 5 || *q.PreviousCalls != 100 || q.Text != "SELECT ?" {
		t.Errorf("query %+v", q)
	}
	if r.Host.Available || r.Host.Reason == "" {
		t.Error("an unmapped host must be unavailable with a reason")
	}

	r, err = s.Report(Options{From: t0, To: t0.Add(10 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Previous.Available || r.Previous.Reason == "" || r.Load.PreviousAAS != nil {
		t.Errorf("a period before collection started was compared: %+v", r.Previous)
	}
	// A range nobody observed has no averages at all.
	r, err = s.Report(Options{From: t0.Add(13 * time.Minute), To: t0.Add(15 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Load.AAS != nil || r.Coverage.CoveredSeconds != 0 {
		t.Errorf("unobserved range: %+v", r.Load)
	}
}

func TestRetentionFoldsThenExpires(t *testing.T) {
	now := time.Date(2026, 3, 3, 6, 30, 0, 0, time.UTC) // the window crosses a month
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{Detail: 24 * time.Hour, Retention: 5 * 24 * time.Hour})
	s.pruned = now // prune only when asked
	for h := 0; h < 7*24; h++ {
		at := now.Truncate(time.Hour).Add(-time.Duration(h) * time.Hour)
		write(t, s, minute(at, 1, 60), minute(at.Add(5*time.Minute), 3, 60))
	}
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	r, err := s.Report(Options{From: now.Add(-7 * 24 * time.Hour), To: now, Section: "load"})
	if err != nil {
		t.Fatal(err)
	}
	if r.ResolutionSeconds != 3600 || *r.Load.AAS != 2 {
		t.Errorf("resolution %d, AAS %v", r.ResolutionSeconds, *r.Load.AAS)
	}
	// 5 days back from 06:30, cut at the whole hour: 121 hours of two minutes.
	if want := 121 * 120.0; r.Coverage.CoveredSeconds != want {
		t.Errorf("covered %v, want %v", r.Coverage.CoveredSeconds, want)
	}
	if err := s.Prune(); err != nil { // folding twice must not double anything
		t.Fatal(err)
	}
	again, _ := s.Report(Options{From: now.Add(-7 * 24 * time.Hour), To: now, Section: "load"})
	if again.Load.Seconds != r.Load.Seconds {
		t.Errorf("a second prune changed %v to %v", r.Load.Seconds, again.Load.Seconds)
	}
}

func TestDiskLimitDropsOldestFirst(t *testing.T) {
	now := t0
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{MaxBytes: 600 << 10})
	s.pruned = now
	for m := 0; m < 60*24; m += 2 {
		b := minute(now.Add(-time.Duration(m)*time.Minute), 1, 60)
		for i := 0; i < 10; i++ {
			b.Load = append(b.Load, telemetry.LoadSample{WaitClass: "IO", QueryID: fmt.Sprint(m, "-", i), Seconds: 1})
		}
		write(t, s, b)
	}
	before, _ := s.usedBytes()
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	after, _ := s.usedBytes()
	if before <= 600<<10 || after > 600<<10 {
		t.Errorf("used %d → %d bytes, limit %d", before, after, 600<<10)
	}
	var pages, size int64
	s.db.QueryRow(`PRAGMA page_count`).Scan(&pages)
	s.db.QueryRow(`PRAGMA page_size`).Scan(&size)
	if pages*size > 700<<10 {
		t.Errorf("the file kept %d bytes", pages*size)
	}
	r, err := s.Report(Options{From: now.Add(-30 * time.Minute), To: now.Add(time.Minute), Section: "load"})
	if err != nil || r.Coverage.CoveredSeconds < 900 {
		t.Errorf("the newest data went too: %+v %v", r.Coverage, err)
	}
}

func TestBusyCommitIsListed(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "h.db"), t0.Add(time.Hour), Limits{})
	b := minute(t0, 1, 60)
	b.Load = append(b.Load, telemetry.LoadSample{WaitClass: "WAL", WaitEvent: "IO:WALSync", QueryID: "8", Seconds: 30})
	b.Queries = append(b.Queries, telemetry.QueryDelta{QueryID: "8", Text: "COMMIT", Calls: 5}, telemetry.QueryDelta{QueryID: "9", Text: "BEGIN", Calls: 5})
	write(t, s, b)
	r, err := s.Report(Options{From: t0, To: t0.Add(time.Minute), Section: "queries"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Queries.Top) != 2 || r.Queries.Top[1].Text != "COMMIT" || r.Queries.HiddenHousekeeping != 1 {
		t.Errorf("%+v", r.Queries)
	}
}

// A delta covers the time before its stamp. One measured up to the end of a batch
// belongs to that batch's minute, not to the next.
func TestDeltaAtTheEndOfABatchStaysInItsMinute(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), at.Add(2*time.Minute), Limits{})
	for i, v := range []float64{30, 60} {
		b := minute(at.Add(time.Duration(i)*time.Minute), 1, 60)
		b.Metrics = []telemetry.Metric{{Name: "pg_covered", Kind: "delta", Unit: "seconds", At: b.End, IntervalSeconds: 60, Value: v},
			{Name: "pg_up", Kind: "gauge", Unit: "bool", At: b.Start, Value: 1}}
		write(t, s, b)
	}
	r, err := s.Report(Options{From: at.Add(time.Minute), To: at.Add(2 * time.Minute), Section: "overview"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range r.Overview {
		if m.Name == "pg_covered" && *m.Total != 60 {
			t.Errorf("the second minute has %v covered seconds, want its own 60", *m.Total)
		}
	}
	if len(r.Overview) != 2 {
		t.Errorf("%+v", r.Overview)
	}
}

// A wrong local clock must not cost the history: retention counts from the data.
func TestPruneSurvivesAClockJump(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "h.db")
	s := open(t, path, at.Add(time.Minute), Limits{})
	write(t, s, minute(at, 1, 60))
	s.now = func() time.Time { return at.AddDate(10, 0, 0) }
	write(t, s, minute(at.Add(time.Minute), 1, 60))
	r, err := s.Report(Options{From: at, To: at.Add(2 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Coverage.CoveredSeconds != 120 || r.ResolutionSeconds != 60 {
		t.Errorf("%v seconds left at resolution %d", r.Coverage.CoveredSeconds, r.ResolutionSeconds)
	}
}

// After the source clock was set back, the same minutes are observed again. They
// must not make up for minutes nobody watched.
func TestTimeSeenTwiceIsNotMoreCoverage(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), at.Add(2*time.Hour), Limits{})
	for pass := range 2 {
		for i := range 30 {
			b := minute(at.Add(time.Duration(i)*time.Minute), 1, 60)
			b.BatchID = fmt.Sprintf("p%d-%d", pass, i)
			write(t, s, b)
		}
	}
	write(t, s, minute(at.Add(59*time.Minute), 1, 60))
	r, err := s.Report(Options{From: at, To: at.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Coverage; math.Abs(got.Ratio-31.0/60) > 0.01 || got.CoveredSeconds != 31*60 {
		t.Errorf("31 of 60 minutes were observed: %+v", got)
	}
	if r.Load.AAS == nil || math.Abs(*r.Load.AAS-1) > 0.01 {
		t.Errorf("load %+v", r.Load)
	}
}

// One large transaction must not leave a large -wal file behind for ever.
func TestWALFileIsBounded(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "h.db")
	s := open(t, path, at, Limits{})
	big := minute(at, 1, 60)
	for i := range 40 {
		big.Plans = append(big.Plans, telemetry.PlanRecord{PlanID: fmt.Sprint(i), ObservedAt: at, Plan: json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)})
	}
	write(t, s, big)
	for i := 1; i < 4; i++ {
		write(t, s, minute(at.Add(time.Duration(i)*time.Minute), 1, 60))
	}
	st, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > 9<<20 {
		t.Errorf("the -wal file keeps %d MB", st.Size()>>20)
	}
}
