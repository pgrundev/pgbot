package findings

import (
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

// Meta is the machine-readable metadata for one finding: the contract the
// docs/findings/<id>.md page must match, and the source of truth for the
// `explain-finding` command and the terminal doc references (B7). It is checked
// against what Compute actually emits (TestCatalog_matchesEmitted) so a stale
// Meta fails CI, and against every page's front-matter (the docs test) so a page
// that disagrees with the binary fails CI too.
type Meta struct {
	Severity     string   // base severity: critical | warn | info
	CriticalWhen string   // when the severity escalates to critical ("" if fixed)
	Category     string   // exactly one part of the health score (model.Category*)
	Dimension    string   // Impact.Dimension: risk | storage | latency | throughput
	ObjectClass  string   // suppression object class: cluster|relation|index|query|slot|sub|setting|db
	Scope        string   // what the finding depends on: schema|workload|history|infra (D3-0)
	Requires     []string // capabilities/versions the finding needs
	Thresholds   []string // overridable [thresholds] keys, if any
	Related      []string // finding ids that travel with this one
}

// The four Scopes classify a finding by what it needs to be meaningful — which is
// what makes `--profile=schema` (D3-1) safe on an empty CI database.
//
//	schema   — derivable from the catalog alone; valid on a freshly-migrated,
//	           never-queried database (the only scope --profile=schema keeps).
//	workload — needs query traffic or table activity (scans, dead tuples, waits).
//	history  — needs a baseline snapshot or cumulative-counter delta.
//	infra    — a property of the cluster/host or the server's *settings*, not the
//	           database's schema. Config findings live here on purpose: on a
//	           `services: postgres` container they read the image defaults, so
//	           firing them on a PR reports a throwaway container as the user's DB.
const (
	ScopeSchema   = "schema"
	ScopeWorkload = "workload"
	ScopeHistory  = "history"
	ScopeInfra    = "infra"
)

// validScopes is the closed set; the drift guard rejects anything else.
var validScopes = map[string]bool{
	ScopeSchema: true, ScopeWorkload: true, ScopeHistory: true, ScopeInfra: true,
}

// ValidScope reports whether s is one of the four scopes.
func ValidScope(s string) bool { return validScopes[s] }

// metaScope covers the config-hygiene meta-findings, which have no catalog entry
// (their docs live in configuration.md). They are never `schema` — a schema PR
// check must not fire on the user's .pgbot.toml rot — so they're excluded from
// --profile=schema like everything else non-schema.
var metaScope = map[string]string{
	"suppression_expired": ScopeInfra,
	"suppression_unused":  ScopeInfra,
}

// Scope returns the scope for any finding id pgbot can emit (catalog or meta).
func Scope(id string) string {
	if m, ok := catalog[id]; ok {
		return m.Scope
	}
	return metaScope[id]
}

// metaCategory covers the config-hygiene findings, as metaScope does: a rule nobody
// looks after can hide the next problem.
var metaCategory = map[string]string{
	"suppression_expired": model.CategoryReliability,
	"suppression_unused":  model.CategoryReliability,
}

// Category returns the part of the health score a finding belongs to, "" for an id
// this version does not know.
func Category(id string) string {
	if m, ok := catalog[id]; ok {
		return m.Category
	}
	return metaCategory[id]
}

// IsSchemaScoped reports whether a finding is derivable from the catalog alone
// (the membership --profile=schema keeps). This is a filter over the catalog, not
// a hardcoded list, so it can't drift as findings are added.
func IsSchemaScoped(id string) bool { return Scope(id) == ScopeSchema }

// catalog holds Meta for every finding. B7-0 seeds the two exemplars plus the
// critical review case; B7-1 completes it to all knownIDs (guarded by the docs
// coverage test). Keep entries in sync with the code — the consistency test is
// the backstop.
var catalog = map[string]Meta{
	"blocking_chains": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "the longest wait reaches 5 minutes",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"long_running_transaction", "idle_in_transaction"},
	},
	"index_invalid": {
		Category: model.CategoryIndexing,
		Severity: "critical", CriticalWhen: "an invalid index is still indisready (maintained on every write); failed-build debris (indisready = false, typically 0 bytes) is warn, and any state is warn while a CREATE INDEX CONCURRENTLY is still building",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"unused_indexes"},
	},
	"unused_indexes": {
		Category: model.CategoryIndexing,
		Severity: "warn", CriticalWhen: "",
		Dimension: "storage", ObjectClass: "relation",
		Scope:      "workload",
		Thresholds: []string{"unused_index_min_size_mb"},
		Related:    []string{"redundant_indexes", "low_hot_update_ratio"},
	},
	"table_bloat": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "storage", ObjectClass: "relation",
		Scope:      "workload",
		Thresholds: []string{"dead_ratio_warn"},
		Related:    []string{"low_hot_update_ratio", "vacuum_horizon_blocked", "autovacuum_starved"},
	},
	"redundant_indexes": {
		Category: model.CategoryIndexing,
		Severity: "info", CriticalWhen: "",
		Dimension: "storage", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"unused_indexes", "low_hot_update_ratio"},
	},
	"fk_unindexed": {
		Category: model.CategoryIndexing,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"seq_scan_heavy"},
	},
	"partition_seq_scan_heavy": {
		Category: model.CategoryIndexing,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"seq_scan_heavy"},
	},
	"seq_scan_heavy": {
		Category: model.CategoryIndexing,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"fk_unindexed", "stale_statistics"},
	},
	"autovacuum_disabled_on_table": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"table_never_vacuumed", "autovacuum_starved", "txid_wraparound"},
	},
	"table_never_vacuumed": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"autovacuum_disabled_on_table", "never_analyzed"},
	},
	"autovacuum_starved": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "storage", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"table_bloat", "autovacuum_saturated"},
	},
	"autovacuum_saturated": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "point-in-time; confirm it holds across runs",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"autovacuum_starved", "autovacuum_long_running"},
	},
	"autovacuum_long_running": {
		Category: model.CategoryReliability,
		Severity: "info", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"autovacuum_saturated"},
	},
	"stale_statistics": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"query_slowdown", "never_analyzed"},
	},
	"never_analyzed": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"stale_statistics", "table_never_vacuumed"},
	},
	"low_hot_update_ratio": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "relation",
		Scope:    "workload",
		Requires: []string{"track_counts (default on)"},
		Related:  []string{"table_bloat", "unused_indexes"},
	},
	"low_cache_hit": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"seq_scan_heavy", "wait_io_bound"},
	},
	"idle_in_transaction": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "escalates with the number and age of idle-in-transaction sessions",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"long_running_transaction", "vacuum_horizon_blocked"},
	},
	"long_running_transaction": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"idle_in_transaction", "vacuum_horizon_blocked"},
	},
	"wait_lock_contention": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "cluster",
		Scope:    "workload",
		Requires: []string{"ASH sampling (ash-hz>0)"},
		Related:  []string{"blocking_chains"},
	},
	"wait_io_bound": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:    "workload",
		Requires: []string{"ASH sampling (ash-hz>0)", "track_io_timing"},
		Related:  []string{"low_cache_hit", "seq_scan_heavy"},
	},
	"wait_lwlock_pressure": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:    "workload",
		Requires: []string{"ASH sampling (ash-hz>0)"},
		Related:  []string{"checkpoints_forced"},
	},
	"connection_saturation": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "at/near max_connections",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"connections_overprovisioned", "idle_in_transaction"},
	},
	"txid_wraparound": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "XID age past the critical threshold (approaching the 2.1B wall)",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "infra",
		Related: []string{"autovacuum_off", "vacuum_horizon_blocked", "mxid_wraparound"},
	},
	"sequence_exhaustion": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "recorded position is ≥90% toward the effective terminal bound, or it is past half and the bound is less than 30 days away",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "workload",
		Related: []string{"txid_wraparound", "int4_identity_column"},
	},
	"int4_identity_column": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "the column is int2 (wraps at 32767)",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"sequence_exhaustion"},
	},
	"mxid_wraparound": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "multixact age past the critical threshold",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "infra",
		Related: []string{"txid_wraparound"},
	},
	"vacuum_horizon_blocked": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "the pinned XID age grows large (dimension escalates from storage to risk)",
		Dimension: "storage", ObjectClass: "cluster",
		Scope:   "infra",
		Related: []string{"idle_in_transaction", "long_running_transaction", "prepared_xact_abandoned", "replication_slot_inactive"},
	},
	"prepared_xact_abandoned": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "a prepared (2PC) transaction open over an hour",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "infra",
		Related: []string{"vacuum_horizon_blocked"},
	},
	"sync_rep_degraded": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"replication", "synchronous_standby_names set"},
		Related:  []string{"replica_lag_time", "replica_disconnected"},
	},
	"replica_lag_time": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "replay lag past the critical threshold",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:      "infra",
		Thresholds: []string{"replica_lag_warn_seconds"},
		Requires:   []string{"replication", "WAL flowing"},
		Related:    []string{"sync_rep_degraded", "recovery_conflicts"},
	},
	"recovery_conflicts": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"standby"},
		Related:  []string{"replica_lag_time"},
	},
	"replica_disconnected": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "history",
		Requires: []string{"replication"},
		Related:  []string{"sync_rep_degraded", "replication_slot_inactive"},
	},
	"checksum_failures": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "db",
		Scope:    "infra",
		Requires: []string{"PG12+", "data_checksums=on"},
		Related:  []string{"ignore_checksum_failure_on", "checksums_disabled"},
	},
	"ignore_checksum_failure_on": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"checksum_failures", "checksums_disabled"},
	},
	"checksums_disabled": {
		Category: model.CategoryReliability,
		Severity: "info", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"PG12+"},
		Related:  []string{"checksum_failures"},
	},
	"collation_version_mismatch": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "the database's default collation is the one that changed",
		Dimension: "risk", ObjectClass: "db",
		Scope:    "infra",
		Requires: []string{"PG15+"},
	},
	"replica_identity_missing": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:    "schema",
		Requires: []string{"a publication replicating UPDATE or DELETE"},
		Related:  []string{"subscription_worker_down", "replication_slot_inactive"},
	},
	"pgaudit_silent": {
		Category: model.CategorySecurity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"pgaudit"},
		Related:  []string{"pgaudit_logs_parameters", "pgaudit_double_logging"},
	},
	"pgaudit_logs_parameters": {
		Category: model.CategorySecurity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"pgaudit"},
		Related:  []string{"pgaudit_silent"},
	},
	"pgaudit_double_logging": {
		Category: model.CategorySecurity,
		Severity: "info", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"pgaudit"},
		Related:  []string{"pgaudit_silent"},
	},
	"archiving_failing": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "downgraded to info on a managed provider",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"primary", "archive_mode=on"},
		Related:  []string{"archiving_stalled", "replication_slot_inactive"},
	},
	"archiving_stalled": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "downgraded to info on a managed provider",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"primary", "archive_mode=on"},
		Related:  []string{"archiving_failing"},
	},
	"archiving_disabled": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "downgraded to info on a managed provider",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"primary"},
		Related:  []string{"archiving_failing"},
	},
	"replication_slot_inactive": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "retained WAL past the critical size, or WAL the slot needs is gone or about to go",
		Dimension: "risk", ObjectClass: "slot",
		Scope:   "infra",
		Related: []string{"vacuum_horizon_blocked", "replica_disconnected"},
	},
	"subscription_worker_down": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "sub",
		Scope:    "infra",
		Requires: []string{"logical replication"},
		Related:  []string{"replica_disconnected"},
	},
	"subscription_errors": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "sub",
		Scope:    "history",
		Requires: []string{"PG15+", "logical replication", "a baseline snapshot"},
		Related:  []string{"subscription_worker_down", "replica_identity_missing"},
	},
	"replica_behind": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:    "infra",
		Requires: []string{"replication", "pg_monitor"},
		Related:  []string{"replica_lag_time", "replica_disconnected"},
	},
	"deadlocks": {
		Category: model.CategoryPerformance,
		Severity: "info", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "db",
		Scope:    "history",
		Requires: []string{"a baseline snapshot"},
		Related:  []string{"blocking_chains", "wait_lock_contention", "high_rollback_ratio"},
	},
	"query_slowdown": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "cluster",
		Scope:    "history",
		Requires: []string{"pg_stat_statements", "a baseline snapshot"},
		Related:  []string{"stale_statistics"},
	},
	"pgss_entries_evicted": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope:    "history",
		Requires: []string{"pg_stat_statements"},
		Related:  []string{"pg_stat_statements_missing"},
	},
	"work_mem_low": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "setting",
		Scope:   "workload",
		Related: []string{"work_mem_overcommit", "wait_io_bound"},
	},
	"checkpoints_forced": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "setting",
		Scope:   "workload",
		Related: []string{"wait_lwlock_pressure"},
	},
	"connections_growing": {
		Category: model.CategoryCapacity,
		Severity: "info", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "cluster",
		Scope:   "history",
		Related: []string{"connection_saturation", "idle_connections_high"},
	},
	"idle_connections_high": {
		Category: model.CategoryCapacity,
		Severity: "info", CriticalWhen: "",
		Dimension: "cost", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"connection_saturation", "connections_overprovisioned", "connections_growing"},
	},
	"connections_overprovisioned": {
		Category: model.CategoryCapacity,
		Severity: "info", CriticalWhen: "",
		Dimension: "cost", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"connection_saturation", "work_mem_overcommit"},
	},
	"fsync_off": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"full_page_writes_off"},
	},
	"table_exposed_without_rls": {
		Category: model.CategorySecurity,
		Severity: "warn", CriticalWhen: "anon can write to one of the tables",
		Dimension: "risk", ObjectClass: "relation",
		Scope:    "schema",
		Requires: []string{"a role named anon or authenticated"},
		Related:  []string{"rls_without_policy", "view_bypasses_rls"},
	},
	"rls_without_policy": {
		Category: model.CategorySecurity,
		Severity: "info", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:    "schema",
		Requires: []string{"a role named anon or authenticated"},
		Related:  []string{"table_exposed_without_rls"},
	},
	"view_bypasses_rls": {
		Category: model.CategorySecurity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:    "schema",
		Requires: []string{"PG15+", "a role named anon or authenticated"},
		Related:  []string{"table_exposed_without_rls", "security_definer_search_path"},
	},
	"security_definer_search_path": {
		Category: model.CategorySecurity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "relation",
		Scope:   "schema",
		Related: []string{"view_bypasses_rls"},
	},
	"full_page_writes_off": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"fsync_off"},
	},
	"autovacuum_off": {
		Category: model.CategoryReliability,
		Severity: "critical", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"txid_wraparound", "autovacuum_disabled_on_table"},
	},
	"random_page_cost_high": {
		Category: model.CategoryPerformance,
		Severity: "warn", CriticalWhen: "",
		Dimension: "latency", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"a managed/SSD provider"},
		Related:  []string{"seq_scan_heavy"},
	},
	"work_mem_overcommit": {
		Category: model.CategoryCapacity,
		Severity: "warn", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:    "infra",
		Requires: []string{"memory of the host (pgbot monitor run --host)"},
		Related:  []string{"work_mem_low", "connections_overprovisioned"},
	},
	"statement_timeout_unset": {
		Category: model.CategoryReliability,
		Severity: "info", CriticalWhen: "",
		Dimension: "risk", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"long_running_transaction", "idle_in_transaction"},
	},
	"io_timing_off": {
		Category: model.CategoryPerformance,
		Severity: "info", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "setting",
		Scope:   "infra",
		Related: []string{"wait_io_bound"},
	},
	"high_rollback_ratio": {
		Category: model.CategoryReliability,
		Severity: "warn", CriticalWhen: "",
		Dimension: "throughput", ObjectClass: "cluster",
		Scope: "workload",
	},
	"pg_stat_statements_missing": {
		Category: model.CategoryPerformance,
		Severity: "info", CriticalWhen: "",
		Dimension: "cost", ObjectClass: "cluster",
		Scope:   "infra",
		Related: []string{"pgss_entries_evicted"},
	},
	"stale_stats_window": {
		Category: model.CategoryPerformance,
		Severity: "info", CriticalWhen: "",
		Dimension: "cost", ObjectClass: "cluster",
		Scope:   "workload",
		Related: []string{"query_slowdown"},
	},
}

