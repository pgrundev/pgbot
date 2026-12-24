package incident

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

const (
	archivingFailing = "archiving_failing"

	maxFindings  = 50  // incidents one inspection can open; the next one opens the rest
	maxObjectKey = 128 // bytes of an object in a key
	maxText      = 300 // characters of a title or a line of evidence
	maxRows      = 20  // of a finding, in the evidence
)

// ownRule names the rule that measures the same as a finding, all the time instead
// of once an hour.
var ownRule = map[string]string{
	"connection_saturation":     Saturation,
	"blocking_chains":           Blocking,
	"idle_in_transaction":       IdleInTx,
	"long_running_transaction":  LongTx,
	"low_cache_hit":             LowCacheHit,
	"work_mem_low":              TempSpill,
	"deadlocks":                 Deadlocks,
	"replica_behind":            ReplicationLag,
	"replica_disconnected":      ReplicaGone,
	"txid_wraparound":           FreezeRisk,
	"mxid_wraparound":           FreezeRisk,
	"replication_slot_inactive": SlotWAL,
	archivingFailing:            ArchiveFailures,
}

// needs lists the sections of a snapshot that a finding is computed from. Its absence
// says something only when all of them were read. Any finding can be made critical in
// the configuration, so all of them are here.
var needs = func() map[string][]string {
	out := map[string][]string{}
	for sections, ids := range map[string]string{
		"activity":  "idle_in_transaction long_running_transaction autovacuum_saturated autovacuum_long_running",
		"locks":     "blocking_chains",
		"queries":   "pg_stat_statements_missing pgss_entries_evicted",
		"tables":    "table_bloat seq_scan_heavy partition_seq_scan_heavy autovacuum_disabled_on_table table_never_vacuumed autovacuum_starved stale_statistics never_analyzed low_hot_update_ratio",
		"indexes":   "unused_indexes redundant_indexes fk_unindexed",
		"health":    "low_cache_hit work_mem_low high_rollback_ratio",
		"limits":    "connection_saturation connections_overprovisioned txid_wraparound mxid_wraparound",
		"horizon":   "vacuum_horizon_blocked prepared_xact_abandoned",
		"sequences": "sequence_exhaustion int4_identity_column",
		"settings": "fsync_off full_page_writes_off autovacuum_off random_page_cost_high statement_timeout_unset io_timing_off" +
			" checksums_disabled ignore_checksum_failure_on pgaudit_silent pgaudit_logs_parameters pgaudit_double_logging",
		"settings host_memory":          "work_mem_overcommit",
		"security":                      "table_exposed_without_rls rls_without_policy view_bypasses_rls security_definer_search_path",
		"io":                            "checkpoints_forced",
		"checksums":                     "checksum_failures",
		"collation":                     "collation_version_mismatch",
		"replica_identity":              "replica_identity_missing",
		"standby":                       "recovery_conflicts",
		"wait_profile":                  "wait_lock_contention wait_io_bound wait_lwlock_pressure",
		"outlook":                       "connections_growing",
		"deltas":                        "query_slowdown replica_disconnected",
		"deltas health":                 "deadlocks",
		"deltas replication":            "subscription_errors",
		"activity limits":               "idle_connections_high",
		"replication":                   "replication_slot_inactive subscription_worker_down replica_behind",
		"replication wal":               "replica_lag_time",
		"replication settings":          "sync_rep_degraded",
		"archiver":                      "archiving_failing",
		"archiver settings wal":         "archiving_stalled",
		"archiver settings replication": "archiving_disabled",
		"schema_read":                   "index_invalid",
		"findings":                      "suppression_expired suppression_unused",
		"window":                        "stale_stats_window",
	} {
		for id := range strings.FieldsSeq(ids) {
			out[id] = strings.Fields(sections)
		}
	}
	return out
}()

// inspection is the periodic inspection a batch carries. One that failed leaves no
// snapshot, and then nothing at all is said about findings.
type inspection struct {
	c        model.Context
	sections map[string]json.RawMessage
}

func inspected(in Input) *inspection {
	x := &inspection{}
	if !in.FollowFindings || len(in.Batch.Snapshot) == 0 ||
		json.Unmarshal(in.Batch.Snapshot, &x.c) != nil || json.Unmarshal(in.Batch.Snapshot, &x.sections) != nil {
		return nil
	}
	was, _, _ := strings.Cut(x.c.SchemaVersion, ".")
	now, _, _ := strings.Cut(model.SchemaVersion, ".")
	if was != now || x.c.Profile != "" { // another contract, or a run that leaves findings out
		return nil
	}
	return x
}

