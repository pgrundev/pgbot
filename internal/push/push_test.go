package push

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

const token = "pgbc_secret-canary"

type attempt struct {
	id   string
	body []byte
	at   time.Time
}

// receiver answers with the queued codes, then 202 to everything.
type receiver struct {
	*httptest.Server
	t       *testing.T
	mu      sync.Mutex
	answers []func(w http.ResponseWriter, id string)
	got     []attempt
}

func stored(w http.ResponseWriter, id string) {
	w.WriteHeader(202)
	fmt.Fprintf(w, `{"status":"stored","batch_id":%q}`, id)
}

func fail(code int, name string) func(http.ResponseWriter, string) {
	return func(w http.ResponseWriter, _ string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":%q,"message":"secret-canary in a message"}`, name)
	}
}

func newReceiver(t *testing.T, answers ...func(http.ResponseWriter, string)) *receiver {
	r := &receiver{t: t, answers: answers}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/base/v1/collector/batches" || req.Method != "POST" || req.Header.Get("Authorization") != "Bearer "+token ||
			req.Header.Get("Content-Type") != "application/json" || req.Header.Get("Content-Encoding") != "gzip" {
			t.Errorf("request %s %s %v", req.Method, req.URL.Path, req.Header)
		}
		z, err := gzip.NewReader(req.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body, _ := io.ReadAll(z)
		b, err := telemetry.Decode(body)
		if err != nil {
			t.Error(err)
			return
		}
		r.mu.Lock()
		r.got = append(r.got, attempt{b.BatchID, body, time.Now()})
		answer := stored
		if len(r.answers) > 0 {
			answer, r.answers = r.answers[0], r.answers[1:]
		}
		r.mu.Unlock()
		answer(w, b.BatchID)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) attempts() []attempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]attempt(nil), r.got...)
}

func ids(as []attempt) string {
	var s []string
	for _, a := range as {
		s = append(s, a.id)
	}
	return strings.Join(s, " ")
}

func batch(id, epoch string, seq int64, start time.Time) sampler.Envelope {
	return sampler.Envelope{Batch: &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: id, CollectorID: "c", Epoch: epoch, Seq: seq,
		Target: telemetry.Target{Fingerprint: "fp"}, Start: start, End: start.Add(time.Minute)}}
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) f(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", a...)
}

func (l *logBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func pusher(t *testing.T, base, dir string, mod func(*Config)) (*Pusher, *logBuf) {
	t.Helper()
	l := &logBuf{}
	c := Config{Base: base, Token: token, Dir: dir, MaxBytes: 1 << 20, MaxAge: 24 * time.Hour, Version: "test", Logf: l.f}
	if mod != nil {
		mod(&c)
	}
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	p.base = 20 * time.Millisecond
	return p, l
}

func start(t *testing.T, p *Pusher) {
	t.Helper()
	if err := p.Start("fp"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(0) })
}

func waitFor(t *testing.T, p *Pusher, what string, ok func(Status) bool) Status {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if s := p.Status(); ok(s) {
			return s
		}
	}
	t.Fatalf("never: %s; %+v", what, p.Status())
	return Status{}
}

func TestRetriesSendTheSameBytes(t *testing.T) {
	r := newReceiver(t, fail(503, "unavailable"), func(w http.ResponseWriter, _ string) { // the connection dies after the request arrived
		panic(http.ErrAbortHandler)
	}, func(w http.ResponseWriter, _ string) { w.WriteHeader(200); fmt.Fprint(w, "<html>captive portal") }, func(w http.ResponseWriter, _ string) {
		stored(w, "another-batch")
	}, func(w http.ResponseWriter, id string) {
		w.WriteHeader(202)
		fmt.Fprintf(w, `{"status":"duplicate","batch_id":%q}`, id)
	})
	p, _ := pusher(t, r.URL+"/base/", t.TempDir(), nil)
	start(t, p)
	if err := p.Write(context.Background(), batch("b1", "e1", 1, time.Now())); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, p, "sent", func(s Status) bool { return s.Sent == 1 })
	got := r.attempts()
	if len(got) != 5 || s.Duplicates != 1 || s.Waiting != 0 || s.State != "ok" {
		t.Fatalf("%d attempts, %+v", len(got), s)
	}
	for _, a := range got[1:] {
		if !bytes.Equal(a.body, got[0].body) {
			t.Error("a resend differs from the first attempt")
		}
	}
	var b telemetry.Batch
	if json.Unmarshal(got[0].body, &b); b.SentAt.IsZero() || b.Backfill {
		t.Errorf("sent_at %v backfill %v", b.SentAt, b.Backfill)
	}
}