// metaFindings are config-hygiene notes the suppression system emits about
// ITSELF (B2-3), not diagnoses of the database. They live in the findings list a
// user sees, but their home documentation is docs/configuration.md ("Keeping
// suppressions honest"), not the per-finding catalogue — so the catalogue
// coverage guard exempts them.
var metaFindings = map[string]bool{
	"suppression_expired": true,
	"suppression_unused":  true,
}

// IsMetaFinding reports whether id is a config-hygiene meta-finding (documented
// in configuration.md rather than the findings catalogue).
func IsMetaFinding(id string) bool { return metaFindings[id] }

// MetaFor returns the metadata for a finding id.
func MetaFor(id string) (Meta, bool) { m, ok := catalog[id]; return m, ok }

// CatalogIDs returns the ids that currently have a Meta entry.
func CatalogIDs() []string {
	ids := make([]string, 0, len(catalog))
	for id := range catalog {
		ids = append(ids, id)
	}
	return ids
}

// FindingObjectClass returns the suppression class a finding is keyed by: for an
// aggregate (per-row Objects populated) it's the row class; otherwise the
// finding-level Object's class.
func FindingObjectClass(f model.Finding) string {
	if len(f.Objects) > 0 {
		return ObjectClass(f.Objects[0])
	}
	return ObjectClass(f.Object)
}

