package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/evaluate"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
	"github.com/pgrundev/pgbot/internal/verdict"
	"github.com/pgrundev/pgbot/internal/waitevent"
)

// The scenarios in testdata/scenarios are the shared examples of what PGBot
// concludes. Each file holds one request and the full answer. Every interface
// has to give that answer, here and in the programs that ask this engine, so a
// rule that changes shows up as a changed file. To write them again:
//
//	go test ./cmd/pgbot -run TestScenarios -update-scenarios
var updateScenarios = flag.Bool("update-scenarios", false, "write testdata/scenarios again")

const scenarioDir = "../../testdata/scenarios"

type scenario struct {
	Name    string           `json:"name"`
	Summary string           `json:"summary"`
	Request evaluate.Request `json:"request"`
	Result  json.RawMessage  `json:"result"`
	// want is what the scenario is about, written by hand: a wrong rule cannot
	// pass by writing its own answer. For an analysis: "finding_id:severity", for
	// incidents: "rule:severity:open" or "rule:severity:resolved", and where it matters
	// "role:rule:role" and "tell:action:rule that leads the message" and "change:kind:object:confidence" of what explains it; for the others see
	// check and historyFacts.
	want []string
	// only: nothing but want may be reported.
	only bool
}

// scenarioGrades are worked out by hand: 100, less 10 for a critical finding, 3 for a
// warning and 1 for a note; critical while a critical finding is open; never above
// good while something could not be read. Advice alone costs nothing.
var scenarioGrades = map[string]string{
	"healthy_database":        "100 healthy complete",
	"slow_queries":            "100 healthy complete", // only advice
	"query_regressions":       "100 healthy complete", // only advice
	"missing_indexes":         "94 healthy complete",
	"waiting_for_blocks":      "97 healthy complete",
	"work_mem_too_large":      "97 healthy complete",
	"memory_unknown":          "100 healthy complete",
	"open_to_the_api":         "83 critical complete",
	"security_not_applicable": "100 healthy complete",
	"security_unknown":        "100 good partial",
	"high_connection_usage":   "90 critical complete",
	"blocking_chains":         "84 critical complete",
	"deadlocks":               "97 healthy complete",
	"replication_lag":         "80 critical complete",
	"autovacuum_problems":     "84 critical complete",
	"transaction_id_age":      "90 critical complete",
	"temporary_file_spills":   "97 healthy complete",
	"excessive_wal":           "97 healthy complete",
	"missing_permissions":     "100 unknown partial",
	"insufficient_history":    "100 healthy complete",
}

var scenarioTime = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// healthySnapshot is a mid-sized PostgreSQL 17 server with nothing to report.
// The other snapshots change what their name says and leave the rest alone.
func healthySnapshot() *model.Context {
	ok := model.Section{Exactness: model.ExactnessScraped}
	at := func(ago time.Duration) *time.Time { return ptr(scenarioTime.Add(-ago)) }
	const day = 24 * time.Hour
	table := func(name string, live, dead int64, gb float64) model.TableStat {
		return model.TableStat{Schema: "public", Name: name, TotalBytes: int64(gb * (1 << 30)), LiveTuples: live, DeadTuples: dead, DeadRatio: float64(dead) / float64(live+dead),
			SeqScans: 12, IndexScans: 4_800_000, ModsSinceAnalyze: live / 200, LastAutoanalyze: at(5 * time.Hour), LastAutovac: at(6 * time.Hour), AutovacuumCount: 220,
			Updates: 900_000, HotUpdates: 780_000, RelTuples: ptr(float64(live)), XIDAge: ptr(int64(60_000_000)), MXIDAge: ptr(int64(1_000_000))}
	}
	return &model.Context{
		SchemaVersion: model.SchemaVersion, CollectedAt: scenarioTime, Fingerprint: "scenario00000001",
		Server: model.ServerInfo{VersionNum: 170002, VersionText: "PostgreSQL 17.2", Database: "shop", StartedAt: at(40 * day), UptimeSeconds: int64((40 * day).Seconds()),
			Extensions: []string{"pg_stat_statements", "plpgsql"}, Capabilities: []string{}, HasPgMonitor: true},
		Window: model.Window{SampleSeconds: 10, StatsResetAt: at(20 * day), PostmasterStartAt: at(40 * day), WindowAgeSeconds: ptr(int64((20 * day).Seconds())), StatsWindowDays: ptr(20.0)},
		Health: &model.Health{Section: ok, Connections: 34, TPS: ptr(420.0), CommitsPerSec: ptr(419.0), RollbacksPerSec: ptr(1.0), RollbackRatio: ptr(0.0024), CacheHitRatio: ptr(0.997),
			CacheBlocks: ptr(int64(2_400_000)), DeadlocksPerMin: ptr(0.0), DeadlocksTotal: ptr(int64(0)), TempBytesPerSec: ptr(0.0), TupReturnedPerS: ptr(52_000.0), TupWrittenPerS: ptr(310.0)},
		Activity: &model.Activity{Section: ok, Total: 34, Active: 4, Idle: 30, ByState: map[string]int{"active": 4, "idle": 30}, LongestXactSec: 0.4, LongestIdleXactSec: ptr(0.0), LongestActiveSec: 0.4},
		Locks:    &model.Locks{Section: ok},
		Queries: &model.Queries{Section: ok, Enabled: true, TotalExecMS: 9_000_000, PgssCount: 900, PgssMax: 5000, PgssResetAt: at(20 * day), Top: []model.QueryStat{
			{QueryID: 1001, Query: "SELECT * FROM orders WHERE id = $1", Calls: 40_000_000, TotalMS: 3_200_000, MeanMS: 0.08, MaxMS: 40, Rows: 40_000_000, CacheHit: ptr(0.999)},
			{QueryID: 1002, Query: "UPDATE orders SET status = $1 WHERE id = $2", Calls: 900_000, TotalMS: 180_000, MeanMS: 0.2, MaxMS: 60, Rows: 900_000, CacheHit: ptr(0.998), WALBytes: 400_000_000}}},
		Tables: &model.Tables{Section: ok, DBSizeBytes: 18 << 30, Top: []model.TableStat{table("orders", 20_000_000, 400_000, 9), table("customers", 2_000_000, 20_000, 1)}},
		Indexes: &model.Indexes{Section: ok, Total: 2, Scanned: 2, Catalog: []model.IndexDetail{
			{Schema: "public", Table: "orders", Name: "orders_pkey", Method: "btree", Keys: []string{"id"}, Unique: true, Primary: true, Valid: true, Scans: 4_800_000, Bytes: 450 << 20, Definition: "CREATE UNIQUE INDEX orders_pkey ON public.orders USING btree (id)"},
			{Schema: "public", Table: "customers", Name: "customers_pkey", Method: "btree", Keys: []string{"id"}, Unique: true, Primary: true, Valid: true, Scans: 4_800_000, Bytes: 45 << 20, Definition: "CREATE UNIQUE INDEX customers_pkey ON public.customers USING btree (id)"}}},
		WAL:         &model.WAL{Section: ok, BytesPerSec: ptr(180_000.0), RecordsPerSec: ptr(900.0), DirBytes: ptr(int64(1 << 30)), DirFiles: 64},
		IO:          &model.IO{Section: ok, CheckpointsTimed: 9_800, CheckpointsReq: 12, BuffersWrittenPerS: ptr(20.0)},
		Replication: &model.Replication{Section: ok},
		Settings: &model.Settings{Section: ok, Overrides: map[string]string{}, Params: map[string]string{"max_connections": "200", "shared_buffers": "8GB", "work_mem": "16MB", "hash_mem_multiplier": "2", "track_io_timing": "on",
			"autovacuum": "on", "fsync": "on", "full_page_writes": "on", "synchronous_commit": "on", "max_wal_size": "8192", "wal_level": "replica", "autovacuum_freeze_max_age": "200000000"}},
		Limits:     &model.Limits{Section: ok, ConnectionsUsed: 34, ConnectionsMax: 200, ConnectionsUsable: 197, ConnectionsReserved: 3, MaxXIDAge: 60_000_000, MaxMXIDAge: 1_000_000},
		ActivePeak: &model.ActivePeak{Sessions: 12, ObservedSeconds: (7 * day).Seconds(), Source: model.PeakFromHistory},
		HostMemory: &model.HostMemory{TotalBytes: 32 << 30, Scope: "host", MeasuredAt: scenarioTime.Add(-time.Minute)},
		Horizon:    &model.VacuumHorizon{Section: ok},
		Sequences:  &model.Sequences{Section: ok},
		Archiver:   &model.Archiver{Section: ok},
		Checksums:  &model.Checksums{Section: ok},
		Collation:  &model.Collation{Section: ok},
		Security: &model.Security{Section: ok, APIRoles: []string{"anon", "authenticated"}, Checks: []model.SecurityCheck{
			{Finding: "table_exposed_without_rls", State: model.CheckDone}, {Finding: "rls_without_policy", State: model.CheckDone},
			{Finding: "view_bypasses_rls", State: model.CheckDone}, {Finding: "security_definer_search_path", State: model.CheckDone}}},
		WaitProfile: &model.WaitProfile{Available: true, Samples: 400, WindowSeconds: 40, Buckets: []model.WaitBucket{
			{Type: "CPU", Count: 340, Share: 0.85}, {Type: "IO", Count: 60, Share: 0.15, Events: []model.WaitEvent{{Event: "DataFileRead", Count: 60, Share: 0.15}}}}},
	}
}

