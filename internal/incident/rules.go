// Package incident follows problems of one database over time: it opens an
// incident when a condition has lasted, closes it only on evidence that it ended,
// and reopens it when it returns. It judges the batches of `pgbot monitor run`,
// one after another.
//
// It is a pure function of its input: no I/O, no clock. What has to last between
// two batches is in State, which the caller keeps and hands back.
package incident

import (
	"cmp"
	"fmt"
	"math"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
)

// SchemaVersion versions the documents of this package.
const SchemaVersion = "1.2.0"

// Rule kinds.
const (
	SignalLoss      = "signal_loss"
	SourceDown      = "source_unreachable"
	Saturation      = "connection_saturation"
	Blocking        = "sustained_blocking"
	IdleInTx        = "long_idle_transaction"
	LongTx          = "long_transaction"
	QueryRegression = "query_regression"
	SlowQuery       = "slow_query"
	QueryCalls      = "query_call_spike"
	LowCacheHit     = "low_cache_hit"
	TempSpill       = "temp_file_spill"
	WALSpike        = "wal_spike"
	Deadlocks       = "deadlocks"
	ReplicationLag  = "replication_lag"
	FreezeRisk      = "freeze_risk"
	DiskSpace       = "low_disk_space"
	ArchiveFailures = "wal_archiving_failed"
	SlotWAL         = "slot_retains_wal"
	ReplicaGone     = "replica_disconnected"
	CriticalFinding = "critical_finding"
)

// Units of rule values.
const (
	unitSeconds   = "seconds"
	unitRatio     = "ratio"
	unitMiss      = "miss ratio"
	unitBytes     = "bytes"
	unitBytesRate = "bytes per second"
	unitXIDs      = "transactions"
	unitBaseline  = "times baseline"
	unitRate      = "times usual rate"
	unitMillis    = "milliseconds"
	unitDeadlocks = "deadlocks"
	unitFailures  = "failed attempts"
	unitReplicas  = "replicas"
	unitFindings  = "findings"
)

// Rule is a rule in effect. A value at or above Threshold is a breach, one at or
// below Recover is calm, and between the two nothing is decided.
type Rule struct {
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	NextStep    string  `json:"next_step"`
	Enabled     bool    `json:"enabled"`
	Severity    string  `json:"severity"`
	Unit        string  `json:"unit"`
	Threshold   float64 `json:"threshold"`
	Recover     float64 `json:"recover"`
	// Critical raises the severity from this value on; nil: never.
	Critical *float64 `json:"critical"`
	// ForSeconds and RecoverForSeconds count observed time only.
	ForSeconds        int `json:"for_seconds"`
	RecoverForSeconds int `json:"recover_for_seconds"`
	MinCalls          int `json:"min_calls,omitempty"` // calls in a batch before a statement is judged
	// ColdStart is how long a database must have been observed before the rule can
	// open. It cannot be configured.
	ColdStart int `json:"cold_start_seconds"`
}

func at(v float64) *float64 { return &v }