// An outage that spans a restart: order, backfill, and unchanged bytes.
func TestOutageAcrossRestart(t *testing.T) {
	r := newReceiver(t, fail(500, "internal"))
	r.answers = append(r.answers, fail(500, "internal"), fail(500, "internal"))
	dir, now := t.TempDir(), time.Now()
	p, _ := pusher(t, r.URL+"/base", dir, nil)
	p.base = time.Hour
	start(t, p)
	_ = p.Write(context.Background(), batch("old-2", "zz", 10, now.Add(-20*time.Minute)))
	waitFor(t, p, "first failure", func(s Status) bool { return s.State == "retrying" && s.LastError == "HTTP 500 internal" })
	first := r.attempts()[0]
	_ = p.Write(context.Background(), batch("live-9", "aa", 9, now))
	_ = p.Write(context.Background(), batch("live-10", "aa", 10, now.Add(time.Millisecond)))
	_ = p.Write(context.Background(), batch("old-1", "zz", 9, now.Add(-21*time.Minute)))
	p.Close(time.Minute) // must not wait: sending is backing off
	if time.Since(now) > 5*time.Second {
		t.Error("closing waited although nothing could be sent")
	}
	if err := os.WriteFile(filepath.Join(dir, "fp", ".tmp-1"), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}

	// old-1 has waited for long; old-2 had its first attempt at once.
	waiting, _ := filepath.Glob(filepath.Join(dir, "fp", "*zz-000000000009.new.gz"))
	if len(waiting) != 1 {
		t.Fatal(waiting)
	}
	if err := os.Chtimes(waiting[0], now.Add(-20*time.Minute), now.Add(-20*time.Minute)); err != nil {
		t.Fatal(err)
	}

	r.mu.Lock()
	r.answers, r.got = nil, nil
	r.mu.Unlock()
	p, _ = pusher(t, r.URL+"/base", dir, nil)
	start(t, p)
	waitFor(t, p, "drained", func(s Status) bool { return s.Sent == 4 && s.Waiting == 0 })
	got := r.attempts()
	if ids(got) != "old-1 old-2 live-9 live-10" {
		t.Errorf("order: %s", ids(got))
	}
	if !bytes.Equal(got[1].body, first.body) {
		t.Error("the bytes changed over the restart")
	}
	for _, a := range got {
		var b telemetry.Batch
		if json.Unmarshal(a.body, &b); b.Backfill != (a.id == "old-1") {
			t.Errorf("%s: backfill %v", a.id, b.Backfill)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "fp")); len(left) != 0 {
		t.Errorf("left in the spool: %v", left)
	}
}