// read reports whether an inspection without this finding shows that it is gone. A
// finding this engine does not know proves nothing by its absence. open is the
// incident it would end, or nil.
func (x *inspection) read(finding string, open *Incident) bool {
	sections := needs[finding]
	for _, name := range sections {
		if !x.section(name) {
			return false
		}
	}
	flowing := x.c.WAL != nil && x.c.WAL.BytesPerSec != nil && *x.c.WAL.BytesPerSec > 0
	switch finding {
	case "sync_rep_degraded", "replica_lag_time", "replica_behind", "replication_slot_inactive", "subscription_worker_down", "subscription_errors":
		part := "standby positions"
		if finding == "replication_slot_inactive" {
			part = "replication slots"
		} else if strings.HasPrefix(finding, "subscription") {
			part = "logical subscriptions"
		}
		if slices.ContainsFunc(x.c.Replication.Unavailable, func(s string) bool { return strings.HasPrefix(s, part) }) {
			return false
		}
		return finding != "replica_lag_time" || flowing || len(x.c.Replication.Replicas) == 0 // the lag in time stands still without WAL
	case "archiving_stalled": // judged only while WAL is written; a success since then is proof too
		last := x.c.Archiver.LastArchivedTime
		return flowing || open != nil && last != nil && last.After(open.OpenedAt)
	case "work_mem_overcommit": // a quiet moment does not show that a busy one fits
		return findings.MemoryNotChecked(&x.c) == ""
	case "int4_identity_column":
		return x.c.Sequences.NarrowIdentityRead
	case "prepared_xact_abandoned": // the oldest holders only: a full list may have pushed it out
		return len(x.c.Horizon.Holders) < model.MaxHorizonHolders
	}
	return len(sections) > 0
}

func (x *inspection) section(name string) bool {
	raw := x.sections[name]
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "false" {
		return false
	}
	var s struct {
		Exactness string `json:"exactness"`
		Available *bool  `json:"available"`
	}
	_ = json.Unmarshal(raw, &s) // a list or a word has neither
	return s.Exactness != model.ExactnessUnavailable && (s.Available == nil || *s.Available)
}

// found looks for a finding of the inspection, whatever its object.
func (s *step) found(finding string) (found, critical bool) {
	for _, f := range s.given {
		if f.ID == finding {
			found, critical = true, critical || !f.Suppressed && f.Severity == model.SeverityCritical
		}
	}
	return found, critical
}

// masked is a name that was replaced. The number is its position within one
// inspection, so the next one may give it to somebody else.
var masked = regexp.MustCompile(`\[[a-z ]+ \d+\]`)

// key names the problem of a finding: its id and its object. A finding that lists
// many objects (Objects) is one problem under its id alone. Its list is cut to the
// largest tables or the worst rows, so a row that leaves it need not be repaired, and
// fifty tables with one cause must not send fifty messages. The evidence has the rows.
func (f Finding) key() string {
	if f.Object == "" || !findings.StableObject(f.Object) || masked.MatchString(f.Object) {
		return f.ID
	}
	object := f.Object
	if len(object) > maxObjectKey { // cut, with a hash so that two long names stay two
		sum := sha256.Sum256([]byte(object))
		n := maxObjectKey - 17
		for n > 0 && !utf8.RuneStart(object[n]) {
			n--
		}
		object = object[:n] + "~" + hex.EncodeToString(sum[:8])
	}
	return f.ID + ":" + object
}

// findingOf is the finding id in a key; ids have no colon.
func findingOf(key string) string {
	id, _, _ := strings.Cut(key, ":")
	return id
}

// unwanted: somebody turned off the rule that a finding belongs to.
func (s *step) unwanted(finding string) bool {
	rule, ok := ownRule[finding]
	return ok && !s.rules[rule].Enabled
}