// defaults, in display order. Limits shared with a finding come from
// internal/findings, where the choice is explained.
var defaults = []Rule{
	{Kind: SignalLoss, Title: "No data from the collector", Description: "No live batch arrived for this long.",
		NextStep: "Check that the collector runs and can reach its receiver. The database itself may be fine.",
		Severity: model.SeverityCritical, Unit: unitSeconds, Threshold: 180, ColdStart: 60},
	{Kind: SourceDown, Title: "Database unreachable", Description: "The collector runs but cannot connect to the database.",
		NextStep: "From the collector's host, check the server, the network path and the login.",
		Severity: model.SeverityCritical, Unit: unitSeconds, Threshold: 1, ForSeconds: 30},
	{Kind: Saturation, Title: "Connections near the limit", Description: "Client connections as a share of the slots open to ordinary roles.",
		NextStep: "Find the application that holds idle connections, then check its pool size.",
		Severity: model.SeverityWarn, Unit: unitRatio, Threshold: findings.ConnSaturationWarn, Recover: 0.75, Critical: at(findings.ConnSaturationCrit), ForSeconds: 60, RecoverForSeconds: 60},
	{Kind: Blocking, Title: "Sessions blocked", Description: "The longest wait behind one root blocker.",
		NextStep: "Open the blocking chain and decide what its root session should do. PGBot never ends sessions.",
		Severity: findings.BlockingSeverity(findings.BlockedWarnSec), Unit: unitSeconds, Threshold: findings.BlockedWarnSec, Critical: at(findings.BlockedCritSec)},
	{Kind: IdleInTx, Title: "Transaction left idle", Description: "The longest time a session has been idle inside a transaction.",
		NextStep: "Find the application that opened the transaction and neither committed nor rolled back.",
		Severity: model.SeverityWarn, Unit: unitSeconds, Threshold: findings.IdleInTxnIncidentSec, Recover: 60, Critical: at(3600)},
	{Kind: LongTx, Title: "Transaction open for long", Description: "The oldest client transaction. One that is mostly idle counts as left idle instead.",
		NextStep: "Find the session and what it is doing. Dead rows newer than its start cannot be removed until it ends.",
		Severity: model.SeverityWarn, Unit: unitSeconds, Threshold: findings.LongXactWarnSec, Recover: 150}, // an age falls only when that transaction ended
	{Kind: QueryRegression, Title: "Query slower than usual", Description: "Time per call against the query's own baseline.",
		NextStep: "Compare the query's captured plans from before and after the change.",
		Severity: model.SeverityWarn, Unit: unitBaseline, Threshold: findings.QuerySlowdownFactor, Recover: 1.3, Critical: at(10), ForSeconds: 120, RecoverForSeconds: 300, MinCalls: 20, ColdStart: 1800},
	{Kind: SlowQuery, Title: "Slow query", Description: "Time per call of a statement that runs often.",
		NextStep: "Look at the query's plan and at what it waits for.",
		Severity: model.SeverityWarn, Unit: unitMillis, Threshold: 500, Recover: 400, Critical: at(5000), ForSeconds: 300, RecoverForSeconds: 300, MinCalls: 10},
	{Kind: QueryCalls, Title: "Query called far more often than usual", Description: "Calls per second against the query's own baseline, after the growth of the other statements is taken out.",
		NextStep: "Look for a loop that runs one statement per row, or for retries without a pause.",
		Severity: model.SeverityInfo, Unit: unitRate, Threshold: 5, Recover: 2, ForSeconds: 300, RecoverForSeconds: 300, MinCalls: 1000, ColdStart: 1800},
	{Kind: LowCacheHit, Title: "Low cache hit ratio", Description: "Share of block reads that shared_buffers did not serve.",
		NextStep: "Look at the queries that read the most blocks; an index or more memory may be missing.",
		Severity: model.SeverityWarn, Unit: unitMiss, Threshold: 1 - findings.CacheHitWarn, Recover: 0.08, ForSeconds: 600, RecoverForSeconds: 600},
	{Kind: TempSpill, Title: "Queries spill to disk", Description: "Temporary files written by sorts and hashes.",
		NextStep: "Find the queries with temporary blocks, then raise work_mem for their role.",
		Severity: model.SeverityWarn, Unit: unitBytesRate, Threshold: findings.TempSpillIncidentBytesPerSec, Recover: 5 << 20, ForSeconds: 600, RecoverForSeconds: 300},
	{Kind: WALSpike, Title: "Unusual amount of WAL", Description: "WAL written against its own average of about a day.",
		NextStep: "Look for bulk writes, index builds, or full-page writes after frequent checkpoints.",
		Severity: model.SeverityInfo, Unit: unitRate, Threshold: 3, Recover: 1.5, ForSeconds: 300, RecoverForSeconds: 300, ColdStart: 1800},
	{Kind: Deadlocks, Title: "Deadlocks detected", Description: "Deadlocks the server counted in one interval.",
		NextStep: "Find the deadlock entries in the server log and make the transactions lock rows in one order.",
		Severity: model.SeverityWarn, Unit: unitDeadlocks, Threshold: 1, RecoverForSeconds: 600},
	{Kind: ReplicationLag, Title: "Replica behind", Description: "WAL that the furthest-behind replica has not replayed.",
		NextStep: "Check the replica's host and network, and long queries there that delay replay.",
		Severity: model.SeverityWarn, Unit: unitBytes, Threshold: findings.ReplicaBehindIncidentBytes, Recover: 64 << 20, Critical: at(4 << 30), ForSeconds: 120, RecoverForSeconds: 60},
	{Kind: FreezeRisk, Title: "Transaction ID age high", Description: "Age of the oldest unfrozen transaction or multixact ID.",
		NextStep: "Find what holds back vacuum: a long transaction, an unused replication slot, or autovacuum turned off.",
		Severity: model.SeverityWarn, Unit: unitXIDs, Threshold: findings.XIDAgeWarn, Recover: 9e8, Critical: at(findings.XIDAgeCrit)},
	// At 100% PostgreSQL cannot write WAL and stops. A share says little about a very
	// large disk, but what is left there also goes faster.
	{Kind: DiskSpace, Title: "Disk nearly full", Description: "Used share of the file system with the data directory, and of the one with WAL. Needs host metrics.",
		NextStep: "Find what grows: WAL kept by a slot or by failing archiving, temporary files, server logs, or tables. Never delete files in pg_wal by hand.",
		Severity: model.SeverityWarn, Unit: unitRatio, Threshold: 0.90, Recover: 0.87, Critical: at(0.95), ForSeconds: 60, RecoverForSeconds: 60},
	// One failed attempt may be a blip, so it takes two batches in a row, or an
	// inspection that saw no success since. PostgreSQL tries again every minute: ten
	// minutes without a failure are several attempts that worked, or nothing to archive.
	{Kind: ArchiveFailures, Title: "WAL archiving fails", Description: "Failed attempts to archive a WAL file.",
		NextStep: "Read the error in the server log and check the target of archive_command: rights, space, network. Until it works, WAL piles up and point-in-time recovery has a hole.",
		Severity: model.SeverityCritical, Unit: unitFailures, Threshold: 1, ForSeconds: 90, RecoverForSeconds: 600},
	{Kind: SlotWAL, Title: "Unused slot keeps WAL", Description: "WAL that the furthest-behind inactive replication slot keeps on disk.",
		NextStep: "Find the consumer of the slot and start it again. Drop the slot only when nothing needs it any more.",
		Severity: model.SeverityWarn, Unit: unitBytes, Threshold: findings.SlotRetainWarnBytes, Recover: 256 << 20, Critical: at(findings.SlotRetainCritBytes), ForSeconds: 120, RecoverForSeconds: 60},
	// A replica that restarts or loses its connection is back within minutes.
	{Kind: ReplicaGone, Title: "Replica disconnected", Description: "Connected replicas fewer than usual. Usual is a number that held for an hour.",
		NextStep: "Check the replica's host, its log and the network. If it was removed on purpose, this ends by itself after a day.",
		Severity: model.SeverityWarn, Unit: unitReplicas, Threshold: 1, ForSeconds: 300, RecoverForSeconds: 60, ColdStart: replicaSeconds},
	{Kind: CriticalFinding, Title: "Critical finding", Description: "A critical finding of the periodic inspection that no other rule covers, one incident for each finding and object.",
		NextStep: "Read what was found in the evidence; `pgbot explain-finding <id>` says how to check and fix it. It ends with the next inspection that no longer finds it.",
		Severity: model.SeverityCritical, Unit: unitFindings, Threshold: 1},
}