func analysisScenario(name, summary string, want []string, only bool, change func(c *model.Context, in map[string]any)) scenario {
	c := healthySnapshot()
	in := map[string]any{"analyze_schema_version": "1.0.0", "snapshot": c}
	if change != nil {
		change(c, in)
	}
	return evaluation(name, summary, "analysis", in, want, only)
}

func evaluation(name, summary, kind string, input any, want []string, only bool) scenario {
	raw, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return scenario{Name: name, Summary: summary, want: want, only: only, Request: evaluate.Request{SchemaVersion: evaluate.SchemaVersion, ID: name, Kind: kind, Input: raw}}
}

// followed is one database followed through batches: a scenario for each step, with
// the state that the step before answered.
func followed(steps ...struct {
	name, summary string
	want          []string
	batch         func(b *telemetry.Batch)
}) (out []scenario) {
	var state *incident.State
	for i, step := range steps {
		start := scenarioTime.Add(time.Duration(i) * time.Minute)
		b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Epoch: "00000000-0000-4000-8000-000000000000", Seq: int64(i + 1),
			Start: start, End: start.Add(time.Minute), SentAt: start.Add(61 * time.Second), Target: telemetry.Target{Fingerprint: "scenario00000001", Database: "shop", VersionNum: 170002},
			Coverage:   telemetry.Coverage{WallSeconds: 60, CoveredSeconds: 60, Polls: 6},
			Collectors: []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusOK}}}
		b.Metrics = measured(b, map[string]float64{"pg_up": 1, "pg_connections_used": 34, "pg_connections_usable": 197, "pg_connections_max": 200, "pg_replication_lag": 4096, "pg_deadlocks": 0})
		if step.batch != nil {
			step.batch(b)
		}
		in := incident.Input{Now: b.SentAt, Batch: b, State: state}
		if b.Snapshot != nil {
			var c struct{ Findings []incident.Finding }
			if err := json.Unmarshal(b.Snapshot, &c); err != nil {
				panic(err)
			}
			in.Findings, in.FollowFindings = c.Findings, true
		}
		out = append(out, evaluation(step.name, step.summary, "incidents", in, step.want, true))
		r, err := incident.Evaluate(in)
		if err != nil {
			panic(err)
		}
		state = r.State
	}
	return out
}

// measured gives a batch these values and no others.
func measured(b *telemetry.Batch, values map[string]float64) (out []telemetry.Metric) {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		m := telemetry.Metric{Name: name, Kind: telemetry.Metrics[name].Kind, Unit: telemetry.Metrics[name].Unit, At: b.End.Add(-5 * time.Second), Value: values[name]}
		if m.Kind == telemetry.KindDelta {
			m.IntervalSeconds = 60
		}
		out = append(out, m)
	}
	return out
}

// labelled is one more value, of a metric with a dimension.
func labelled(b *telemetry.Batch, name, dim, value string, v float64) {
	m := measured(b, map[string]float64{name: v})[0]
	m.Dims = map[string]string{dim: value}
	b.Metrics = append(b.Metrics, m)
}

// inspection gives a batch a snapshot with the findings the engine has for it.
func inspection(change func(c *model.Context)) func(b *telemetry.Batch) {
	return func(b *telemetry.Batch) {
		c := healthySnapshot()
		c.CollectedAt = b.End.Add(-20 * time.Second)
		if change != nil {
			change(c)
		}
		c.Findings = findings.Compute(c)
		if c.Findings == nil {
			c.Findings = []model.Finding{}
		}
		raw, err := json.Marshal(c)
		if err != nil {
			panic(err)
		}
		b.Snapshot = raw
	}
}

func damaged(c *model.Context) {
	c.Checksums.Failures = []model.ChecksumFailure{{Database: "shop", Count: 3}}
}

// unarchived is a server whose archive_command fails, 42 times so far.
func unarchived(c *model.Context) {
	c.Settings.Params["archive_mode"] = "on"
	*c.Archiver = model.Archiver{Section: c.Archiver.Section, ArchivedCount: 900, LastArchivedTime: ptr(scenarioTime.Add(-time.Hour)), FailedCount: 42, LastFailedTime: ptr(scenarioTime.Add(20 * time.Second)), HasArchiveCommand: true}
}

