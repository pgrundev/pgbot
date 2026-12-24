package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/evaluate"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/watch"
)

// testdata/incidents holds one recorded hour and a half of batches and what came
// of it. Whoever feeds batches to this engine must end with the same episodes.
// Written with the scenarios: -update-scenarios.
const (
	recordedBatches  = "../../testdata/incidents/batches.ndjson"
	recordedEpisodes = "../../testdata/incidents/episodes.json"
)

type episode struct {
	Kind     string  `json:"kind"`
	Key      string  `json:"key"`
	Episode  int     `json:"episode"`
	Severity string  `json:"severity"`
	Observed float64 `json:"observed"`
	Reason   string  `json:"resolved_reason"` // "" while open
}

func inOrder(es []episode) []episode {
	slices.SortFunc(es, func(a, b episode) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key), a.Episode-b.Episode)
	})
	return es
}

func recordBatches() (out []*telemetry.Batch) {
	began := scenarioTime.Add(-time.Hour)
	for i := range 95 {
		in := func(from, to int) bool { return i >= from && i < to }
		start := scenarioTime.Add(time.Duration(i) * time.Minute)
		if i >= 70 {
			start = start.Add(20 * time.Minute) // nobody watched
		}
		b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), CollectorID: "parity", Epoch: "00000000-0000-4000-8000-000000000000", Seq: int64(i + 1),
			Mode: "eco", Start: start, End: start.Add(time.Minute), SentAt: start.Add(61 * time.Second), Target: telemetry.Target{Fingerprint: "scenario00000001", Database: "shop", VersionNum: 170002},
			Coverage:   telemetry.Coverage{WallSeconds: 60, CoveredSeconds: 60, ExpectedPolls: 6, Polls: 6},
			Collectors: []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusOK}, {Name: "statements", Status: telemetry.StatusOK}}}
		if in(60, 63) {
			b.Metrics = measured(b, map[string]float64{"pg_up": 0})
			b.Coverage = telemetry.Coverage{WallSeconds: 60, ExpectedPolls: 6, FailedPolls: 6}
			b.Collectors = []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusUnreachable, Reason: "connection refused"}}
			out = append(out, b)
			continue
		}
		v := map[string]float64{"pg_up": 1, "pg_connections_used": 40, "pg_connections_usable": 97, "pg_connections_max": 100, "pg_deadlocks": 0, "pg_wal_bytes": 120 << 20,
			"pg_replication_lag": 1 << 20, "pg_longest_idle_in_transaction": 0, "pg_longest_transaction": 2}
		slow, calls := 20.0, int64(500)
		switch {
		case in(5, 9):
			v["pg_connections_used"] = float64(84 + 3*(i-5)) // up to 93 of 97
		case in(12, 14), in(20, 22), i == 94: // again within a day, and once more at the end
			b.Blocking = []telemetry.BlockEdge{{At: b.End.Add(-5 * time.Second), WaiterPID: 4201, WaiterBackendStart: began, BlockerPID: 4100, BlockerBackendStart: began, WaitSeconds: 45, LockType: "transactionid"}}
			b.Sessions = []telemetry.SessionSample{{PID: 4100, BackendStart: began, At: b.End.Add(-5 * time.Second), State: "active", QueryID: "1002", XactSeconds: 60, QuerySeconds: 1}}
		case in(24, 26):
			v["pg_deadlocks"] = 2
		case in(40, 46):
			slow = 90 // milliseconds per call instead of 20
		case in(50, 56):
			calls = 9000
		case in(64, 68):
			v["pg_replication_lag"] = 5 << 30
		case in(80, 87):
			v["pg_wal_bytes"] = 1200 << 20
		case in(88, 90):
			v["pg_longest_idle_in_transaction"], v["pg_longest_transaction"] = 400, 410
			b.Sessions = []telemetry.SessionSample{{PID: 4300, BackendStart: began, At: b.End.Add(-5 * time.Second), State: "idle in transaction", QueryID: "1002", XactSeconds: 410, QuerySeconds: 400}}
		}
		b.Queries = []telemetry.QueryDelta{{QueryID: "1001", TopLevel: true, Calls: 500, TotalMS: 500 * slow, Rows: 500}, {QueryID: "1002", TopLevel: true, Calls: calls, TotalMS: float64(calls), Rows: calls}}
		v["pg_statement_calls"] = float64(500 + calls)
		b.Metrics = measured(b, v)
		labelled(b, "host_fs_total", "fs", "data", 100<<30)
		free := 40.0
		if in(33, 36) {
			free = 3
		}
		labelled(b, "host_fs_available", "fs", "data", free*(1<<30))
		switch i { // inspections; between them nothing is known about findings
		case 10, 91:
			inspection(nil)(b)
		case 32, 38:
			inspection(damaged)(b)
		case 48:
			inspection(func(c *model.Context) { damaged(c); unarchived(c) })(b)
		case 58:
			inspection(func(c *model.Context) { c.Checksums = nil })(b)
		}
		out = append(out, b)
		if i == 30 { // an old batch, sent again: nobody is connected in it
			late := *out[7]
			late.BatchID, late.SentAt = "00000000-0000-4000-8000-000000000999", b.SentAt
			out = append(out, &late)
		}
	}
	return out
}

