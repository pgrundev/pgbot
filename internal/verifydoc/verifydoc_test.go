package verifydoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func goodResult() Result {
	at := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	side := func(ms float64) Side { return Side{Calls: 200, MedianMS: ptr(ms), P95MS: ptr(ms * 2)} }
	sum := sha256.Sum256([]byte("CREATE INDEX ON public.orders (customer_id)"))
	return Result{
		SchemaVersion: "1.0.0", JobID: "job1", RequestID: "vreq_00112233", Verdict: VerdictPass, Performance: PerfImproved,
		Reasons: []string{"target query is faster & correct <ok>"},
		Change:  Applied{Kind: KindCreateIndex, SHA256: hex.EncodeToString(sum[:])},
		Manifest: Manifest{Provider: "local", PostgresVersion: "17.4", Rounds: 5, CallsPerRound: 40,
			Policy: Policy{MinEffect: 0.1, MinRounds: 5, MinCalls: 100, RequireImprovement: true}},
		Checks:     []Check{{Name: "results_identical", Status: "pass"}},
		Queries:    []Query{{ID: "q1", Role: "target", Kind: "read", Outcome: PerfImproved, Control: side(19), Candidate: side(0.4), ChangePct: ptr(-97.9), Rounds: 5, Correctness: "identical"}},
		Cleanup:    Cleanup{Status: "clean"},
		Provenance: Provenance{Runner: "runner", RunnerRevision: "abc", HeadSHA: "deadbeef"},
		StartedAt:  at, FinishedAt: at.Add(time.Minute), Scope: "isolated copies",
	}
}

// seal does what a runner does: encode with digest and signature empty, hash,
// then encode again with them filled in.
func seal(t *testing.T, doc any, key []byte) []byte {
	t.Helper()
	blank, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(blank)
	out := strings.Replace(string(blank), `"digest":""`, `"digest":"`+hex.EncodeToString(sum[:])+`"`, 1)
	if key != nil {
		out = strings.Replace(out, `"digest":"`+hex.EncodeToString(sum[:])+`"`, `"digest":"`+hex.EncodeToString(sum[:])+`","signature":"`+Sign(sum, key)+`"`, 1)
	}
	var b bytes.Buffer
	_ = json.Indent(&b, []byte(out), "", "    ")
	return b.Bytes()
}

func TestReadResult_acceptsAndChecksSignature(t *testing.T) {
	key := []byte("k")
	raw := seal(t, goodResult(), key)
	for _, c := range []struct {
		key  []byte
		want string
	}{{nil, SignatureUnchecked}, {key, SignatureValid}} {
		r, sig, err := ReadResult(raw, ReadOptions{Key: c.key, HeadSHA: "DEADBEEF"})
		if err != nil || sig != c.want || r.Queries[0].Outcome != PerfImproved {
			t.Errorf("key %q: %q %v", c.key, sig, err)
		}
	}
	if _, _, err := ReadResult(raw, ReadOptions{Key: []byte("other")}); err == nil {
		t.Error("wrong key accepted")
	}
	if _, _, err := ReadResult(seal(t, goodResult(), nil), ReadOptions{Key: key}); err == nil {
		t.Error("unsigned document accepted although a key was given")
	}
}

// A newer runner may add fields and order them differently; the digest covers
// them without this build knowing them.
func TestReadResult_unknownFieldsStayCovered(t *testing.T) {
	js, _ := json.Marshal(goodResult())
	js = []byte(strings.Replace(strings.Replace(string(js), `"1.0.0"`, `"1.7.0"`, 1), `"job_id"`, `"future":{"b":1.50,"a":"<x>"},"job_id"`, 1))
	raw := seal(t, json.RawMessage(js), nil)
	if _, _, err := ReadResult(raw, ReadOptions{}); err != nil {
		t.Fatalf("additive fields must be accepted: %v", err)
	}
	if _, _, err := ReadResult(bytes.Replace(raw, []byte("1.50"), []byte("1.51"), 1), ReadOptions{}); err == nil {
		t.Error("an edit in an unknown field went unnoticed")
	}
}