func incidentScenarios() (out []scenario) {
	type step = struct {
		name, summary string
		want          []string
		batch         func(b *telemetry.Batch)
	}
	down := func(b *telemetry.Batch) {
		b.Metrics = measured(b, map[string]float64{"pg_up": 0})
		b.Coverage = telemetry.Coverage{WallSeconds: 60, FailedPolls: 6}
		b.Collectors[0] = telemetry.CollectorStatus{Name: "activity", Status: telemetry.StatusUnreachable, Reason: "connection refused"}
	}
	unknown := func(b *telemetry.Batch) { // the collector says nothing about the database
		b.Metrics, b.Collectors, b.Coverage = nil, []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusDenied, Reason: "permission denied"}}, telemetry.Coverage{WallSeconds: 60}
	}
	value := func(name string, v float64) func(*telemetry.Batch) {
		return func(b *telemetry.Batch) {
			for i := range b.Metrics {
				if b.Metrics[i].Name == name {
					b.Metrics[i].Value = v
				}
			}
		}
	}
	blocked := func(wait float64) func(*telemetry.Batch) {
		return func(b *telemetry.Batch) {
			at, began := b.End.Add(-5*time.Second), scenarioTime.Add(-time.Hour)
			b.Sessions = []telemetry.SessionSample{{PID: 4100, BackendStart: began, At: at, State: "idle in transaction", QueryID: "1002", XactSeconds: wait + 20, QuerySeconds: wait + 10}}
			b.Blocking = []telemetry.BlockEdge{{At: at, WaiterPID: 4201, WaiterBackendStart: began, BlockerPID: 4100, BlockerBackendStart: began, WaitSeconds: wait, LockType: "transactionid"},
				{At: at, WaiterPID: 4202, WaiterBackendStart: began, BlockerPID: 4201, BlockerBackendStart: began, WaitSeconds: wait - 20, LockType: "tuple"}}
		}
	}
	outage := followed(
		step{"outage_opens", "No connection succeeds for a minute.", []string{"source_unreachable:critical:open"}, down},
		step{"outage_without_evidence", "The next batch says nothing about the database: the outage stays open.", []string{"source_unreachable:critical:open"}, unknown},
		step{"outage_ends", "A connection succeeds again.", []string{"source_unreachable:critical:resolved"}, nil})
	blocking := followed(
		step{"sustained_blocking", "Two sessions wait behind one idle transaction, the longest for 45 seconds.", []string{"sustained_blocking:warn:open"}, blocked(45)},
		step{"sustained_blocking_unobserved", "Sessions could not be read: the blocking is neither over nor worse.", []string{"sustained_blocking:warn:open"}, unknown},
		step{"sustained_blocking_escalates", "The same sessions wait for more than five minutes.", []string{"sustained_blocking:critical:open"}, blocked(330)},
		step{"sustained_blocking_ends", "Sessions were read, and none waits.", []string{"sustained_blocking:critical:resolved"}, nil})
	partly := followed(
		step{"blocking_seen_before_a_failed_look", "Two sessions were seen waiting for 45 seconds; the last look at the locks ran into its time limit. What was seen counts.", []string{"sustained_blocking:warn:open"}, func(b *telemetry.Batch) {
			blocked(45)(b)
			b.Collectors = []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusError, Reason: "lock graph: statement timeout"}}
		}})
	// One transaction holds a row that 160 clients want.
	forgotten := func(age float64) func(*telemetry.Batch) {
		return func(b *telemetry.Batch) {
			at, began := b.End.Add(-5*time.Second), scenarioTime.Add(-time.Hour)
			value("pg_connections_used", 175)(b)
			b.Metrics = append(b.Metrics, measured(b, map[string]float64{"pg_longest_idle_in_transaction": age - 1, "pg_longest_transaction": age})...)
			b.Sessions = []telemetry.SessionSample{{PID: 4100, BackendStart: began, At: at, State: "idle in transaction", QueryID: "1002", XactSeconds: age, QuerySeconds: age - 1}}
			for pid := 4201; pid <= 4360; pid++ {
				b.Sessions = append(b.Sessions, telemetry.SessionSample{PID: pid, BackendStart: began, At: at, State: "active", WaitClass: "Lock", WaitEvent: "Lock:transactionid", QueryID: "1002", XactSeconds: age - 5, QuerySeconds: age - 5})
				b.Blocking = append(b.Blocking, telemetry.BlockEdge{At: at, WaiterPID: pid, WaiterBackendStart: began, BlockerPID: 4100, BlockerBackendStart: began, WaitSeconds: age - 5, LockType: "transactionid"})
			}
		}
	}
	transaction := followed(
		step{"forgotten_transaction", "160 of 175 connections wait for one idle transaction: one message, with the blocking as the cause of the full connections.",
			[]string{"sustained_blocking:warn:open", "connection_saturation:warn:open", "role:sustained_blocking:cause", "role:connection_saturation:symptom", "tell:new:sustained_blocking"}, forgotten(60)},
		step{"forgotten_transaction_is_the_cause", "The transaction has been idle for more than five minutes. The same message names it as the cause.",
			[]string{"long_idle_transaction:warn:open", "long_transaction:warn:open", "sustained_blocking:critical:open", "connection_saturation:warn:open",
				"role:long_idle_transaction:cause", "role:long_transaction:symptom", "role:sustained_blocking:symptom", "role:connection_saturation:symptom", "tell:escalated:long_idle_transaction"}, forgotten(330)},
		step{"forgotten_transaction_ends", "It was rolled back, and nobody waits any more.",
			[]string{"long_idle_transaction:warn:resolved", "long_transaction:warn:resolved", "sustained_blocking:critical:resolved", "connection_saturation:warn:resolved", "tell:resolved:long_idle_transaction"},
			func(b *telemetry.Batch) {
				b.Metrics = append(b.Metrics, measured(b, map[string]float64{"pg_longest_idle_in_transaction": 0, "pg_longest_transaction": 1})...)
			}})
	unrelated := followed(step{"two_unrelated_problems", "Connections are near the limit, and two sessions wait for one idle transaction. Two are not 175, so there are two messages.",
		[]string{"sustained_blocking:warn:open", "connection_saturation:warn:open", "role:sustained_blocking:independent", "role:connection_saturation:independent", "tell:new:sustained_blocking", "tell:new:connection_saturation"},
		func(b *telemetry.Batch) { value("pg_connections_used", 175)(b); blocked(45)(b) }})
	connections := followed(
		step{"connections_high", "170 of the 197 slots open to ordinary roles were taken for a minute.", []string{"connection_saturation:warn:open"}, value("pg_connections_used", 170)})
	lag := followed(
		step{"replica_behind_at_first", "A replica is 1 GB behind for one minute, which is too short to report.", nil, value("pg_replication_lag", 1<<30)},
		step{"replica_stays_behind", "It is still 1 GB behind a minute later.", []string{"replication_lag:warn:open"}, value("pg_replication_lag", 1<<30)})
	disk := func(used float64) func(*telemetry.Batch) {
		return func(b *telemetry.Batch) {
			labelled(b, "host_fs_total", "fs", "data", 200<<30)
			labelled(b, "host_fs_available", "fs", "data", math.Round((1-used)*100)*(2<<30))
		}
	}
	full := followed(
		step{"disk_nearly_full", "The data disk is 92% full.", []string{"low_disk_space:warn:open"}, disk(0.92)},
		step{"disk_full", "Nothing is left on the data disk.", []string{"low_disk_space:critical:open"}, disk(1)},
		step{"disk_not_measured", "No host metrics came: the disk is not taken for empty.", []string{"low_disk_space:critical:open"}, nil},
		step{"disk_has_room_again", "The data disk is 60% full.", []string{"low_disk_space:critical:resolved"}, disk(0.60)})
	retained := func(b *telemetry.Batch) {
		b.Metrics = append(b.Metrics, measured(b, map[string]float64{"pg_replicas": 0})...)
		labelled(b, "pg_slot_retained_wal", "active", "true", 0)
		labelled(b, "pg_slot_retained_wal", "active", "false", 40<<30)
	}
	slot := followed(
		step{"slot_retains_wal_at_first", "An inactive slot keeps 40 GB of WAL for one minute: its consumer may only be restarting.", nil, retained},
		step{"slot_retains_wal", "It is still inactive a minute later.", []string{"slot_retains_wal:critical:open"}, retained})
	archiving := followed(
		step{"archiving_fails", "Attempts to archive fail, and the inspection shows no success since: one incident, not two.", []string{"wal_archiving_failed:critical:open"}, inspection(unarchived)},
		step{"archiving_not_read", "The next inspection could not read the archiver: nothing is known to be repaired.", []string{"wal_archiving_failed:critical:open"}, inspection(func(c *model.Context) {
			c.Archiver = &model.Archiver{Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "permission denied"}}
		})})
	finding := followed(
		step{"critical_finding", "The inspection finds damaged pages, which no other rule looks at.", []string{"critical_finding:critical:open"}, inspection(damaged)},
		step{"critical_finding_failed_inspection", "The next inspection failed: the finding stays open.", []string{"critical_finding:critical:open"}, func(b *telemetry.Batch) {
			b.Collectors = append(b.Collectors, telemetry.CollectorStatus{Name: "inspect", Status: telemetry.StatusError, Reason: "timeout"})
		}},
		step{"critical_finding_partial_inspection", "The one after it could not read the checksum counters: the finding stays open.", []string{"critical_finding:critical:open"}, inspection(func(c *model.Context) {
			c.Checksums = &model.Checksums{Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "permission denied"}}
		})},
		step{"critical_finding_gone", "The counters were read, and they show no damage.", []string{"critical_finding:critical:resolved"}, inspection(nil)})
	uncovered := followed(step{"critical_finding_without_metric", "The inspection counts 190 of 197 connections, and the batch has no metric of connections: the finding speaks for the rule.", []string{"critical_finding:critical:open"},
		func(b *telemetry.Batch) {
			b.Metrics = measured(b, map[string]float64{"pg_up": 1})
			inspection(func(c *model.Context) { c.Limits.ConnectionsUsed = 190 })(b)
		}})
	// Two replicas were usual for hours; one has been missing for five minutes.
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: "00000000-0000-4000-8000-000000000001", Epoch: "00000000-0000-4000-8000-000000000000", Seq: 1, Start: scenarioTime, End: scenarioTime.Add(5 * time.Minute),
		SentAt: scenarioTime.Add(301 * time.Second), Target: telemetry.Target{Fingerprint: "scenario00000001", Database: "shop", VersionNum: 170002}, Coverage: telemetry.Coverage{WallSeconds: 300, CoveredSeconds: 300, Polls: 30},
		Collectors: []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusOK}}}
	b.Metrics = measured(b, map[string]float64{"pg_up": 1, "pg_replicas": 1})
	replica := []scenario{evaluation("replica_disconnected", "Two replicas were connected for hours, and for five minutes only one is.", "incidents", incident.Input{Now: b.SentAt, Batch: b,
		State: &incident.State{LastEnd: &scenarioTime, ObservedSeconds: 7200, Baselines: []incident.Baseline{{Key: "replicas", Calls: 2, At: &scenarioTime}}}}, []string{"replica_disconnected:warn:open"}, true)}
	nothing := followed(step{"no_evidence", "Nothing could be measured: no incident opens, and nothing is called healthy.", nil, unknown})
	return slices.Concat(outage, blocking, partly, transaction, unrelated, connections, lag, full, slot, archiving, finding, uncovered, replica, lostIndex(), nothing)
}