func TestAnswers(t *testing.T) {
	for _, c := range []struct {
		code  int
		name  string
		state string
		keep  bool
		slow  bool
	}{
		{400, "invalid_batch", "ok", false, false}, {413, "too_large", "ok", false, false}, {422, "unsupported", "ok", false, false},
		{401, "unauthorized", "unauthorized", true, true}, {403, "forbidden", "not_allowed", true, true}, {402, "plan_required", "not_allowed", true, true},
		{409, "lease_held", "lease_held", true, false}, {429, "rate_limited", "retrying", true, false}, {404, "not_found", "misconfigured", true, true},
		{307, "elsewhere", "misconfigured", true, true}, {500, "Secret-Canary!", "retrying", true, false},
	} {
		t.Run(fmt.Sprint(c.code), func(t *testing.T) {
			redirected := false
			target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
			defer target.Close()
			r := newReceiver(t, func(w http.ResponseWriter, id string) {
				w.Header().Set("Location", target.URL)
				fail(c.code, c.name)(w, id)
			})
			p, l := pusher(t, r.URL+"/base", t.TempDir(), nil)
			p.base = time.Second
			start(t, p)
			_ = p.Write(context.Background(), batch("b1", "e", 1, time.Now()))
			var s Status
			if c.keep {
				s = waitFor(t, p, "refused", func(s Status) bool { return s.NextAttempt != nil })
				if s.Waiting != 1 || s.State != c.state || !strings.HasPrefix(s.LastError, fmt.Sprint("HTTP ", c.code)) {
					t.Errorf("%+v", s)
				}
				if slow := time.Until(*s.NextAttempt) > 3*time.Minute; slow != c.slow {
					t.Errorf("next attempt in %s", time.Until(*s.NextAttempt))
				}
			} else {
				waitFor(t, p, "dropped", func(s Status) bool { return s.Rejected == 1 })
				_ = p.Write(context.Background(), batch("b2", "e", 2, time.Now()))
				s = waitFor(t, p, "the next one sent", func(s Status) bool { return s.Sent == 1 })
				if want := fmt.Sprintf("HTTP %d %s", c.code, c.name); s.LastRejected != want || s.Waiting != 0 {
					t.Errorf("%+v", s)
				}
			}
			raw, _ := json.Marshal(s)
			if out := string(raw) + l.String(); redirected || strings.Contains(strings.ToLower(out), "canary") {
				t.Errorf("redirected %v, output %s", redirected, out)
			}
		})
	}
}

func TestRetryAfterIsAMinimum(t *testing.T) {
	r := newReceiver(t, func(w http.ResponseWriter, id string) {
		w.Header().Set("Retry-After", "1")
		fail(429, "rate_limited")(w, id)
	})
	p, _ := pusher(t, r.URL+"/base", t.TempDir(), nil)
	start(t, p)
	_ = p.Write(context.Background(), batch("b1", "e", 1, time.Now()))
	waitFor(t, p, "sent", func(s Status) bool { return s.Sent == 1 })
	if got := r.attempts(); got[1].at.Sub(got[0].at) < time.Second {
		t.Errorf("retried after %s", got[1].at.Sub(got[0].at))
	}
}