func TestReadResult_refuses(t *testing.T) {
	for name, edit := range map[string]func(*Result){
		"other schema":          func(r *Result) { r.SchemaVersion = "2.0.0" },
		"no schema":             func(r *Result) { r.SchemaVersion = "" },
		"no job":                func(r *Result) { r.JobID = "" },
		"unknown verdict":       func(r *Result) { r.Verdict = "PASS!" },
		"unknown performance":   func(r *Result) { r.Performance = "faster" },
		"no change hash":        func(r *Result) { r.Change.SHA256 = "" },
		"no runner":             func(r *Result) { r.Provenance.Runner = "" },
		"reversed times":        func(r *Result) { r.FinishedAt = r.StartedAt.Add(-1) },
		"no cleanup status":     func(r *Result) { r.Cleanup.Status = "" },
		"p95 from few calls":    func(r *Result) { r.Queries[0].Control.Calls = 99 },
		"improved, no medians":  func(r *Result) { r.Queries[0].Control.MedianMS = nil },
		"pass, wrong rows":      func(r *Result) { r.Queries[0].Correctness = "different" },
		"pass, failed check":    func(r *Result) { r.Checks = append(r.Checks, Check{Name: "x", Status: "fail"}) },
		"pass, nothing ran":     func(r *Result) { r.Checks[0].Status = "skipped" },
		"pass, control drifted": func(r *Result) { r.Change.ControlDrift = []string{"index added"} },
		"pass, no improvement":  func(r *Result) { r.Performance = PerfUnchanged },
		"pass, neighbour slower": func(r *Result) {
			q := r.Queries[0]
			q.Role, q.Outcome = "neighbor", PerfRegressed
			r.Queries = append(r.Queries, q)
		},
	} {
		r := goodResult()
		edit(&r)
		if _, _, err := ReadResult(seal(t, r, nil), ReadOptions{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	raw := seal(t, goodResult(), nil)
	for name, bad := range map[string][]byte{
		"tampered":     bytes.Replace(raw, []byte(`"improved"`), []byte(`"unchanged"`), 1),
		"cut":          raw[:len(raw)/2],
		"two docs":     append(append([]byte{}, raw...), raw...),
		"second value": bytes.Replace(raw, []byte(`"job_id"`), []byte(`"Verdict": "fail", "job_id"`), 1),
		"empty":        nil,
		"oversize":     bytes.Repeat([]byte(" "), MaxBytes+1),
	} {
		if _, _, err := ReadResult(bad, ReadOptions{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := ReadResult(raw, ReadOptions{HeadSHA: "cafe"}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Errorf("another head commit: %v", err)
	}
	// A failing verdict may carry the very evidence a passing one may not.
	r := goodResult()
	r.Verdict, r.Queries[0].Correctness = VerdictFail, "different"
	if _, _, err := ReadResult(seal(t, r, nil), ReadOptions{}); err != nil {
		t.Errorf("fail with wrong rows is consistent: %v", err)
	}
}

func goodRequest() *Request {
	return &Request{RequestID: "vreq_00112233", CreatedAt: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC), TargetAlias: "orders-prod",
		Change:   Change{Kind: KindCreateIndex, SQL: "CREATE INDEX ON public.orders (customer_id)", ReviewedBy: "alex"},
		Affected: []AffectedQuery{{QueryID: "42", Role: "target", Text: "SELECT 1"}}, Success: Success{MinEffect: 0.1, RequireImprovement: true},
		Provenance: Source{Tool: "pgbot", ToolVersion: "test"}}
}

func TestRequest_roundTripAndMatch(t *testing.T) {
	raw, err := goodRequest().Encode()
	if err != nil {
		t.Fatal(err)
	}
	q, err := ReadRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	res := seal(t, goodResult(), nil)
	if _, _, err := ReadResult(res, ReadOptions{Request: q}); err != nil {
		t.Errorf("matching result: %v", err)
	}
	q.Change.SHA256 = strings.Repeat("0", 64)
	if _, _, err := ReadResult(res, ReadOptions{Request: q}); err == nil {
		t.Error("a result for another change was accepted")
	}
	q.RequestID = "vreq_99999999"
	if _, _, err := ReadResult(res, ReadOptions{Request: q}); err == nil {
		t.Error("a result for another request was accepted")
	}
	if _, err := ReadRequest(bytes.Replace(raw, []byte("customer_id"), []byte("customer_ix"), 1)); err == nil {
		t.Error("an edited request was accepted")
	}
}

func TestRequest_refuses(t *testing.T) {
	for name, edit := range map[string]func(*Request){
		"host as alias":        func(r *Request) { r.TargetAlias = "db.example.com" },
		"dsn as alias":         func(r *Request) { r.TargetAlias = "postgres://u:p@h/db" },
		"nobody reviewed":      func(r *Request) { r.Change.ReviewedBy = " " },
		"dsn in a risk":        func(r *Request) { r.Risks = []string{"run on postgresql://u@h/db"} },
		"password in sql":      func(r *Request) { r.Change.Kind, r.Change.SQL = KindMigration, "ALTER ROLE x PASSWORD 'hunter2'" },
		"two statements":       func(r *Request) { r.Change.SQL += "; DROP TABLE orders" },
		"not an index":         func(r *Request) { r.Change.SQL = "DROP TABLE orders" },
		"rewrite that writes":  func(r *Request) { r.Change.Kind, r.Change.SQL = KindRewrite, "DELETE FROM orders" },
		"unknown kind":         func(r *Request) { r.Change.Kind = "shell" },
		"impossible threshold": func(r *Request) { r.Success.MinEffect = 1 },
	} {
		r := goodRequest()
		edit(r)
		if _, err := r.Encode(); err == nil {
			t.Errorf("%s: exported", name)
		}
	}
	r := goodRequest()
	r.Change.SQL = "CREATE INDEX ON t (a) WHERE note <> 'a;b'"
	if _, err := r.Encode(); err != nil {
		t.Errorf("a semicolon inside a literal is not a second statement: %v", err)
	}
}