// covered reports whether the finding's own rule follows this problem. A rule that got
// no data in this batch does not, unless it has an incident open already.
func (s *step) covered(b *telemetry.Batch, readings []reading, f Finding) bool {
	rule, ok := ownRule[f.ID]
	if !ok {
		return false
	}
	switch rule {
	case ArchiveFailures: // without a command PostgreSQL does not even try, and nothing fails
		a := s.seen.c.Archiver
		return a != nil && a.HasArchiveCommand
	case SlotWAL: // the rule sees sizes, not that a slot loses its WAL
		if r := s.seen.c.Replication; r != nil {
			for _, x := range r.Slots {
				if "slot:"+x.Name == f.Object && (x.WALStatus == "lost" || x.WALStatus == "unreserved") {
					return false
				}
			}
		}
	case FreezeRisk: // the rule sees this database, the finding the oldest one of the server
		l := s.seen.c.Limits
		if l == nil {
			return false
		}
		name, age := "pg_xid_age", l.MaxXIDAge
		if f.ID == "mxid_wraparound" {
			name, age = "pg_mxid_age", l.MaxMXIDAge
		}
		here, ok := metric(b, name)
		if in := s.active(id{FreezeRisk, ""}); !ok && in != nil {
			here.last = value(in.Observed)
		}
		return here.last >= 0.95*float64(age) // the two were not read at the same moment
	case Blocking:
		if watched(b) {
			return true
		}
	}
	if slices.ContainsFunc(readings, func(r reading) bool { return r.kind == rule }) {
		return true
	}
	for k, in := range s.incidents {
		if k.kind == rule && in.Active {
			return true
		}
	}
	return false
}

// criticals follows the critical findings that no other rule covers. A finding that is
// still there and no longer critical neither ends nor renews its incident.
func (s *step) criticals(b *telemetry.Batch, readings []reading) {
	const critical, present, covered, ignored = 4, 3, 2, 1 // the highest of a key counts
	status := map[string]int{}
	var order []string
	groups := map[string][]Finding{}
	for _, f := range s.given {
		key, is := f.key(), critical
		switch {
		case f.ID == "":
			continue
		case f.Suppressed:
			is = ignored
		case f.Severity != model.SeverityCritical:
			is = present
		// Both are inferred from what is not there, so not from a section nobody read.
		case (f.ID == "sync_rep_degraded" || f.ID == "pg_stat_statements_missing") && !s.seen.read(f.ID, nil):
			is = present
		case s.unwanted(f.ID) || s.covered(b, readings, f):
			is = covered
		default:
			if groups[key] == nil {
				order = append(order, key)
			}
			groups[key] = append(groups[key], f)
		}
		status[key] = max(status[key], is)
	}
	fresh := 0
	for _, key := range order {
		if s.active(id{CriticalFinding, key}) == nil {
			fresh++
		}
	}
	left := maxFindings
	for _, key := range order {
		r := findingReading(key, groups[key])
		if s.active(r.id) == nil {
			if left--; left < 0 {
				continue
			}
			if fresh > maxFindings {
				r.evidence["critical_findings_not_opened_yet"] = fresh - maxFindings
			}
		}
		s.judge(r)
	}
	for _, k := range s.known(CriticalFinding) {
		in := s.active(k)
		switch is := status[k.key]; {
		case is == critical:
		case is == present:
			s.judge(reading{id: k, high: 1})
		case is == covered && in != nil:
			s.resolve(k, value(in.Observed), Covered)
		case is == ignored && in != nil:
			s.resolve(k, value(in.Observed), Suppressed)
		case is != 0:
			delete(s.signals, k)
		case s.seen.read(findingOf(k.key), in):
			s.judge(reading{id: k})
		}
	}
}

// findingReading describes the findings of one key; several share it when they have no
// name that lasts, such as two forgotten prepared transactions.
func findingReading(key string, fs []Finding) reading {
	f := fs[0]
	ev := map[string]any{"finding": f.ID}
	if f.Object != "" {
		ev["object"] = clip(f.Object)
	}
	if n := len(f.Objects); n > 0 {
		ev["objects"], ev["object_count"] = clipAll(f.Objects), n
	}
	var lines []string
	for _, x := range fs {
		lines = append(lines, x.Evidence...)
	}
	if len(lines) > 0 {
		ev["observed"] = clipAll(lines)
	}
	if f.Remediation != "" {
		ev["remediation"] = clip(f.Remediation)
	}
	r := one(CriticalFinding, key, 1, ev)
	if r.title = clip(f.Title); f.Title == "" {
		r.title = strings.ReplaceAll(f.ID, "_", " ")
	}
	if len(fs) > 1 {
		r.title += fmt.Sprintf(" (and %d more)", len(fs)-1)
	}
	return r
}

func clip(s string) string {
	if r := []rune(s); len(r) > maxText {
		return string(r[:maxText-1]) + "…"
	}
	return s
}

func clipAll(xs []string) []string {
	out := []string{}
	for _, x := range xs[:min(len(xs), maxRows)] {
		out = append(out, clip(x))
	}
	return out
}