func init() {
	for i := range defaults {
		defaults[i].Enabled = true
	}
}

// Defaults returns the documented rules.
func Defaults() []Rule { return append([]Rule(nil), defaults...) }

// RuleOf finds the documented rule of a kind.
func RuleOf(kind string) (Rule, bool) {
	for _, r := range defaults {
		if r.Kind == kind {
			return r, true
		}
	}
	return Rule{}, false
}

// KindOf names the rule that follows a finding: one that measures the same, or the one
// for critical findings.
func KindOf(finding string) string { return cmp.Or(ownRule[finding], CriticalFinding) }

// Override changes what people may change of a rule; nil keeps the level below.
type Override struct {
	Kind              string   `json:"kind" toml:"-"`
	Enabled           *bool    `json:"enabled,omitempty" toml:"enabled"`
	Severity          *string  `json:"severity,omitempty" toml:"severity"`
	Threshold         *float64 `json:"threshold,omitempty" toml:"threshold"`
	Recover           *float64 `json:"recover,omitempty" toml:"recover"`
	Critical          *float64 `json:"critical,omitempty" toml:"critical"`
	ForSeconds        *int     `json:"for_seconds,omitempty" toml:"for_seconds"`
	RecoverForSeconds *int     `json:"recover_for_seconds,omitempty" toml:"recover_for_seconds"`
	MinCalls          *int     `json:"min_calls,omitempty" toml:"min_calls"`
}