func TestSpoolLimitsDropOldestAndSaySo(t *testing.T) {
	now := time.Now()
	r := newReceiver(t)
	r.answers = append(r.answers, fail(401, "unauthorized"))
	p, _ := pusher(t, r.URL+"/base", t.TempDir(), func(c *Config) { c.MaxBytes = 1500 })
	start(t, p)
	for i := range 12 {
		_ = p.Write(context.Background(), batch(fmt.Sprintf("b%d", i), "e", int64(i), now.Add(time.Duration(i)*time.Second)))
	}
	s := waitFor(t, p, "refused", func(s Status) bool { return s.State == "unauthorized" })
	if s.Dropped == 0 || s.WaitingBytes > 1500 || int64(s.Waiting)+s.Dropped != 12 {
		t.Errorf("%+v", s)
	}
	dir := p.spool.dir
	p.Close(0)
	r.mu.Lock()
	r.got = nil
	r.mu.Unlock()
	p2, _ := pusher(t, r.URL+"/base", filepath.Dir(dir), nil)
	start(t, p2)
	waitFor(t, p2, "drained", func(s Status) bool { return s.Sent > 0 && s.Waiting == 0 })
	if got := r.attempts(); got[len(got)-1].id != "b11" {
		t.Errorf("the newest batch was lost: %s", ids(got))
	}
	old, _ := pusher(t, r.URL+"/base", t.TempDir(), func(c *Config) { c.MaxAge = time.Hour })
	ancient, err := openSpool(filepath.Join(old.cfg.Dir, "fp"), 1<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ancient.add(batch("ancient", "e", 1, now).Batch, now); err != nil {
		t.Fatal(err)
	}
	all, _, _ := ancient.list()
	if err := os.Chtimes(filepath.Join(ancient.dir, all[0].name), now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	start(t, old)
	waitFor(t, old, "expired", func(s Status) bool { return s.Dropped == 1 && s.Waiting == 0 })
}

func TestConfigIsStrict(t *testing.T) {
	dir := t.TempDir()
	open, ok := filepath.Join(dir, "open"), filepath.Join(dir, "ok")
	for f, mode := range map[string]os.FileMode{open: 0o644, ok: 0o600} {
		if err := os.WriteFile(f, []byte(token+"\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		base, token, file string
		ok                bool
	}{
		{"https://example.test", token, "", true}, {"http://localhost:1", token, "", true}, {"http://[::1]:1", "", ok, true},
		{"http://example.test", token, "", false}, {"http://127.0.0.1.example.test", token, "", false}, {"https://u:p@example.test", token, "", false},
		{"https://example.test?token=x", token, "", false}, {"example.test", token, "", false}, {"https://example.test", "", "", false},
		{"https://example.test", token, ok, false}, {"https://example.test", "", open, false}, {"https://example.test", "two\nlines", "", false},
	} {
		_, err := New(Config{Base: c.base, Token: c.token, TokenFile: c.file, MaxBytes: 1, MaxAge: 1})
		if (err == nil) != c.ok || err != nil && strings.Contains(err.Error(), "canary") {
			t.Errorf("%+v: %v", c, err)
		}
	}
	// A certificate nobody vouches for is refused, and nothing is sent.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the request went out") }))
	srv.Config.ErrorLog = nil
	defer srv.Close()
	p, _ := pusher(t, srv.URL, t.TempDir(), nil)
	start(t, p)
	_ = p.Write(context.Background(), batch("b", "e", 1, time.Now()))
	waitFor(t, p, "distrusted", func(s Status) bool { return s.State == "misconfigured" && strings.Contains(s.LastError, "certificate") })
}

// A batch is late when it waited here, not when the database's clock differs from
// this machine's. Receivers ignore late batches for alerts.
func TestLateMeansWaitedNotAnotherClock(t *testing.T) {
	r := newReceiver(t)
	p, _ := pusher(t, r.URL+"/base", t.TempDir(), nil)
	start(t, p)
	_ = p.Write(context.Background(), batch("slow-clock", "e", 1, time.Now().Add(-48*time.Hour)))
	waitFor(t, p, "sent", func(s Status) bool { return s.Sent+s.Dropped == 1 })
	if s := p.Status(); s.Dropped != 0 {
		t.Fatalf("dropped a batch that never waited: %+v", s)
	}
	if b := decode(t, r.attempts()[0]); b.Backfill {
		t.Error("a batch sent at once is marked as backfill")
	}
}

// Plans are the other part of a batch that can be huge.
func TestOversizedBatchKeepsItsNumbers(t *testing.T) {
	r := newReceiver(t)
	p, _ := pusher(t, r.URL+"/base", t.TempDir(), func(c *Config) { c.MaxBytes = 1 << 30 })
	start(t, p)
	e := batch("big", "e", 1, time.Now())
	e.Load = []telemetry.LoadSample{{WaitClass: "none", Seconds: 60, Samples: 1}}
	for range 12 {
		e.Plans = append(e.Plans, telemetry.PlanRecord{Plan: json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)})
	}
	_ = p.Write(context.Background(), e)
	s := waitFor(t, p, "done", func(s Status) bool { return s.Sent+s.Dropped == 1 })
	if s.Sent != 1 {
		t.Fatalf("the whole batch was lost: %+v", s)
	}
	b := decode(t, r.attempts()[0])
	if len(b.Load) != 1 || len(b.Plans) != 0 || b.Coverage.DroppedItems != 12 || len(e.Plans) != 12 {
		t.Errorf("load %d, plans %d, dropped %d, caller's plans %d", len(b.Load), len(b.Plans), b.Coverage.DroppedItems, len(e.Plans))
	}
}

func decode(t *testing.T, a attempt) (b telemetry.Batch) {
	t.Helper()
	if err := json.Unmarshal(a.body, &b); err != nil {
		t.Fatal(err)
	}
	return b
}