// lostIndex is a statement that took 2 ms per call for an hour and takes 45 ms since its
// index was dropped.
func lostIndex() []scenario {
	at := func(minutes int) time.Time { return scenarioTime.Add(time.Duration(minutes) * time.Minute) }
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: "00000000-0000-4000-8000-000000000001", Epoch: "00000000-0000-4000-8000-000000000000", Seq: 1, Start: at(0), End: at(1),
		SentAt: at(1).Add(time.Second), Target: telemetry.Target{Fingerprint: "scenario00000001", Database: "shop", VersionNum: 170002}, Coverage: telemetry.Coverage{WallSeconds: 60, CoveredSeconds: 60, Polls: 6},
		Collectors: []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusOK}, {Name: "statements", Status: telemetry.StatusOK}},
		Queries:    []telemetry.QueryDelta{{QueryID: "2002", TopLevel: true, Calls: 600, TotalMS: 27_000, Rows: 7200, SharedHit: 1_200_000, SharedRead: 30_000}}}
	b.Metrics = measured(b, map[string]float64{"pg_up": 1, "pg_statement_calls": 600})
	raw, err := json.Marshal(scenarioPlan(`[{"Plan":{"Node Type":"Index Scan","Relation Name":"orders","Index Name":"orders_customer_id_idx","Index Cond":"(customer_id = 42)","Plan Rows":12}}]`, "2002", at(-30)))
	if err != nil {
		panic(err)
	}
	in := incident.Input{Now: b.SentAt, Batch: b,
		State: &incident.State{LastEnd: ptr(at(0)), ObservedSeconds: 7200, Signals: []incident.Signal{{Kind: incident.QueryRegression, Key: "2002//true", BreachSeconds: 60}},
			Baselines: []incident.Baseline{{Key: "2002//true", Calls: 30_000, TotalMS: 60_000, Seconds: 3000, At: ptr(at(-1))}}},
		Changes:    []outcome.Change{{Kind: incident.IndexDropped, Object: "public.orders.orders_customer_id_idx", After: at(-10), Before: at(0).Add(20 * time.Second)}},
		Statements: []outcome.Statement{{QueryID: "2002", Text: "SELECT * FROM orders WHERE customer_id = $1"}},
		Plans:      []telemetry.PlanRecord{{PlanID: "plan_1", ObservedAt: at(-30), Source: plan.SourceAutoExplain, Mode: "estimated", QueryID: "2002", Linkage: "query_id", Plan: raw}}}
	open := []string{"query_regression:critical:open", "role:query_regression:independent", "tell:new:query_regression"}
	known := evaluation("index_dropped", "A statement got slower when an index was dropped that its plan had used. The incident names the change, and the next step is about the index.", "incidents", in,
		append(slices.Clone(open), "change:schema.index_dropped:public.orders.orders_customer_id_idx:high"), true)
	in.Changes[0].After, in.Changes[0].Before = at(-20), at(-10)
	return []scenario{known, evaluation("index_dropped_before", "The same, but the statement was still fast after the index was gone: the index is not the cause, and none is named.", "incidents", in, open, true)}
}

func scenarios() []scenario {
	return slices.Concat(baseScenarios(), incidentScenarios(), fixScenarios(), waitScenarios(), briefScenarios())
}

func waitScenarios() []scenario {
	e := func(typ, event string) waitevent.Event { return waitevent.Event{Type: typ, Event: event} }
	return []scenario{evaluation("wait_events", "What sessions wait for, by the names of different versions. A type stands in for an event without an entry, and an unknown name is said to be unknown.",
		"wait_events", waitevent.Request{Events: []waitevent.Event{e("IO", "DataFileRead"), e("IO", "WALSync"), e("IO", "WalSync"), e("IPC", "BufferIo"), e("Lock", "transactionid"),
			e("LWLock", "LockManager"), e("Client", "ClientRead"), e("IO", "SlruRead"), e("Activity", "AutovacuumMain"), e("", ""), e("Quantum", "Foam")}},
		[]string{"DataFileRead:IO:event", "WALSync:IO:event", "WalSync:IO:event", "BufferIo:IO:event", "transactionid:Lock:event", "LockManager:LWLock:event", "ClientRead:Client:event",
			"SlruRead:IO:type", "AutovacuumMain:Activity:type", "::type", "Foam:Quantum:unknown"}, false)}
}