// ObjectClass maps a finding's Object string to its suppression class — the
// value a docs page declares and `config` reasons about.
func ObjectClass(object string) string {
	switch {
	case object == "":
		return "cluster"
	case strings.HasPrefix(object, "setting:"):
		return "setting"
	case strings.HasPrefix(object, "slot:"):
		return "slot"
	case strings.HasPrefix(object, "sub:"):
		return "sub"
	case strings.HasPrefix(object, "q:"):
		return "query"
	case strings.HasPrefix(object, "db:"):
		return "db"
	case strings.Contains(object, "."):
		return "relation"
	default:
		return "cluster"
	}
}

// summaries are one-line descriptions for the catalogue index (docs/findings/
// README.md), grouped by dimension. Kept terse — the page has the depth.
var summaries = map[string]string{
	"blocking_chains":              "one session is blocked waiting on locks held by another",
	"index_invalid":                "a failed CREATE INDEX CONCURRENTLY left an invalid index — critical if it's still maintained on writes, warn if it's failed-build debris",
	"unused_indexes":               "indexes with zero scans — storage and write cost, no reads served",
	"table_bloat":                  "dead tuples make a table far larger on disk than its live rows",
	"redundant_indexes":            "an index whose columns are a leading prefix of another",
	"fk_unindexed":                 "a foreign key with no index — slow joins and cascade checks",
	"partition_seq_scan_heavy":     "a partitioned table read end-to-end across its partitions",
	"seq_scan_heavy":               "a large table read mostly by full scans instead of index lookups",
	"autovacuum_disabled_on_table": "autovacuum_enabled=false in reloptions — a table rotting invisibly",
	"table_never_vacuumed":         "a sizable table with no vacuum on record",
	"autovacuum_starved":           "dead tuples past the trigger while autovacuum falls behind",
	"autovacuum_saturated":         "every autovacuum worker busy at the moment sampled",
	"autovacuum_long_running":      "an autovacuum worker has been running over an hour",
	"stale_statistics":             "planner statistics far behind the data — the usual cause of a plan flip",
	"never_analyzed":               "a table with no statistics at all — the planner guesses",
	"low_hot_update_ratio":         "few updates are HOT, so each rewrites every index",
	"low_cache_hit":                "a sustained low buffer cache hit ratio — disk-bound reads",
	"idle_in_transaction":          "sessions idle inside an open transaction, holding locks and the xmin horizon",
	"long_running_transaction":     "a transaction open far too long, pinning vacuum",
	"wait_lock_contention":         "time spent waiting on heavyweight locks (ASH)",
	"wait_io_bound":                "time spent waiting on storage IO (ASH)",
	"wait_lwlock_pressure":         "time spent on lightweight-lock contention (ASH)",
	"connection_saturation":        "connections approaching max_connections",
	"txid_wraparound":              "transaction-id age climbing toward the 2.1-billion read-only wall",
	"sequence_exhaustion":          "a sequence near its effective terminal bound in the increment direction",
	"int4_identity_column":         "a sequence-backed int2/int4 column that will wrap (int4 at 2.1B) regardless of current value",
	"mxid_wraparound":              "multixact-id age climbing toward its own wraparound wall",
	"vacuum_horizon_blocked":       "something pins the xmin horizon so vacuum can't reclaim",
	"prepared_xact_abandoned":      "a prepared (2PC) transaction left open, blocking vacuum forever",
	"sync_rep_degraded":            "fewer synchronous standbys connected than the config requires",
	"replica_lag_time":             "a replica's replay lag has grown past the threshold",
	"recovery_conflicts":           "queries on a standby cancelled by recovery conflicts",
	"replica_disconnected":         "a streaming standby that was present has dropped off",
	"checksum_failures":            "Postgres read a page whose checksum didn't match — likely corruption",
	"ignore_checksum_failure_on":   "ignore_checksum_failure is on — corrupt pages are returned, not caught",
	"checksums_disabled":           "data checksums are off, so this class of corruption is silent",
	"collation_version_mismatch":   "the collation library changed version under the data — text indexes may be silently out of order",
	"replica_identity_missing":     "a published table has no replica identity, so UPDATE and DELETE on it fail",
	"table_exposed_without_rls":    "anon or authenticated can reach a table that has no row level security",
	"rls_without_policy":           "row level security is on without a policy, so the application gets no rows",
	"view_bypasses_rls":            "a view open to anon or authenticated reads with its owner's rights, past the policies",
	"security_definer_search_path": "a SECURITY DEFINER function looks up names along the caller's search_path",
	"pgaudit_silent":               "pgaudit is installed but pgaudit.log selects no classes — the audit trail does not exist",
	"pgaudit_logs_parameters":      "pgaudit.log_parameter=on writes bind parameters (passwords, PII) into the server log",
	"pgaudit_double_logging":       "pgaudit and log_statement=all record every statement twice — duplicate log volume",
	"archiving_failing":            "WAL archiving is failing — the archive is falling behind or broken",
	"archiving_stalled":            "WAL archiving hasn't advanced despite WAL being generated",
	"archiving_disabled":           "archive_mode is off — no continuous WAL archive for PITR",
	"replication_slot_inactive":    "an inactive replication slot is pinning WAL from removal",
	"subscription_worker_down":     "a logical subscription's apply worker isn't running",
	"subscription_errors":          "a logical subscription keeps failing to apply or copy changes",
	"replica_behind":               "a standby is more than 1 GiB of WAL behind the primary",
	"deadlocks":                    "PostgreSQL cancelled transactions to break deadlocks since the previous run",
	"query_slowdown":               "a query's mean time regressed sharply versus the baseline",
	"pgss_entries_evicted":         "pg_stat_statements is evicting entries, biasing the top list",
	"work_mem_low":                 "queries spill sorts/hashes to temp files — work_mem too small",
	"checkpoints_forced":           "too many checkpoints forced by WAL volume — raise max_wal_size",
	"connections_growing":          "connections rose through a day and a night without falling back",
	"idle_connections_high":        "one application's idle sessions hold a large share of the connection slots",
	"connections_overprovisioned":  "max_connections far above what's used — wasted memory reservation",
	"fsync_off":                    "fsync is off — a crash can irrecoverably corrupt the database",
	"full_page_writes_off":         "full_page_writes off — a crash can leave torn pages",
	"autovacuum_off":               "autovacuum is off — bloat and wraparound will follow",
	"random_page_cost_high":        "random_page_cost tuned for spinning disks on SSD storage",
	"work_mem_overcommit":          "sorts and hashes could need more memory than the server has at the observed peak of sessions",
	"statement_timeout_unset":      "no cluster-wide statement_timeout — a runaway query can run forever",
	"io_timing_off":                "track_io_timing off, so per-query IO time is unavailable",
	"high_rollback_ratio":          "an unusually high share of transactions roll back",
	"pg_stat_statements_missing":   "pg_stat_statements isn't enabled — no query-level visibility",
	"stale_stats_window":           "the cumulative statistics window is very old — rates are near-meaningless",
}

// Summary returns the one-line catalogue description for a finding id.
func Summary(id string) string { return summaries[id] }