// Problem is an override that was left out, and why.
type Problem struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Effective applies overrides in order. One that leads to an impossible rule is
// left out and reported: a wrong limit must not turn a rule off.
func Effective(overrides []Override) ([]Rule, []Problem) {
	rules := Defaults()
	problems := []Problem{}
	for _, o := range overrides {
		i := 0
		for i < len(rules) && rules[i].Kind != o.Kind {
			i++
		}
		if i == len(rules) {
			problems = append(problems, Problem{o.Kind, "This engine has no such rule."})
			continue
		}
		r := o.apply(rules[i])
		if why := r.problem(); why != "" {
			problems = append(problems, Problem{o.Kind, why})
			continue
		}
		rules[i] = r
	}
	return rules, problems
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func (o Override) apply(r Rule) Rule {
	set(&r.Enabled, o.Enabled)
	set(&r.Severity, o.Severity)
	set(&r.Threshold, o.Threshold)
	set(&r.Recover, o.Recover)
	set(&r.ForSeconds, o.ForSeconds)
	set(&r.RecoverForSeconds, o.RecoverForSeconds)
	set(&r.MinCalls, o.MinCalls)
	switch {
	case o.Critical != nil:
		r.Critical = at(*o.Critical)
	case o.Threshold != nil && r.Critical != nil && *r.Critical < r.Threshold:
		r.Critical = at(r.Threshold) // only the default is below it: every breach is critical
	}
	return r
}

// problem says what is wrong with a rule, or "".
func (r Rule) problem() string {
	bad := func(v float64) bool { return math.IsNaN(v) || v < 0 || v > 1e18 }
	seconds := func(n int) bool { return n < 0 || n > 86400 }
	switch {
	case bad(r.Threshold) || r.Threshold == 0:
		return "The threshold must be above zero."
	case bad(r.Recover) || r.Recover >= r.Threshold:
		return "The recovery value must be below the threshold."
	case r.Critical != nil && (bad(*r.Critical) || *r.Critical < r.Threshold):
		return "The critical value must be at least the threshold."
	case rank(r.Severity) < 0:
		return "Severity must be info, warn or critical."
	case seconds(r.ForSeconds) || seconds(r.RecoverForSeconds):
		return "Durations must be between 0 and 24 hours."
	case (r.Unit == unitRatio || r.Unit == unitMiss) && r.Threshold > 1:
		return "This threshold is a ratio between 0 and 1."
	case (r.Unit == unitBaseline || r.Unit == unitRate) && r.Threshold <= 1:
		return "A threshold against a baseline must be above 1 times."
	case r.Kind == SignalLoss && r.Threshold < 60:
		return "Signal loss needs at least 60 seconds."
	case r.Kind == CriticalFinding && r.Threshold != 1:
		return "A finding is there or not; this rule has no other threshold than 1."
	case perQuery(r.Kind) && r.MinCalls < 1:
		return "At least one call is needed to judge a query."
	}
	return ""
}

func perQuery(kind string) bool {
	return kind == QueryRegression || kind == SlowQuery || kind == QueryCalls
}

func rank(severity string) int {
	switch severity {
	case model.SeverityInfo:
		return 0
	case model.SeverityWarn:
		return 1
	case model.SeverityCritical:
		return 2
	}
	return -1
}

func (r Rule) severity(v float64) string {
	if r.Critical != nil && v >= *r.Critical {
		return model.SeverityCritical
	}
	return r.Severity
}

// text writes a value with its unit for people.
func text(v float64, unit string) string {
	switch unit {
	case unitSeconds:
		return duration(v)
	case unitRatio:
		return fmt.Sprintf("%.0f%%", v*100)
	case unitMiss:
		return fmt.Sprintf("%.0f%% of block reads missed the cache", v*100)
	case unitBytes:
		return size(v)
	case unitBytesRate:
		return size(v) + "/s"
	case unitXIDs:
		return fmt.Sprintf("%.0f million transactions", v/1e6)
	case unitBaseline:
		return fmt.Sprintf("%.1f times the usual time per call", v)
	case unitRate:
		return fmt.Sprintf("%.1f times the usual rate", v)
	case unitMillis:
		return fmt.Sprintf("%.0f ms per call", v)
	case unitDeadlocks:
		if v == 1 {
			return "1 deadlock"
		}
	case unitFailures:
		if v == 1 {
			return "1 failed attempt"
		}
	case unitReplicas:
		switch v {
		case 0:
			return "as many replicas as usual"
		case 1:
			return "1 replica fewer than usual"
		}
		return fmt.Sprintf("%.0f replicas fewer than usual", v)
	case unitFindings:
		return "found by an inspection"
	}
	return fmt.Sprintf("%.4g %s", v, unit)
}

func duration(v float64) string {
	if v < 10 && v != math.Trunc(v) {
		return fmt.Sprintf("%.1fs", v)
	}
	s := int64(math.Round(v))
	switch {
	case s >= 3600:
		return fmt.Sprintf("%dh%dm%ds", s/3600, s/60%60, s%60)
	case s >= 60:
		return fmt.Sprintf("%dm%ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

func size(v float64) string {
	switch {
	case v >= 1<<30:
		return fmt.Sprintf("%.1f GB", v/(1<<30))
	case v >= 1<<20:
		return fmt.Sprintf("%.0f MB", v/(1<<20))
	}
	return fmt.Sprintf("%.0f bytes", v)
}