func baseScenarios() []scenario {
	hour := func(from int, ms float64) map[string]any {
		f := scenarioTime.Add(time.Duration(from) * time.Hour)
		return map[string]any{"from": f, "to": f.Add(time.Hour), "covered_seconds": 3600, "queries": []map[string]any{
			{"query_id": "1001", "top_level": true, "text": "SELECT * FROM orders WHERE id = $1", "calls": 50_000, "total_ms": 50_000 * ms, "rows": 50_000, "shared_blks_hit": 200_000},
			{"query_id": "2002", "top_level": true, "text": "SELECT count(*) FROM orders WHERE customer_id = $1", "calls": 4_000, "total_ms": 4_000 * ms * 20, "rows": 4_000, "shared_blks_hit": 800_000}}}
	}
	timed := func(controlMS, candidateMS float64, correctness string) map[string]any {
		var rounds []map[string]any
		for i := range 15 {
			var a, b []float64
			for j := range 20 {
				f := 1 + 0.02*float64((i*7+j*3)%5-2) // a repeatable wobble of four percent
				a, b = append(a, math.Round(controlMS*f*1e4)/1e4), append(b, math.Round(candidateMS*f*1e4)/1e4)
			}
			rounds = append(rounds, map[string]any{"control_ms": a, "candidate_ms": b})
		}
		status := "pass"
		if correctness == "different" {
			rounds, status = nil, "fail"
		}
		return map[string]any{"policy": verdict.DefaultPlan.Policy, "seed": 1, "checks": []map[string]string{{"name": "change_applies", "status": "pass"}, {"name": "identical_results", "status": status}},
			"queries": []map[string]any{{"id": "orders_by_customer", "role": "target", "kind": "read", "correctness": correctness, "rounds": rounds}}}
	}
	// past asks for the hour before scenarioTime, minute by minute. The hour before it
	// had one session in IO and commits at 10 a second. Collection began long ago.
	past := func(change func(q *timeline.Request)) timeline.Request {
		from := scenarioTime.Add(-time.Hour)
		q := timeline.Request{Now: scenarioTime, Requested: timeline.Range{From: from, To: scenarioTime},
			Kept:     timeline.Kept{StartedAt: ptr(from.Add(-240 * time.Hour)), LastEnd: ptr(scenarioTime)},
			Observed: &timeline.Observed{Previous: &timeline.CoverageRow{At: from.Add(-time.Hour), Covered: 3600, Polls: 360}},
			Load:     &timeline.LoadRows{Previous: []timeline.LoadRow{{Class: "IO", Seconds: 3600}}},
			Queries: &timeline.QueryRows{Texts: map[string]string{"1001": "SELECT * FROM orders WHERE id = $1", "1002": "COMMIT"},
				Load:     []timeline.LoadRow{{Class: "IO", Event: "IO:DataFileRead", QueryID: "1001", Seconds: 6000}, {Class: "none", Seconds: 1200}},
				Counters: []timeline.CounterRow{{QueryID: "1001", TopLevel: true, Calls: 50_000, TotalMS: 6_000_000, Rows: 50_000, SharedHit: 200_000}, {QueryID: "1002", TopLevel: true, Calls: 50_000, TotalMS: 500}},
				Previous: []timeline.CounterRow{{QueryID: "1001", TopLevel: true, Calls: 50_000, TotalMS: 3_000_000}}},
			Metrics: &[]timeline.SeriesRow{{Name: "pg_commits", Value: ptr(72_000.0), Seconds: ptr(3600.0), PreviousValue: ptr(36_000.0), PreviousSeconds: ptr(3600.0)}}}
		for i := range 60 {
			q.Observed.Rows = append(q.Observed.Rows, timeline.CoverageRow{At: from.Add(time.Duration(i) * time.Minute), Covered: 60, Polls: 6})
			q.Load.Rows = append(q.Load.Rows, timeline.LoadRow{Step: i, Class: "IO", Seconds: 100}, timeline.LoadRow{Step: i, Class: "none", Seconds: 20})
		}
		if change != nil {
			change(&q)
		}
		return q
	}
	// compared has the rows of the 15 minutes before scenarioTime and of the hour before those.
	compared := func() analysis.WindowRequest {
		split := scenarioTime.Add(-15 * time.Minute)
		rows := func(from time.Time, minutes, without int, seconds float64) *analysis.WindowRows {
			w := &analysis.WindowRows{StatementSeconds: ptr(seconds), Texts: map[string]string{"1001": "SELECT * FROM orders WHERE id = $1"}}
			for i := without; i < minutes; i++ {
				w.Observed.Rows = append(w.Observed.Rows, timeline.CoverageRow{At: from.Add(time.Duration(i) * time.Minute), Covered: 60, Polls: 6})
			}
			return w
		}
		base, recent := rows(split.Add(-time.Hour), 60, 10, 3000), rows(split, 15, 0, 720)
		base.Counters = []timeline.CounterRow{{QueryID: "1001", TopLevel: true, Calls: 50_000, TotalMS: 50_000, Rows: 50_000}, {QueryID: "1001", Calls: 400, TotalMS: 800, Rows: 400}}
		recent.Counters = []timeline.CounterRow{{QueryID: "1001", TopLevel: true, Calls: 12_000, TotalMS: 60_000, Rows: 12_000}}
		recent.Load = []timeline.LoadRow{{Class: "IO", Event: "IO:DataFileRead", QueryID: "1001", Seconds: 60, Samples: 12}}
		recent.Observed.Rows[3].Dropped = 7
		return analysis.WindowRequest{Now: scenarioTime, Kept: timeline.Kept{StartedAt: ptr(split.Add(-240 * time.Hour)), LastEnd: ptr(scenarioTime)}, Baseline: base, Current: recent}
	}
	return []scenario{
		evaluation("history_period", "An hour with twice the load, twice the commits and twice the time per call of the hour before.", "history", past(nil),
			[]string{"coverage:1", "gaps:0", "previous:available", "sessions:2 was 1", "query 1001:120 ms was 60 ms", "hidden:1", "pg_commits:20/s was 10/s"}, true),
		evaluation("history_gap", "The database could not be reached for ten minutes, and for five more nothing arrived: averages divide by the 45 minutes observed.", "history", past(func(q *timeline.Request) {
			q.Observed.Rows, q.Load.Rows = append(q.Observed.Rows[:20:20], q.Observed.Rows[35:]...), append(q.Load.Rows[:40:40], q.Load.Rows[70:]...)
			for i := range 10 {
				q.Observed.Rows = append(q.Observed.Rows, timeline.CoverageRow{At: q.Requested.From.Add(time.Duration(20+i) * time.Minute), Failed: 6, Reason: "source_unreachable"})
			}
			q.Queries.Load[0].Seconds, q.Queries.Load[1].Seconds = 4500, 900
			q.Queries.Counters[0].Calls, q.Queries.Counters[0].TotalMS, q.Queries.Counters[0].Rows = 37_500, 4_500_000, 37_500
			(*q.Metrics)[0].Value, (*q.Metrics)[0].Seconds = ptr(54_000.0), ptr(2700.0)
		}), []string{"coverage:0.75", "gaps:2", "gap 10m0s:source_unreachable", "gap 5m0s:not_running", "sessions:2 was 1", "pg_commits:20/s was 10/s"}, false),
		evaluation("history_counter_reset", "The statistics were reset within the hour: counters are a minimum, and rates divide by the 50 minutes they were measured.", "history", past(func(q *timeline.Request) {
			c := &q.Queries.Counters[0]
			c.Calls, c.TotalMS, c.Rows, c.Partial = 40_000, 4_800_000, 40_000, true
			(*q.Metrics)[0].Value, (*q.Metrics)[0].Seconds = ptr(60_000.0), ptr(3000.0)
		}), []string{"coverage:1", "gaps:0", "query 1001:120 ms was 60 ms", "partial 1001", "pg_commits:20/s was 10/s"}, false),
		evaluation("history_too_short", "Collection began half an hour ago: the time before it is not idle time, and nothing is compared.", "history", past(func(q *timeline.Request) {
			q.Kept.StartedAt = ptr(q.Requested.From.Add(30 * time.Minute))
			q.Observed.Rows, q.Observed.Previous, q.Load.Rows = q.Observed.Rows[30:], nil, q.Load.Rows[60:]
			(*q.Metrics)[0] = timeline.SeriesRow{Name: "pg_commits", Value: ptr(36_000.0), Seconds: ptr(1800.0)}
			q.Queries.Load[0].Seconds, q.Queries.Load[1].Seconds = 3000, 600
			q.Queries.Counters[0].Calls, q.Queries.Counters[0].TotalMS, q.Queries.Counters[0].Rows = 25_000, 3_000_000, 25_000
			q.Queries.Previous, q.Load.Previous = nil, nil
		}), []string{"coverage:0.5", "gaps:1", "gap 30m0s:not_started", "previous:not_started", "sessions:2", "query 1001:120 ms", "pg_commits:20/s"}, false),
		evaluation("query_windows", "The recent quarter of an hour against the hour before it: ten minutes missing, counters read less often than activity, records dropped, one statement also called inside a function.", "query_windows", compared(),
			[]string{"baseline:3000 s", "baseline weak:83% of the period was observed (1 gap(s), the first: the collector was not running)", "baseline 1001:50000 calls", "baseline 1001 inside a function:400 calls",
				"recent:720 s", "recent weak:80% of the period was observed (statement counters were not read all the time)", "recent weak:the collector dropped records at its limits, so small queries can be missing", "recent 1001:12000 calls"}, true),
		evaluation("change_faster", "A tested index makes the query four times as fast, with the same rows.", "verify", timed(8, 2, "identical"), []string{"verdict:pass", "performance:improved"}, false),
		evaluation("change_slower", "A tested change makes the query slower.", "verify", timed(2, 3, "identical"), []string{"verdict:fail", "performance:regressed"}, false),
		evaluation("change_wrong_rows", "A rewrite returns other rows: it fails, however fast it is.", "verify", timed(8, 2, "different"), []string{"verdict:fail", "performance:inconclusive"}, false),
		analysisScenario("healthy_database", "Nothing is wrong, and nothing is reported.", nil, true, nil),
		analysisScenario("slow_queries", "Two statements take four times as long as in the hour before, with the same number of calls.", []string{"advice:query.slower_per_call"}, false, func(_ *model.Context, in map[string]any) {
			in["query_windows"] = map[string]any{"source": "monitor_history", "baseline": hour(-2, 0.5), "current": hour(-1, 2)}
		}),
		analysisScenario("query_regressions", "Between two inspections the mean time of one statement went from 0.2 ms to 1.5 ms.", []string{"advice:query.slower_per_call"}, false, func(c *model.Context, in map[string]any) {
			was := healthySnapshot()
			was.CollectedAt = scenarioTime.Add(-time.Hour)
			in["previous_snapshot"] = was
			q := &c.Queries.Top[1]
			q.Calls, q.TotalMS = q.Calls+100_000, q.TotalMS+150_000
			q.MeanMS = q.TotalMS / float64(q.Calls)
			c.Queries.TotalExecMS += 150_000
		}),
		analysisScenario("missing_indexes", "A large table is read from end to end, over and over, for one column without an index.", []string{"seq_scan_heavy:warn"}, false, func(c *model.Context, _ map[string]any) {
			c.Tables.Top[0].SeqScans, c.Tables.Top[0].IndexScans = 90_000, 2_000
			c.Indexes.UnindexedFKs = []model.UnindexedFK{{Schema: "public", Table: "orders", Constraint: "orders_customer_id_fkey", Columns: "customer_id", ColumnNames: []string{"customer_id"}, ChildBytes: 9 << 30}}
		}),
		analysisScenario("waiting_for_blocks", "Sessions wait for blocks that others are reading. An older collector counted that under IPC; it is time on storage like the reads themselves: 87% together.", []string{"wait_io_bound:warn"}, true, func(c *model.Context, _ map[string]any) {
			c.WaitProfile.Samples, c.WaitProfile.Buckets = 230, []model.WaitBucket{
				{Type: "IO", Count: 100, Share: 100.0 / 230, Events: []model.WaitEvent{{Event: "DataFileRead", Count: 80, Share: 80.0 / 230}, {Event: "BufFileRead", Count: 20, Share: 20.0 / 230}}},
				{Type: "IPC", Count: 100, Share: 100.0 / 230, Events: []model.WaitEvent{{Event: "BufferIo", Count: 100, Share: 100.0 / 230}}},
				{Type: "CPU", Count: 30, Share: 30.0 / 230}}
		}),
		analysisScenario("work_mem_too_large", "Seventy sessions were active at once, and work_mem is 256 MB: sorts and hashes could take 52 GB where 24 GB are left.", []string{"work_mem_overcommit:warn"}, true, func(c *model.Context, _ map[string]any) {
			c.Settings.Params["work_mem"], c.ActivePeak.Sessions = "256MB", 70
		}),
		analysisScenario("memory_unknown", "The same without the server's memory: no finding, and the question is named as not checked.", []string{"unchecked:memory for sorts and hashes"}, false, func(c *model.Context, _ map[string]any) {
			c.Settings.Params["work_mem"], c.ActivePeak.Sessions, c.HostMemory = "256MB", 70, nil
		}),
		analysisScenario("open_to_the_api", "A web API's visitors can write to one table and read past the policies of another through a view; a function trusts the caller's search_path.",
			[]string{"table_exposed_without_rls:critical", "view_bypasses_rls:warn", "security_definer_search_path:warn", "rls_without_policy:info"}, true, func(c *model.Context, _ map[string]any) {
				s := c.Security
				s.Exposed, s.ExposedTotal = []model.SecuredRelation{{Schema: "public", Name: "feedback", Kind: "table", Anon: "SELECT, INSERT", Authenticated: "SELECT, INSERT"}, {Schema: "public", Name: "countries", Kind: "table", Anon: "SELECT"}}, 2
				s.NoPolicy, s.NoPolicyTotal = []model.SecuredRelation{{Schema: "public", Name: "invoices", Kind: "table"}}, 1
				s.OwnerViews, s.OwnerViewsTotal = []model.SecuredRelation{{Schema: "public", Name: "order_totals", Kind: "view", Authenticated: "SELECT"}}, 1
				s.Definers, s.DefinersTotal = []model.DefinerFunction{{Schema: "public", Name: "close_account", Arguments: "bigint", PublicExecute: true}}, 1
			}),
		analysisScenario("security_not_applicable", "The roles anon and authenticated do not exist: three of the four checks are not applicable, and that is no gap.", nil, true, func(c *model.Context, _ map[string]any) {
			c.Security.APIRoles = nil
			for i := range c.Security.Checks[:3] {
				c.Security.Checks[i].State, c.Security.Checks[i].Reason = model.CheckNotApplicable, "the roles anon and authenticated do not exist"
			}
		}),
		analysisScenario("security_unknown", "The privileges and policies could not be read: the category has no score, and the database is not called healthy.", []string{"unchecked:security"}, false, func(c *model.Context, _ map[string]any) {
			c.Security = &model.Security{Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "permission denied for table pg_policy"}}
		}),
		analysisScenario("high_connection_usage", "190 of 197 usable connections are taken.", []string{"connection_saturation:critical"}, true, func(c *model.Context, _ map[string]any) {
			c.Limits.ConnectionsUsed, c.Health.Connections, c.Activity.Total, c.Activity.Idle = 190, 190, 190, 186
			c.Activity.ByState = map[string]int{"active": 4, "idle": 186}
		}),
		analysisScenario("blocking_chains", "A session idle in its transaction for seven minutes holds up two others.", []string{"blocking_chains:critical", "idle_in_transaction:warn"}, false, func(c *model.Context, _ map[string]any) {
			c.Activity.IdleInTransaction, c.Activity.Waiting, c.Activity.LongestIdleXactSec, c.Activity.LongestXactSec = 1, 2, ptr(420.0), 420
			c.Locks = &model.Locks{Section: model.Section{Exactness: model.ExactnessScraped}, BlockedCount: 2, Roots: []model.BlockingRoot{{PID: 4100, Blocks: 2, State: "idle in transaction", AppName: "[application 1]", XactSeconds: 420}},
				Chains: []model.BlockingRow{{BlockedPID: 4201, BlockingPIDs: []int64{4100}, WaitEvent: "transactionid", WaitSeconds: 380, BlockedQuery: "UPDATE orders SET status = $1 WHERE id = $2"},
					{BlockedPID: 4202, BlockingPIDs: []int64{4201}, WaitEvent: "tuple", WaitSeconds: 310, BlockedQuery: "UPDATE orders SET status = $1 WHERE id = $2"}}}
		}),
		analysisScenario("deadlocks", "240 deadlocks in the hour since the previous inspection.", []string{"deadlocks:warn"}, true, func(c *model.Context, in map[string]any) {
			was := healthySnapshot()
			was.CollectedAt = scenarioTime.Add(-time.Hour)
			in["previous_snapshot"] = was
			c.Health.DeadlocksPerMin, c.Health.DeadlocksTotal = ptr(4.0), ptr(int64(240))
		}),
		analysisScenario("replication_lag", "One replica replays ten minutes and 6 GB behind; an abandoned slot keeps 40 GB of WAL.", []string{"replica_lag_time:critical", "replication_slot_inactive:critical"}, false, func(c *model.Context, _ map[string]any) {
			c.Replication.Replicas = []model.ReplicaRow{{ClientAddr: "[address 1]", AppName: "[application 2]", State: "streaming", SyncState: "async", ReplayLagSec: ptr(600.0), WriteLagB: 1 << 20, FlushLagB: 2 << 20, ReplayLagB: 6 << 30}}
			c.Replication.Slots = []model.ReplicationSlot{{Name: "old_reader", Type: "logical", Active: false, RetainedBytes: 40 << 30, WALStatus: "extended"}}
		}),
		analysisScenario("autovacuum_problems", "Half of a large table is dead rows, and autovacuum is off for it.", []string{"table_bloat:warn", "autovacuum_disabled_on_table:critical"}, false, func(c *model.Context, _ map[string]any) {
			t := &c.Tables.Top[0]
			t.DeadTuples, t.DeadRatio, t.AutovacuumDisabled, t.LastAutovac, t.AutovacuumCount = 20_000_000, 0.5, true, nil, 0
		}),
		analysisScenario("transaction_id_age", "The oldest table is 1.9 billion transactions old.", []string{"txid_wraparound:critical"}, false, func(c *model.Context, _ map[string]any) {
			c.Limits.MaxXIDAge, c.Tables.Top[0].XIDAge = 1_900_000_000, ptr(int64(1_900_000_000))
		}),
		analysisScenario("temporary_file_spills", "Sorts write 60 MB of temporary files a second with 4 MB of work_mem.", []string{"work_mem_low:warn"}, false, func(c *model.Context, _ map[string]any) {
			c.Health.TempBytesPerSec, c.Settings.Params["work_mem"] = ptr(60.0*(1<<20)), "4MB"
		}),
		analysisScenario("excessive_wal", "Checkpoints are forced by WAL volume instead of the timer.", []string{"checkpoints_forced:warn"}, false, func(c *model.Context, _ map[string]any) {
			c.WAL.BytesPerSec, c.IO.CheckpointsTimed, c.IO.CheckpointsReq, c.Settings.Params["max_wal_size"] = ptr(90.0*(1<<20)), 300, 2_400, "1024"
		}),
		analysisScenario("missing_permissions", "The role may not read other roles' statements, replication or WAL: the gaps are named, and nothing is guessed.", []string{"unchecked:query workload"}, false, func(c *model.Context, _ map[string]any) {
			no := model.Section{Exactness: model.ExactnessUnavailable, Reason: "permission denied"}
			c.Server.HasPgMonitor = false
			c.Queries.Top, c.Queries.TotalExecMS, c.Queries.PgssHidden = nil, 0, 900
			c.Replication, c.WAL = &model.Replication{Section: no}, &model.WAL{Section: no}
			c.WaitProfile = &model.WaitProfile{Reason: "needs pg_monitor"}
		}),
		analysisScenario("insufficient_history", "Statistics are five minutes old, and the earlier window is almost empty: no comparison and no claim about unused indexes.", nil, false, func(c *model.Context, in map[string]any) {
			c.Window.WindowAgeSeconds, c.Window.StatsWindowDays, c.Window.StatsResetAt = ptr(int64(300)), ptr(300.0/86400), ptr(scenarioTime.Add(-5*time.Minute))
			old := hour(-2, 0.5)
			old["covered_seconds"] = 60
			in["query_windows"] = map[string]any{"source": "monitor_history", "baseline": old, "current": hour(-1, 2)}
			c.Indexes.Unused = []model.IndexStat{{Schema: "public", Table: "orders", Name: "orders_status_idx", Bytes: 200 << 20, Columns: []string{"status"}, Method: "btree"}}
		}),
	}
}