func TestIncidentsAreTheSameInHistoryAndEvaluate(t *testing.T) {
	var rec bytes.Buffer
	for _, b := range recordBatches() {
		line, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		rec.Write(append(line, '\n'))
	}
	if *updateScenarios {
		if err := os.MkdirAll(filepath.Dir(recordedBatches), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordedBatches, rec.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if onFile, err := os.ReadFile(recordedBatches); err != nil || !bytes.Equal(onFile, rec.Bytes()) {
		t.Fatalf("the recording is not the one on file (%v); write it again with -update-scenarios", err)
	}
	h, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close() //nolint:errcheck // test
	w := &watch.Watcher{History: h, Logf: func(string, ...any) {}}
	var state json.RawMessage
	asked := map[[3]any]episode{}
	for _, line := range bytes.Split(bytes.TrimSpace(rec.Bytes()), []byte("\n")) {
		var b telemetry.Batch
		if err := json.Unmarshal(line, &b); err != nil {
			t.Fatal(err)
		}
		if err := h.Write(context.Background(), sampler.Envelope{Batch: &b}); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(context.Background(), sampler.Envelope{Batch: &b}); err != nil {
			t.Fatal(err)
		}
		in := map[string]any{"now": b.SentAt, "batch": json.RawMessage(line)}
		if b.Snapshot != nil {
			var c struct{ Findings json.RawMessage }
			if err := json.Unmarshal(b.Snapshot, &c); err != nil {
				t.Fatal(err)
			}
			in["findings"], in["follow_findings"] = c.Findings, true
		}
		if state != nil {
			in["state"] = state
		}
		raw, _ := json.Marshal(in)
		req, _ := json.Marshal(evaluate.Request{SchemaVersion: evaluate.SchemaVersion, Kind: "incidents", Input: raw})
		out, err := runCmd(t, newEvaluateCmd(), string(req))
		var a struct {
			Result struct {
				Transitions []incident.Transition
				State       json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(must(t, out, err)), &a); err != nil {
			t.Fatal(err)
		}
		state = a.Result.State
		for _, x := range a.Result.Transitions {
			asked[[3]any{x.Kind, x.Key, x.Episode}] = episode{x.Kind, x.Key, x.Episode, x.Severity, x.Observed, x.Reason}
		}
	}
	var evaluated, stored []episode
	for _, e := range asked {
		evaluated = append(evaluated, e)
	}
	r, err := h.Report(history.Options{From: scenarioTime.Add(-time.Hour), To: scenarioTime.Add(24 * time.Hour), Section: "incidents", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range r.Incidents {
		stored = append(stored, episode{x.Kind, x.Key, x.Episode, x.Severity, x.Observed, x.ResolvedReason})
	}
	doc := func(es []episode) string {
		raw, err := json.MarshalIndent(inOrder(es), "", " ")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	if *updateScenarios {
		if err := os.WriteFile(recordedEpisodes, []byte(doc(evaluated)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(recordedEpisodes)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc(evaluated); got != string(want) {
		t.Errorf("pgbot evaluate:\n%s", got)
	}
	if got := doc(stored); got != string(want) {
		t.Errorf("the local history:\n%s", got)
	}
}