func TestScenarios(t *testing.T) {
	list := scenarios()
	var files []string
	for _, s := range list {
		files = append(files, s.Name+".json")
		t.Run(s.Name, func(t *testing.T) {
			r := evaluate.Do(s.Request, "test")
			if r.Error != nil {
				t.Fatal(r.Error)
			}
			s.Result, _ = json.Marshal(r.Result)
			s.check(t)
			path := filepath.Join(scenarioDir, s.Name+".json")
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", " ")
			if err := enc.Encode(s); err != nil {
				t.Fatal(err)
			}
			if *updateScenarios {
				if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if was, err := os.ReadFile(path); err != nil || !bytes.Equal(was, b.Bytes()) {
				t.Errorf("the answer is not the one on file (%v); if the rule was meant to change, write the scenarios again and review the difference", err)
			}
			s.interfaces(t)
		})
	}
	have, _ := filepath.Glob(filepath.Join(scenarioDir, "*.json"))
	for _, f := range have {
		if !slices.Contains(files, filepath.Base(f)) {
			t.Errorf("%s belongs to no scenario", f)
		}
	}
}

// check holds the answer against what was written by hand.
func (s scenario) check(t *testing.T) {
	if facts := map[string]func(*testing.T, []byte) []string{"fix_outcome": fixFacts, "brief": briefFacts}[s.Request.Kind]; facts != nil { // their fields mean something else
		got := facts(t, s.Result)
		for _, w := range s.want {
			if !slices.Contains(got, w) {
				t.Errorf("no %s in %s", w, got)
			}
		}
		return
	}
	var r struct {
		Findings             []model.Finding
		NotChecked           []model.Unchecked  `json:"not_checked"`
		Health               *model.HealthScore `json:"health_score"`
		Advice               []struct{ Rule, Severity string }
		Verdict, Performance string
		Period               *timeline.Period
		State                incident.State
		Notices              []incident.Notice
		Windows              *analysis.WindowPair `json:"query_windows"`
		Events               []waitevent.Explanation
	}
	if err := json.Unmarshal(s.Result, &r); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range r.Findings {
		got = append(got, f.ID+":"+f.Severity)
	}
	for _, e := range r.Events {
		got = append(got, e.Event.Event+":"+e.Class+":"+e.Matched)
	}
	for _, a := range r.Advice {
		got = append(got, "advice:"+a.Rule)
	}
	if r.Period != nil {
		got = historyFacts(t, s.Result)
	}
	if w := r.Windows; w != nil {
		got = append(windowFacts("baseline", w.Baseline), windowFacts("recent", w.Current)...)
	}
	for _, in := range r.State.Incidents {
		state := "resolved"
		if in.Active {
			state = "open"
		}
		got = append(got, in.Kind+":"+in.Severity+":"+state)
	}
	n, want := len(got), 0 // a gap is not a finding, nor is a role or a message
	for _, in := range r.State.Incidents {
		got = append(got, "role:"+in.Kind+":"+in.Role)
		for _, l := range in.Links {
			if l.ToChange() {
				got = append(got, "change:"+l.Kind+":"+l.Key+":"+l.Confidence)
			}
		}
	}
	for _, x := range r.Notices {
		got = append(got, "tell:"+x.Action+":"+x.Lead.Kind)
	}
	for _, u := range r.NotChecked {
		got = append(got, "unchecked:"+u.Area)
	}
	if r.Verdict != "" {
		got = append(got, "verdict:"+r.Verdict, "performance:"+r.Performance)
	}
	for _, w := range s.want {
		if !strings.HasPrefix(w, "role:") && !strings.HasPrefix(w, "tell:") && !strings.HasPrefix(w, "change:") {
			want++
		}
		if !slices.Contains(got, w) {
			t.Errorf("no %s in %s", w, got)
		}
	}
	if s.only && n != want {
		t.Errorf("only %s was expected: %s", s.want, got)
	}
	t.Log(got)
	if s.Request.Kind != "analysis" {
		return
	}
	if r.Health == nil || r.Health.Score == nil {
		t.Fatalf("no score: %+v", r.Health)
	}
	h := r.Health
	if grade := fmt.Sprintf("%d %s %s", *h.Score, h.State, h.Completeness); grade != scenarioGrades[s.Name] {
		t.Errorf("graded %q, want %q", grade, scenarioGrades[s.Name])
	}
	if (h.Completeness == "complete") != (len(h.Gaps) == 0) {
		t.Errorf("%s with the gaps %q", h.Completeness, h.Gaps)
	}
}

// historyFacts puts the numbers a period is about into words.
func historyFacts(t *testing.T, result []byte) (out []string) {
	var r timeline.Report
	if err := json.Unmarshal(result, &r); err != nil {
		t.Fatal(err)
	}
	was := func(now, before *float64, unit string) string {
		text := "unknown"
		if now != nil {
			text = fmt.Sprintf("%.4g%s", *now, unit)
		}
		if before != nil {
			text += fmt.Sprintf(" was %.4g%s", *before, unit)
		}
		return text
	}
	out = append(out, fmt.Sprintf("coverage:%.4g", r.Period.Coverage.Ratio), fmt.Sprintf("gaps:%d", len(r.Period.Gaps)))
	for _, g := range r.Period.Gaps {
		out = append(out, fmt.Sprintf("gap %s:%s", g.To.Sub(g.From), g.Code))
	}
	if v := r.Period.Previous; v.Available {
		out = append(out, "previous:available")
	} else {
		out = append(out, "previous:"+v.Code)
	}
	out = append(out, "sessions:"+was(r.Load.AAS, r.Load.PreviousAAS, ""), fmt.Sprintf("hidden:%d", r.Queries.HiddenHousekeeping))
	for _, q := range r.Queries.Top {
		out = append(out, "query "+q.QueryID+":"+was(q.MeanMS, q.PreviousMeanMS, " ms"))
		if q.Partial {
			out = append(out, "partial "+q.QueryID)
		}
	}
	for _, m := range *r.Metrics {
		out = append(out, m.Name+":"+was(m.Average, m.Previous, "/s"))
	}
	return out
}

func windowFacts(name string, w *analysis.QueryWindow) []string {
	out := []string{fmt.Sprintf("%s:%.4g s", name, w.CoveredSeconds)}
	for _, x := range w.Weak {
		out = append(out, name+" weak:"+x)
	}
	for _, q := range w.Queries {
		where := ""
		if !q.TopLevel {
			where = " inside a function"
		}
		out = append(out, fmt.Sprintf("%s %s%s:%d calls", name, q.QueryID, where, q.Calls))
	}
	return out
}

// interfaces asks the same question in every other way there is.
func (s scenario) interfaces(t *testing.T) {
	same := func(where, answer, field string) {
		t.Helper()
		var got, want any
		if err := json.Unmarshal([]byte(answer), &got); err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if field != "" {
			got = got.(map[string]any)[field]
		}
		_ = json.Unmarshal(s.Result, &want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s gives another answer", where)
		}
	}
	req, _ := json.Marshal(s.Request)
	out, err := runCmd(t, newEvaluateCmd(), string(req))
	same("pgbot evaluate", must(t, out, err), "result")
	args, _ := json.Marshal(map[string]any{"kind": s.Request.Kind, "input": s.Request.Input})
	out, err = evaluateTool(context.Background(), args)
	same("MCP evaluate", must(t, out, err), "result")
	if s.Request.Kind == "analysis" {
		out, err = runCmd(t, newAnalyzeCmd(), string(s.Request.Input), "--stdin")
		same("pgbot analyze", must(t, out, err), "")
	}
}
