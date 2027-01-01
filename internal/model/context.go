// Package model defines Context — the single public contract every pgbot
// surface is built on: the terminal renderer, --json, the future MCP server,
// and the LLM layer all consume this shape. Treat it as an API. Field order is
// stable (encoding/json preserves struct order) so --json diffs cleanly.
package model

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Exactness labels tell a consumer how much to trust a section's numbers.
const (
	ExactnessSampled     = "sampled"             // rate computed from a double-sample over Window.SampleSeconds
	ExactnessCumulative  = "cumulative"          // counters since stats_reset; trend comes from the baseline store
	ExactnessScraped     = "scraped"             // a point-in-time gauge read
	ExactnessUnavailable = "unavailable"         // capability/extension absent; see Reason
	ExactnessReset       = "reset_during_sample" // a counter reset between samples; rates omitted
)

// Severity levels for Finding, highest first.
const (
	SeverityCritical = "critical"
	SeverityWarn     = "warn"
	SeverityInfo     = "info"
)

// Section is embedded in every optional section so consumers can read its
// provenance uniformly.
type Section struct {
	Exactness string `json:"exactness"`
	Reason    string `json:"reason,omitempty"`
}

// Status is the section itself, for code that treats all of them alike.
func (s Section) Status() Section { return s }

// Context is the whole picture of one database at one moment.
type Context struct {
	SchemaVersion string `json:"schema_version"`
	// Profile is "schema" for a schema-only run (--profile=schema); empty for the
	// default full run. It changes what the report is allowed to claim (D3-1).
	Profile     string         `json:"profile,omitempty"`
	CollectedAt time.Time      `json:"collected_at"`
	Fingerprint string         `json:"fingerprint"` // stable per target database (see store)
	Server      ServerInfo     `json:"server"`
	Window      Window         `json:"window"`
	Health      *Health        `json:"health,omitempty"`
	Activity    *Activity      `json:"activity,omitempty"`
	Locks       *Locks         `json:"locks,omitempty"`
	Queries     *Queries       `json:"queries,omitempty"`
	Tables      *Tables        `json:"tables,omitempty"`
	Indexes     *Indexes       `json:"indexes,omitempty"`
	WAL         *WAL           `json:"wal,omitempty"`
	IO          *IO            `json:"io,omitempty"`
	Replication *Replication   `json:"replication,omitempty"`
	Settings    *Settings      `json:"settings,omitempty"`
	Limits      *Limits        `json:"limits,omitempty"`
	Horizon     *VacuumHorizon `json:"horizon,omitempty"`   // what pins the xmin/vacuum horizon (A1)
	Sequences   *Sequences     `json:"sequences,omitempty"` // sequence exhaustion headroom (A8)
	Progress    *Progress      `json:"progress,omitempty"`  // in-flight pg_stat_progress_* operations (A11)
	Archiver    *Archiver      `json:"archiver,omitempty"`  // WAL archiving health (A15)
	Checksums   *Checksums     `json:"checksums,omitempty"` // data-checksum failures cluster-wide (A16)
	Standby     *StandbyStatus `json:"standby,omitempty"`   // standby-side recovery conflicts (A17)
	Collation   *Collation     `json:"collation,omitempty"` // collation version drift (PG15+)
	// ReplicaIdentity is published tables that can't be updated (no usable identity).
	ReplicaIdentity *ReplicaIdentity `json:"replica_identity,omitempty"`
	// Security is who can read past row level security, and functions that can be misled.
	Security *Security `json:"security,omitempty"`
	// SchemaRead says that the catalog was read, which index_invalid is computed from.
	// The catalog itself is not in this document.
	SchemaRead bool    `json:"schema_read,omitempty"`
	Deltas     *Deltas `json:"deltas,omitempty"` // vs baseline; nil on first run
	// Set (with Deltas nil) when a stats reset / restart between runs makes any
	// comparison fiction — e.g. serverless scale-to-zero. See T2.
	DeltaSuppressedReason string       `json:"delta_suppressed_reason,omitempty"`
	Events                []Event      `json:"events,omitempty"`       // what changed since the last run (T7)
	WaitProfile           *WaitProfile `json:"wait_profile,omitempty"` // where time went, from ASH sampling (T8)
	// ActivePeak and HostMemory say whether work_mem fits. Nil = not measured.
	ActivePeak *ActivePeak `json:"active_peak,omitempty"`
	HostMemory *HostMemory `json:"host_memory,omitempty"`
	Findings   []Finding   `json:"findings"`
	// HealthScore grades this inspection by its findings and by what it could see.
	HealthScore *HealthScore `json:"health_score,omitempty"`
	// Outlook is where measured trends lead: sequences, size, connections.
	Outlook *Outlook `json:"outlook,omitempty"`
	// Advice are the few strongest recommendations not already told by a finding;
	// `pgbot advise --kind all` has every one in full.
	Advice []AdviceRef `json:"advice,omitempty"`
	// QueryComparison names the two periods the query advice compared, and where
	// they came from; absent when there was nothing to compare.
	QueryComparison *ComparedPeriods `json:"query_comparison,omitempty"`
	// NotChecked names what this run could not see and what would add it.
	NotChecked []Unchecked `json:"not_checked,omitempty"`
	// ConfigWarnings are non-fatal problems in the loaded .pgbot.toml — an unknown
	// finding ID, an unknown threshold key, a malformed glob (B2-1). A typo'd rule
	// silently not applying is the exact failure suppression exists to prevent, so
	// warnings surface in --json, at the top of the report, and fail `config check`.
	ConfigWarnings []string `json:"config_warnings,omitempty"`

	// Schema is the current schema fingerprint — used to derive events and stored
	// separately; it is NOT part of the JSON contract (too large, and it can echo
	// object names repeatedly).
	Schema *SchemaFingerprint `json:"-"`
	// Baseline is the earlier run this one was compared with; never serialized.
	Baseline *Context `json:"-"`
	// Past is what earlier runs measured, for the Outlook; never serialized.
	Past *Past `json:"-"`
	// Dismissed are the advice IDs somebody set aside, from the local store.
	Dismissed map[string]bool `json:"-"`
}

// Event is a derived change in the database's schema, configuration, or
// lifecycle since the previous run. Most schema changes are only known to have
// happened SOMEWHERE in a time range (OccurredAfter..OccurredBefore) — pgbot
// never renders a precise time it merely inferred.
type Event struct {
	Kind           string     `json:"kind"` // schema.index_dropped, config.changed, server.restarted, stats.reset, ...
	Object         string     `json:"object,omitempty"`
	Before         string     `json:"before,omitempty"`
	After          string     `json:"after,omitempty"`
	OccurredAfter  *time.Time `json:"occurred_after,omitempty"`
	OccurredBefore *time.Time `json:"occurred_before,omitempty"`
	Confidence     float64    `json:"confidence"` // 1.0 for real timestamps (reset/restart), lower for inferred ranges
}

// Sources of an ActivePeak.
const (
	PeakFromSampler = "sampler"         // this inspection's activity polls, of this database
	PeakFromHistory = "monitor_history" // one reading a minute of `pgbot monitor run`, of the whole server
)

// ActivePeak is the most sessions seen active at the same time. A short look sees
// less than the day's peak.
type ActivePeak struct {
	Sessions        int     `json:"sessions"`
	ObservedSeconds float64 `json:"observed_seconds"`
	Source          string  `json:"source" jsonschema:"enum=sampler,enum=monitor_history"`
}

// HostMemory is the memory of the machine or container PostgreSQL runs in, as
// `pgbot monitor run --host` measured it. SQL cannot tell it.
type HostMemory struct {
	TotalBytes int64     `json:"total_bytes"`
	Scope      string    `json:"scope"` // host | vm | container
	MeasuredAt time.Time `json:"measured_at"`
}

// WaitProfile is the result of sampling pg_stat_activity many times over a short
// window (active-session history): where the database spent its time. It is the
// only signal that attributes TIME rather than counting events, and the only one
// that still works when the cumulative counters reset minutes ago (serverless).
// A profile is a distribution over a sample of moments — never a precise
// measurement — so it always carries its sample count, and a thin sample (<20)
// is flagged as noise rather than dressed up as percentages.
type WaitProfile struct {
	Available     bool         `json:"available"`
	Reason        string       `json:"reason,omitempty"`   // why unavailable (sampler disabled/failed)
	Samples       int          `json:"samples"`            // total active-session samples captured
	WindowSeconds float64      `json:"window_seconds"`     // wall-clock span the samples cover
	Buckets       []WaitBucket `json:"buckets,omitempty"`  // by wait class, share-descending
	ByQuery       []QueryWaits `json:"by_query,omitempty"` // per query_id attribution (PG14+)
}

// WaitSamplerDisabledReason is the Reason set when the operator turned the sampler
// off (--ash-hz 0) — the one unavailable state the report need not explain, as
// opposed to a sampler that ran and failed.
const WaitSamplerDisabledReason = "sampler disabled (--ash-hz 0)"

// Thin marks a profile too sparse to read as a percentage breakdown.
func (w *WaitProfile) Thin() bool { return w != nil && w.Samples < WaitMinSamples }

// WaitMinSamples is the floor below which shares are noise: findings do not fire
// and the render says so rather than printing a confident-looking breakdown.
const WaitMinSamples = 20

type WaitBucket struct {
	// Type is Lock, LWLock, IO, Client, BufferPin, Timeout, Extension or CPU. "CPU" is an
	// old name: it means no reported wait, not measured CPU. A wait for a block that
	// another process reads or writes is IO.
	Type   string      `json:"type" jsonschema:"description=wait class; CPU means no reported wait\\, not measured CPU"`
	Count  int         `json:"count"` // samples in this bucket
	Share  float64     `json:"share"` // Count / total, 0..1
	Events []WaitEvent `json:"events,omitempty"`
}

type WaitEvent struct {
	Event string  `json:"event"` // specific wait_event, e.g. transactionid, DataFileRead; with PostgreSQL's class in front where that is another one: IPC:BufferIo
	Count int     `json:"count"`
	Share float64 `json:"share"` // Count / total, 0..1
}

// QueryWaits attributes a share of the window's time to one normalized query.
type QueryWaits struct {
	QueryID    int64   `json:"query_id"`
	SampleText string  `json:"sample_text,omitempty"` // scrubbed prefix, best-effort from the queries collector
	Count      int     `json:"count"`
	Share      float64 `json:"share"`      // Count / total window samples, 0..1
	LockShare  float64 `json:"lock_share"` // fraction of THIS query's samples on Lock:*
	IOShare    float64 `json:"io_share"`   // fraction on IO:*
	TopType    string  `json:"top_type,omitempty"`
	TopEvent   string  `json:"top_event,omitempty"`
}

// SchemaFingerprint is the set of schema objects at one moment, hashed for
// cheap diffing.
type SchemaFingerprint struct {
	Objects []SchemaObject
}

// SchemaObject identifies one catalog object and a hash of its definition.
// Column definitions encode type/nullability/has-default only — never the
// default EXPRESSION, which can contain literal values.
type SchemaObject struct {
	Kind           string // table | column | index | constraint | extension | sequence
	Identity       string // e.g. "public.orders" or "public.orders.orders_pkey"
	Definition     string
	DefinitionHash string
	Invalid        bool // indexes only: indisvalid = false (a failed CREATE INDEX CONCURRENTLY)
	// Indexes only. Together with Invalid these decide what an invalid index
	// actually costs (issue #11): IndexReady = pg_index.indisready — false means
	// PostgreSQL ignores it for INSERT/UPDATE, i.e. it is NOT maintained on
	// writes (a build that failed before the index was populated); IndexLive =
	// pg_index.indislive — false means it is being dropped and is ignored for all
	// purposes. Bytes = pg_relation_size, populated only for invalid indexes (a
	// build that never ran is 0 bytes). Valid indexes carry IndexReady/IndexLive
	// = true and Bytes = 0.
	IndexReady bool
	IndexLive  bool
	Bytes      int64
}

// Limits holds cluster-wide saturation gauges: connection slots and the oldest
// transaction-id age (wraparound risk).
type Limits struct {
	Section
	ConnectionsUsed int   `json:"connections_used"`
	ConnectionsMax  int   `json:"connections_max"`
	MaxXIDAge       int64 `json:"max_xid_age"`            // max age(datfrozenxid) across databases; ~2.1e9 is the wraparound wall
	MaxMXIDAge      int64 `json:"max_mxid_age,omitempty"` // max mxid_age(datminmxid); multixact wraparound, same wall
	// ConnectionsUsable is what ordinary roles can actually open: max_connections
	// minus the superuser and pg_use_reserved_connections (PG16+) reservations.
	ConnectionsUsable   int `json:"connections_usable,omitempty"`
	ConnectionsReserved int `json:"connections_reserved,omitempty"`
	// ConnectionsUnclassified counts sessions whose type this role may not read;
	// they are included in ConnectionsUsed.
	ConnectionsUnclassified int `json:"connections_unclassified,omitempty"`
}

// ServerInfo is what we learned at connect time.
type ServerInfo struct {
	VersionNum    int        `json:"version_num"`
	VersionText   string     `json:"version_text"`
	Database      string     `json:"database"`
	Provider      string     `json:"provider,omitempty"`      // detected managed platform: rds/aurora/cloudsql/azure/supabase/neon/unknown
	InRecovery    bool       `json:"in_recovery,omitempty"`   // true on a physical standby (A15-0)
	ViaPooler     bool       `json:"via_pooler,omitempty"`    // connected through a transaction pooler (rates still correct)
	Instance      string     `json:"instance,omitempty"`      // cluster member inspected under --all-instances (Aurora DB instance identifier)
	InstanceRole  string     `json:"instance_role,omitempty"` // "writer" | "reader" under --all-instances
	StartedAt     *time.Time `json:"started_at,omitempty"`    // pg_postmaster_start_time()
	UptimeSeconds int64      `json:"uptime_seconds"`
	Extensions    []string   `json:"extensions"`
	Capabilities  []string   `json:"capabilities"` // human-readable flags that were satisfied
	HasPgMonitor  bool       `json:"has_pg_monitor"`
}

// Window describes the sampling interval and how old the underlying cumulative
// statistics are — the latter matters because scale-to-zero serverless Postgres
// discards in-memory stats on each wake, making cache-hit ratios, unused-index
// findings and cross-run deltas meaningless on a cold window (see T2).
type Window struct {
	SampleSeconds     float64    `json:"sample_seconds"`                // gap between the two counter samples
	StatsResetAt      *time.Time `json:"stats_reset_at,omitempty"`      // pg_stat_database.stats_reset
	PostmasterStartAt *time.Time `json:"postmaster_start_at,omitempty"` // pg_postmaster_start_time()
	WindowAgeSeconds  *int64     `json:"window_age_seconds,omitempty"`  // age of the effective stats window (since reset, else start)
	StatsWindowDays   *float64   `json:"stats_window_days,omitempty"`   // now - stats_reset, in days
}

// ColdWindowThresholdSeconds is the age below which cumulative counters haven't
// accumulated enough to trust — counter-based findings degrade below it.
const ColdWindowThresholdSeconds = 900

// ColdWindow reports whether the stats window is too young to trust counters.
func (w Window) ColdWindow() bool {
	return w.WindowAgeSeconds != nil && *w.WindowAgeSeconds < ColdWindowThresholdSeconds
}

// Health is derived from pg_stat_database — the double-sampled aggregate rates.
type Health struct {
	Section
	Connections     int      `json:"connections"`
	TPS             *float64 `json:"tps,omitempty"` // commits+rollbacks per second
	CommitsPerSec   *float64 `json:"commits_per_sec,omitempty"`
	RollbacksPerSec *float64 `json:"rollbacks_per_sec,omitempty"`
	RollbackRatio   *float64 `json:"rollback_ratio,omitempty"`       // over the sample window
	CacheHitRatio   *float64 `json:"cache_hit_ratio,omitempty"`      // 0..1 over the sample window
	CacheBlocks     *int64   `json:"cache_blocks_sampled,omitempty"` // blks_hit+blks_read within the window — the ratio's denominator
	DeadlocksPerMin *float64 `json:"deadlocks_per_min,omitempty"`
	DeadlocksTotal  *int64   `json:"deadlocks_total,omitempty"` // cumulative since window.stats_reset_at
	TempBytesPerSec *float64 `json:"temp_bytes_per_sec,omitempty"`
	TupReturnedPerS *float64 `json:"tuples_returned_per_sec,omitempty"`
	TupWrittenPerS  *float64 `json:"tuples_written_per_sec,omitempty"` // ins+upd+del
}

// CacheHitMinBlocks is the block traffic (blks_hit + blks_read, 8 KB each) a
// sample window must contain before its cache-hit ratio is a signal: 10,000
// blocks = 80 MB. Below that a few cold reads swing the ratio by tens of points
// between consecutive runs, flipping the finding, the health score and the exit
// code on noise (PR#1).
const CacheHitMinBlocks = 10_000

// CacheHitUsable reports whether the sampled cache-hit ratio rests on enough block
// traffic to be graded (see CacheHitMinBlocks). Callers that print or judge the
// ratio must check this, not just != nil. Nil-safe.
func (h *Health) CacheHitUsable() bool {
	return h != nil && h.CacheHitRatio != nil && h.CacheBlocks != nil && *h.CacheBlocks >= CacheHitMinBlocks
}

// Activity is a point-in-time read of pg_stat_activity.
type Activity struct {
	Section
	Total               int            `json:"total"`
	Active              int            `json:"active"`
	Idle                int            `json:"idle"`
	IdleInTransaction   int            `json:"idle_in_transaction"`
	Waiting             int            `json:"waiting"`
	ByState             map[string]int `json:"by_state"`
	WaitEvents          map[string]int `json:"wait_events,omitempty"` // by wait class, see CountedWait
	LongestXactSec      float64        `json:"longest_xact_sec"`
	LongestIdleXactSec  *float64       `json:"longest_idle_xact_sec,omitempty"`
	LongestActiveSec    float64        `json:"longest_active_sec"`
	Connections         []ConnGroup    `json:"connections,omitempty"`            // top contributors by app/user/state (A13)
	AutovacuumWorkers   int            `json:"autovacuum_workers,omitempty"`     // running autovacuum workers (A19)
	AutovacuumMaxAgeSec float64        `json:"autovacuum_max_age_sec,omitempty"` // longest-running autovacuum worker
}

// ConnGroup is a group of connections by application, role, and state — the
// answer to "who is using the connections" when the pool is near saturation.
type ConnGroup struct {
	AppName string `json:"app_name"`
	User    string `json:"user"`
	State   string `json:"state"`
	Count   int    `json:"count"`
}

// Locks holds current blocking chains (scrubbed query text).
type Locks struct {
	Section
	BlockedCount int           `json:"blocked_count"`
	Chains       []BlockingRow `json:"chains,omitempty"`
	// Roots are the sessions at the head of the chains: they block others and are
	// not themselves blocked, so they are where the wait ends.
	Roots []BlockingRoot `json:"roots,omitempty"`
	// Totals are the server's own counters of lock waits (pg_stat_lock, PG19+).
	// Since 1.8.0.
	Totals *LockTotals `json:"totals,omitempty"`
}

// LockTotals counts the lock waits of the whole server since StatsResetAt. That is
// a total, not a rate: it says nothing about now without a second reading. The
// server counts a wait only once the lock was granted after more than
// deadlock_timeout; shorter and canceled waits are in no counter.
type LockTotals struct {
	Section
	StatsResetAt *time.Time      `json:"stats_reset_at,omitempty"`
	ByType       []LockTypeTotal `json:"by_type,omitempty"` // every lock type the server lists, also those at 0
}

// LockTypeTotal is one row of pg_stat_lock.
type LockTypeTotal struct {
	LockType         string  `json:"lock_type"` // relation, transactionid, tuple, ...
	Waits            int64   `json:"waits"`
	WaitMS           float64 `json:"wait_ms"`
	FastpathExceeded int64   `json:"fastpath_exceeded"` // locks that did not fit the fast-path slots
}

// BlockingRoot is one session holding up others. The last statement it ran is
// deliberately not reported as the cause: the lock may come from an earlier one.
type BlockingRoot struct {
	PID         int     `json:"pid"` // 0 = a prepared transaction
	Blocks      int     `json:"blocks"`
	State       string  `json:"state,omitempty"`
	AppName     string  `json:"application_name,omitempty"`
	XactSeconds float64 `json:"xact_seconds,omitempty"`
	OtherDB     bool    `json:"other_database,omitempty"` // in another database: nothing more is recorded
}

type BlockingRow struct {
	BlockedPID   int     `json:"blocked_pid"`
	BlockingPIDs []int64 `json:"blocking_pids"`
	WaitEvent    string  `json:"wait_event,omitempty"`
	WaitSeconds  float64 `json:"wait_seconds"`
	BlockedQuery string  `json:"blocked_query"` // scrubbed
}

// Queries is the top of pg_stat_statements — cumulative since stats_reset; the
// temporal view comes from Deltas, not from the short in-process sample.
type Queries struct {
	Section
	Enabled     bool    `json:"enabled"`
	TotalExecMS float64 `json:"total_exec_ms,omitempty"` // cumulative exec time across ALL statements (prop_exec_time denominator)
	PgssDealloc int64   `json:"pgss_dealloc,omitempty"`  // pg_stat_statements evictions (PG14+); >0 means the top list is a biased sample
	PgssCount   int     `json:"pgss_count,omitempty"`    // current entry count
	PgssMax     int     `json:"pgss_max,omitempty"`      // pg_stat_statements.max
	// PgssHidden counts entries this role may not read (no pg_read_all_stats):
	// a short list then means missing privilege, not a quiet database.
	PgssHidden  int         `json:"pgss_hidden,omitempty"`
	PgssResetAt *time.Time  `json:"pgss_stats_reset_at,omitempty"` // pg_stat_statements_info.stats_reset (PG14+)
	Top         []QueryStat `json:"top,omitempty"`
}

type QueryStat struct {
	QueryID  int64    `json:"queryid"`
	Query    string   `json:"query"` // normalized DML ($1); utility statements are stored verbatim by pgss, so the collector scrubs this
	Calls    int64    `json:"calls"`
	TotalMS  float64  `json:"total_ms"`
	MeanMS   float64  `json:"mean_ms"`
	MaxMS    float64  `json:"max_ms"`
	Rows     int64    `json:"rows"`
	CacheHit *float64 `json:"cache_hit,omitempty"`
	WALBytes int64    `json:"wal_bytes"`
	// Absent in snapshots written before 1.7.0; zero is a real zero.
	SharedHit  *int64     `json:"shared_blks_hit,omitempty"`
	SharedRead *int64     `json:"shared_blks_read,omitempty"`
	TempBlocks *int64     `json:"temp_blks,omitempty"`   // read + written
	IOMS       *float64   `json:"io_ms,omitempty"`       // block I/O time; absent when track_io_timing is off
	StatsSince *time.Time `json:"stats_since,omitempty"` // when this entry began counting (PG17+)
}

// Tables is pg_stat_user_tables (cumulative counters + gauges).
type Tables struct {
	Section
	DBSizeBytes int64             `json:"db_size_bytes"`
	Top         []TableStat       `json:"top,omitempty"`         // by total size
	Partitioned []PartitionRollup `json:"partitioned,omitempty"` // leaf partitions rolled up to their root (A10)
	// Watch holds tables outside Top that rank among the worst for dead tuples or
	// transaction-id age, so a small neglected table is not missed.
	Watch []TableStat `json:"watch,omitempty"`
}

// PartitionRollup aggregates all leaf partitions of one partitioned table — so a
// parent scanned end-to-end is visible even when each partition looks harmless.
type PartitionRollup struct {
	Schema     string `json:"schema"`
	Name       string `json:"table"`
	Partitions int    `json:"partitions"`
	TotalBytes int64  `json:"total_bytes"`
	LiveTuples int64  `json:"live_tuples"`
	SeqScans   int64  `json:"seq_scans"`
	IndexScans int64  `json:"index_scans"`
}

type TableStat struct {
	Schema           string     `json:"schema"`
	Name             string     `json:"table"`
	TotalBytes       int64      `json:"total_bytes"`
	LiveTuples       int64      `json:"live_tuples"`
	DeadTuples       int64      `json:"dead_tuples"`
	DeadRatio        float64    `json:"dead_ratio"`
	SeqScans         int64      `json:"seq_scans"`
	IndexScans       int64      `json:"index_scans"`
	ModsSinceAnalyze int64      `json:"mods_since_analyze"`
	Updates          int64      `json:"updates,omitempty"`
	HotUpdates       int64      `json:"hot_updates,omitempty"`
	LastAnalyze      *time.Time `json:"last_analyze,omitempty"`
	LastAutoanalyze  *time.Time `json:"last_autoanalyze,omitempty"`
	// Per-table reloption overrides of the global analyze/vacuum knobs (nil = global).
	AnalyzeScaleOverride     *float64   `json:"analyze_scale_override,omitempty"`
	AnalyzeThresholdOverride *float64   `json:"analyze_threshold_override,omitempty"`
	AutovacuumCount          int64      `json:"autovacuum_count,omitempty"`
	AutovacuumDisabled       bool       `json:"autovacuum_disabled,omitempty"` // autovacuum_enabled=false in reloptions (A19)
	VacuumScaleOverride      *float64   `json:"vacuum_scale_override,omitempty"`
	VacuumThresholdOverride  *float64   `json:"vacuum_threshold_override,omitempty"`
	LastVacuum               *time.Time `json:"last_vacuum,omitempty"`
	LastAutovac              *time.Time `json:"last_autovacuum,omitempty"`
	Inserts                  *int64     `json:"inserts,omitempty"`
	Deletes                  *int64     `json:"deletes,omitempty"`
	RelTuples                *float64   `json:"reltuples,omitempty"` // pg_class.reltuples, the autovacuum formulas' row count; -1 = never counted
	RelPages                 *int64     `json:"relpages,omitempty"`
	RelAllFrozen             *int64     `json:"relallfrozen,omitempty"`         // PG18+
	InsertsSinceVacuum       *int64     `json:"inserts_since_vacuum,omitempty"` // PG13+
	XIDAge                   *int64     `json:"xid_age,omitempty"`              // age(relfrozenxid)
	MXIDAge                  *int64     `json:"mxid_age,omitempty"`             // mxid_age(relminmxid)
	VacuumCount              *int64     `json:"vacuum_count,omitempty"`
	// StorageOptions are the table's autovacuum_* overrides as set.
	StorageOptions map[string]string `json:"storage_options,omitempty"`
}

// Indexes is pg_stat_user_indexes.
type Indexes struct {
	Section
	Total        int              `json:"total"`   // all user indexes
	Scanned      int              `json:"scanned"` // how many (largest-first) were examined for the unused/largest lists
	Unused       []IndexStat      `json:"unused,omitempty"`
	Largest      []IndexStat      `json:"largest,omitempty"`
	Redundant    []RedundantIndex `json:"redundant,omitempty"`
	UnindexedFKs []UnindexedFK    `json:"unindexed_fks,omitempty"`
	// Catalog describes every index of the largest tables, for the index advisor.
	Catalog          []IndexDetail `json:"catalog,omitempty"`
	CatalogTruncated bool          `json:"catalog_truncated,omitempty"`
}

// UnindexedFK is a foreign key with no supporting index on the child table —
// every parent DELETE/UPDATE seq-scans the child to check references.
type UnindexedFK struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Constraint string `json:"constraint"`
	Columns    string `json:"columns"` // to read; ColumnNames has the exact names
	ChildBytes int64  `json:"child_bytes"`
	// Since 1.8.0. An index on a partitioned table cannot be built CONCURRENTLY.
	ColumnNames []string `json:"column_names,omitempty"`
	Partitioned bool     `json:"partitioned,omitempty"`
}

// RedundantIndex is an index whose columns are a leading prefix of (or identical
// to) CoveredBy on the same table — usually safe to drop.
type RedundantIndex struct {
	Schema    string `json:"schema"`
	Table     string `json:"table"`
	Name      string `json:"index"`
	CoveredBy string `json:"covered_by"`
	Bytes     int64  `json:"bytes"`
}

// IndexDetail is the full identity of one index: everything that decides
// whether another index can stand in for it.
type IndexDetail struct {
	Schema          string     `json:"schema"`
	Table           string     `json:"table"`
	Name            string     `json:"index"`
	Method          string     `json:"method"`
	Keys            []string   `json:"keys"`                 // key columns or expressions, in order
	Options         []string   `json:"options,omitempty"`    // per key: "", DESC, NULLS FIRST, ...
	Opclasses       []string   `json:"opclasses,omitempty"`  // per key, "" = the type's default
	Collations      []string   `json:"collations,omitempty"` // per key, "" = the column's own
	Include         []string   `json:"include,omitempty"`    // non-key payload columns
	Predicate       string     `json:"predicate,omitempty"`  // partial index condition (DDL)
	Expression      bool       `json:"expression,omitempty"`
	Unique          bool       `json:"unique,omitempty"`
	Primary         bool       `json:"primary,omitempty"`
	ReplicaIdentity bool       `json:"replica_identity,omitempty"`
	Constraint      string     `json:"constraint,omitempty"` // constraint that owns or depends on it
	Valid           bool       `json:"valid"`
	Scans           int64      `json:"scans"`
	LastScan        *time.Time `json:"last_scan,omitempty"` // PG16+
	Bytes           int64      `json:"bytes"`
	Definition      string     `json:"definition"` // the exact DDL, so a drop can be reversed
}

type IndexStat struct {
	Schema     string   `json:"schema"`
	Table      string   `json:"table"`
	Name       string   `json:"index"`
	Scans      int64    `json:"scans"`
	Bytes      int64    `json:"bytes"`
	Definition string   `json:"definition,omitempty"`
	Columns    []string `json:"columns,omitempty"`    // bare key columns (empty for a pure-expression index) — feeds code correlation
	Method     string   `json:"method,omitempty"`     // access method: btree, gin, gist, brin, hash, spgist
	Unique     bool     `json:"unique,omitempty"`     // enforces uniqueness
	Primary    bool     `json:"primary,omitempty"`    // the table's primary-key index
	Partial    bool     `json:"partial,omitempty"`    // has a WHERE predicate — may serve a narrow but critical path
	Expression bool     `json:"expression,omitempty"` // indexes an expression, not bare columns
}

// WAL is pg_stat_wal (PG14+), double-sampled.
type WAL struct {
	Section
	BytesPerSec   *float64 `json:"bytes_per_sec,omitempty"`
	RecordsPerSec *float64 `json:"records_per_sec,omitempty"`
	BuffersFull   int64    `json:"buffers_full"`
	DirBytes      *int64   `json:"dir_bytes,omitempty"` // pg_ls_waldir() total; nil if the call was denied (A14)
	DirFiles      int64    `json:"dir_files,omitempty"`
}

// IO summarizes pg_stat_io (PG16+) or the bgwriter/checkpointer fallback.
type IO struct {
	Section
	CheckpointsTimed   int64    `json:"checkpoints_timed"`
	CheckpointsReq     int64    `json:"checkpoints_requested"`
	BuffersWrittenPerS *float64 `json:"buffers_written_per_sec,omitempty"`
	BackendFsyncs      int64    `json:"backend_fsyncs"`
}

// Replication is pg_stat_replication (primary) / pg_stat_wal_receiver (replica).
type Replication struct {
	Section
	IsReplica      bool              `json:"is_replica"`
	Replicas       []ReplicaRow      `json:"replicas,omitempty"`
	ReceiverLagSec *float64          `json:"receiver_lag_sec,omitempty"`
	Slots          []ReplicationSlot `json:"slots,omitempty"`
	Subscriptions  []Subscription    `json:"subscriptions,omitempty"`
	// ReplayBehindBytes is received-but-not-replayed WAL on a standby. At 0 the
	// standby has applied all it was sent, and receiver_lag_sec only measures how
	// long the primary has been idle.
	ReplayBehindBytes *int64   `json:"replay_behind_bytes,omitempty"`
	ReceiverStatus    string   `json:"receiver_status,omitempty"` // pg_stat_wal_receiver.status; "none" = no receiver process
	ReceiverMsgAgeSec *float64 `json:"receiver_msg_age_sec,omitempty"`
	// Unavailable names what could not be read; it is never reported as zero.
	Unavailable []string `json:"unavailable,omitempty"`
}

// StandbyStatus holds standby-only recovery-conflict counters (queries cancelled
// because recovery needed to apply a conflicting change). Cumulative.
type StandbyStatus struct {
	Section
	ConflTablespace int64 `json:"confl_tablespace"`
	ConflLock       int64 `json:"confl_lock"`
	ConflSnapshot   int64 `json:"confl_snapshot"`
	ConflBufferpin  int64 `json:"confl_bufferpin"`
	ConflDeadlock   int64 `json:"confl_deadlock"`
}

// Total is the sum of all recovery-conflict counters.
func (s StandbyStatus) Total() int64 {
	return s.ConflTablespace + s.ConflLock + s.ConflSnapshot + s.ConflBufferpin + s.ConflDeadlock
}

// Checksums lists data-checksum failures per database (cluster-wide). Any entry
// means Postgres read a page whose checksum didn't match — likely corruption.
type Checksums struct {
	Section
	Failures []ChecksumFailure `json:"failures,omitempty"`
}

type ChecksumFailure struct {
	Database    string     `json:"database"`
	Count       int64      `json:"count"`
	LastFailure *time.Time `json:"last_failure,omitempty"`
}

// Collation lists this database's catalog objects whose recorded collation
// version no longer matches what the server's libc/ICU reports now (PG15+): the
// database default (pg_database.datcollversion) and per-collation entries
// (pg_collation.collversion). Empty = healthy.
type Collation struct {
	Section
	Mismatches []CollationMismatch `json:"mismatches,omitempty"`
}

type CollationMismatch struct {
	Kind     string `json:"kind"`     // database | collation
	Name     string `json:"name"`     // the database, or schema.collation
	Provider string `json:"provider"` // libc | icu | builtin
	Recorded string `json:"recorded_version"`
	Actual   string `json:"actual_version"` // "" when the library reports none
	// Nothing uses this collation. Negative so a row without it reads as in use.
	Unreferenced bool `json:"unreferenced,omitempty"`
}

// ReplicaIdentity lists tables published for UPDATE/DELETE whose replica identity
// can't identify a row, so those writes error. Empty = healthy.
type ReplicaIdentity struct {
	Section
	Unidentifiable []PublishedTable `json:"unidentifiable,omitempty"`
}

type PublishedTable struct {
	Schema       string `json:"schema"`
	Name         string `json:"table"`
	Identity     string `json:"identity"`     // relreplident: d | n | i | f
	Publications string `json:"publications"` // comma-separated names
}

// Security is what the roles of a web API (anon and authenticated, as Supabase and
// PostgREST setups name them) can reach past row level security, and SECURITY DEFINER
// functions without a search_path. Each list holds at most 50 rows, its total says
// how many there are.
type Security struct {
	Section
	APIRoles        []string          `json:"api_roles,omitempty"` // which of the two roles exist
	Checks          []SecurityCheck   `json:"checks,omitempty"`
	Exposed         []SecuredRelation `json:"exposed,omitempty"` // reachable tables without row level security
	ExposedTotal    int64             `json:"exposed_total,omitempty"`
	NoPolicy        []SecuredRelation `json:"no_policy,omitempty"` // row level security on, no policy
	NoPolicyTotal   int64             `json:"no_policy_total,omitempty"`
	OwnerViews      []SecuredRelation `json:"owner_views,omitempty"` // reachable views that read with their owner's rights
	OwnerViewsTotal int64             `json:"owner_views_total,omitempty"`
	Definers        []DefinerFunction `json:"definers,omitempty"`
	DefinersTotal   int64             `json:"definers_total,omitempty"`
}

// The states of a SecurityCheck. Not applicable is not a pass: there was nothing
// to judge.
const (
	CheckDone          = "checked"
	CheckNotApplicable = "not_applicable"
)

// SecurityCheck says whether one of the security findings could occur here.
type SecurityCheck struct {
	Finding string `json:"finding"`
	State   string `json:"state" jsonschema:"enum=checked,enum=not_applicable"`
	Reason  string `json:"reason,omitempty"`
}

// Checked reports whether the check for a finding ran. False when unknown.
func (s *Security) Checked(finding string) bool {
	if s == nil || s.Exactness == ExactnessUnavailable {
		return false
	}
	for _, c := range s.Checks {
		if c.Finding == finding {
			return c.State == CheckDone
		}
	}
	return false
}

// SecuredRelation is one table or view. Anon and Authenticated are what the role may
// do with it ("SELECT, INSERT"); empty is nothing, or not looked at (no_policy).
type SecuredRelation struct {
	Schema        string `json:"schema"`
	Name          string `json:"name"`
	Kind          string `json:"kind" jsonschema:"enum=table,enum=partitioned table,enum=view,enum=materialized view"`
	Forced        bool   `json:"forced,omitempty"` // the policies bind the owner too
	Anon          string `json:"anon,omitempty"`
	Authenticated string `json:"authenticated,omitempty"`
}

// AnonWrites reports whether anon may do more than read.
func (r SecuredRelation) AnonWrites() bool { return r.Anon != "" && r.Anon != "SELECT" }

// DefinerFunction is a SECURITY DEFINER function or procedure without a search_path.
type DefinerFunction struct {
	Schema        string `json:"schema"`
	Name          string `json:"name"`
	Arguments     string `json:"arguments"`      // types only
	PublicExecute bool   `json:"public_execute"` // everybody may call it
}

// Archiver is WAL archiving health from pg_stat_archiver. HasArchiveCommand is
// only whether archive_command/library is set — never the value (credentials).
type Archiver struct {
	Section
	ArchivedCount     int64      `json:"archived_count"`
	LastArchivedWAL   string     `json:"last_archived_wal,omitempty"`
	LastArchivedTime  *time.Time `json:"last_archived_time,omitempty"`
	FailedCount       int64      `json:"failed_count"`
	LastFailedWAL     string     `json:"last_failed_wal,omitempty"`
	LastFailedTime    *time.Time `json:"last_failed_time,omitempty"`
	StatsReset        *time.Time `json:"stats_reset,omitempty"`
	HasArchiveCommand bool       `json:"has_archive_command"`
}

// Progress lists in-flight maintenance operations from the pg_stat_progress_*
// views — live truth (a vacuum 60% through heap-scan), not inference.
type Progress struct {
	Section
	Operations []ProgressOp `json:"operations,omitempty"`
}

type ProgressOp struct {
	PID       int      `json:"pid"`
	Operation string   `json:"operation"` // vacuum | analyze | create_index | cluster | repack | basebackup | copy
	Relation  string   `json:"relation,omitempty"`
	Phase     string   `json:"phase,omitempty"`
	Pct       *float64 `json:"pct,omitempty"` // 0..100 where the view exposes a total
}

// Sequences reports each sequence's position within its effective bounds after
// accounting for direction and the owning column's integer range.
type Sequences struct {
	Section
	Items []SequenceUsage `json:"items,omitempty"`
	// NarrowIdentity is the structural (schema-scoped) half: int2/int4 columns
	// backed by a sequence, detectable regardless of current value (D3-0).
	NarrowIdentity []NarrowIdentityColumn `json:"narrow_identity,omitempty"`
	// NarrowIdentityRead tells an empty list from one that could not be read.
	NarrowIdentityRead bool `json:"narrow_identity_read,omitempty"`
}

// NarrowIdentityColumn is a sequence-backed column whose integer type will wrap
// well before a bigint would — int4 at 2.1B, int2 at 32767.
type NarrowIdentityColumn struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	Column string `json:"column"`
	Type   string `json:"type"` // int2 | int4
}

type SequenceUsage struct {
	Schema        string  `json:"schema"`
	Name          string  `json:"sequence"`
	LastValue     int64   `json:"last_value"`
	Ceiling       int64   `json:"ceiling"`  // effective upper bound; retained for JSON compatibility
	PctUsed       float64 `json:"pct_used"` // position in the increment direction; legacy snapshots retain their stored ratio
	OwnedBy       string  `json:"owned_by,omitempty"`
	Floor         int64   `json:"floor,omitempty"`          // effective lower bound; zero is represented by omission
	Increment     int64   `json:"increment,omitempty"`      // zero means this is a legacy snapshot without direction metadata
	Cycle         bool    `json:"cycle,omitempty"`          // safe from numeric exhaustion only when ColumnLimited is false
	ColumnLimited bool    `json:"column_limited,omitempty"` // the owning integer column narrows at least one sequence bound
}

// VacuumHorizon lists what pins the xmin horizon — the reason dead tuples aren't
// being reclaimed. Holders are ordered oldest-xmin first, at most MaxHorizonHolders.
type VacuumHorizon struct {
	Section
	Holders []HorizonHolder `json:"holders,omitempty"`
}

// MaxHorizonHolders is the LIMIT of the horizon query.
const MaxHorizonHolders = 10

// HorizonHolder is one thing holding back the vacuum horizon. Source is one of
// backend | replication_slot | standby_feedback | prepared_xact.
type HorizonHolder struct {
	Source  string  `json:"source"`
	Holder  string  `json:"holder"`          // pid / slot name / client / gid
	XminAge int64   `json:"xmin_age"`        // transactions behind the current xid
	AgeSec  float64 `json:"age_s,omitempty"` // wall-clock age where a timestamp exists (backend / prepared xact)
	Detail  string  `json:"detail,omitempty"`
}

// UserRowAge is how far a holder keeps back the rows of ordinary tables. A slot's
// catalog_xmin, all that a logical slot normally has, protects system catalogs only.
func (c *Context) UserRowAge(h HorizonHolder) int64 {
	if h.Source == "replication_slot" && c.Replication != nil {
		for _, s := range c.Replication.Slots {
			switch {
			case s.Name != h.Holder:
			case s.XminAge != nil:
				return *s.XminAge
			case s.CatalogXminAge != nil:
				return 0
			}
		}
	}
	return h.XminAge
}

// ReplicationSlot is one row of pg_replication_slots. An inactive slot holds
// back WAL removal from RetainedBytes' worth of log — the classic disk-fill.
type ReplicationSlot struct {
	Name           string     `json:"name"`
	Type           string     `json:"type"` // physical | logical
	Active         bool       `json:"active"`
	Database       string     `json:"database,omitempty"`
	RetainedBytes  int64      `json:"retained_bytes"`
	WALStatus      string     `json:"wal_status,omitempty"` // reserved|extended|unreserved|lost (PG13+)
	XminAge        *int64     `json:"xmin_age,omitempty"`
	CatalogXminAge *int64     `json:"catalog_xmin_age,omitempty"`
	SafeWALBytes   *int64     `json:"safe_wal_bytes,omitempty"`      // WAL left before the slot is at risk; absent when unlimited
	InactiveSince  *time.Time `json:"inactive_since,omitempty"`      // PG17+
	Invalidation   string     `json:"invalidation_reason,omitempty"` // PG17+
}

// Subscription is subscriber-side logical-replication health from
// pg_stat_subscription. WorkerRunning=false means changes aren't being applied.
type Subscription struct {
	Name          string  `json:"name"`
	WorkerRunning bool    `json:"worker_running"`
	LastMsgAgeSec float64 `json:"last_msg_age_sec,omitempty"`
	Enabled       *bool   `json:"enabled,omitempty"`
	ApplyErrors   *int64  `json:"apply_errors,omitempty"` // cumulative (PG15+)
	SyncErrors    *int64  `json:"sync_errors,omitempty"`  // initial copies of tables; PG19+ also of sequences
}

type ReplicaRow struct {
	ClientAddr   string   `json:"client_addr"`
	AppName      string   `json:"application_name,omitempty"`
	State        string   `json:"state"`
	SyncState    string   `json:"sync_state"`
	SyncPriority int      `json:"sync_priority,omitempty"`
	ReplayLagSec *float64 `json:"replay_lag_sec,omitempty"` // seconds of writes lost if promoted now; null on an idle primary
	WriteLagB    int64    `json:"write_lag_bytes"`
	FlushLagB    int64    `json:"flush_lag_bytes"`
	ReplayLagB   int64    `json:"replay_lag_bytes"`
	// SendLagB is WAL generated but not yet sent; total delay is SendLagB plus
	// ReplayLagB. Both are absent when this role may not read the positions.
	SendLagB    *int64   `json:"send_lag_bytes,omitempty"`
	ReplyAgeSec *float64 `json:"reply_age_sec,omitempty"`
}

// Settings is non-default pg_settings plus sizes worth surfacing.
type Settings struct {
	Section
	Overrides map[string]string `json:"overrides"`        // name -> current value where != boot_val
	Params    map[string]string `json:"params,omitempty"` // tuning-relevant params (display values), always present
}

// SafetyGuard is one machine-actionable guard against a destructive action. An
// agent about to run Action matches it directly; ID is the stable key tests and
// consumers branch on (never the Text — wording can improve without breaking a
// consumer). Kind separates a prohibition (never do this while the state holds;
// Verify is nil) from a precondition (permitted only after the Verify check passes).
type SafetyGuard struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"`   // GuardProhibition | GuardPrecondition
	Action string  `json:"action"` // one of the Action* constants below
	Text   string  `json:"text"`   // the sentence a human reads — never the source of truth for machines
	Verify *string `json:"verify"` // what clears a precondition; nil for a prohibition
}

// Safety is the structured, guaranteed carrier for a finding's destructive-action
// guards — deterministic, never model-generated, present in --json / SARIF / MCP
// and asserted by model-free tests. A non-empty BlockingCaveats IS the "this
// finding guards a destructive action" signal; there is no separate boolean.
type Safety struct {
	BlockingCaveats []SafetyGuard `json:"blocking_caveats"`
}

// Guard kinds.
const (
	GuardProhibition  = "prohibition"  // never do this while the state holds
	GuardPrecondition = "precondition" // permitted only after Verify passes
)

// Destructive-action vocabulary — the Action an agent matches a guard on. Defined
// in one place so a consumer and pgbot agree on the exact strings.
const (
	ActionDropIndex           = "DROP INDEX"
	ActionVacuumFull          = "VACUUM FULL"
	ActionReindex             = "REINDEX"
	ActionDropReplicationSlot = "DROP REPLICATION SLOT"
	ActionAlterColumnType     = "ALTER TABLE ... TYPE"
)

// AdviceRef is the one-line form of a recommendation.
type AdviceRef struct {
	ID         string  `json:"id"` // advice id, stable across runs
	Advisor    string  `json:"advisor"`
	Rule       string  `json:"rule"`
	Severity   string  `json:"severity"`
	Title      string  `json:"title"`
	Object     string  `json:"object,omitempty"`
	QueryID    string  `json:"query_id,omitempty"`
	Basis      string  `json:"basis"`
	Confidence float64 `json:"confidence"`
}

// ComparedPeriods are the two periods behind a query comparison.
type ComparedPeriods struct {
	Source   string `json:"source"` // monitor_history | inspect_runs
	Baseline Period `json:"baseline"`
	Current  Period `json:"current"`
}

// Period is a half-open UTC interval and how much of it was observed (0..1).
type Period struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Coverage *float64  `json:"coverage,omitempty"`
}

// Unchecked is one area with no evidence — which is not the same as healthy.
type Unchecked struct {
	Area    string `json:"area"`
	Missing string `json:"missing"`
	Next    string `json:"next"` // the statement or command that would add it
}

// Finding is deterministic, rule-based analysis computed in Go — never by the
// LLM. The model layer explains and prioritises Findings; it does not create them.
type Finding struct {
	ID string `json:"id"` // stable slug, e.g. "unused_indexes"
	// Object is a STABLE, human-writable identity for suppression keying (B2-0):
	// "public.issues" (relation/index), "q:<queryid>", "slot:<name>",
	// "sub:<name>", "setting:<name>", "db:<name>", or "" for cluster-scoped.
	// NEVER an ephemeral id (pid, LSN, lock address) — that would silence a
	// different session tomorrow, so PID-scoped findings are cluster-scoped.
	Object string `json:"object,omitempty"`
	// Category is the part of the health score this finding belongs to; absent for
	// an id this version does not know. Since 1.8.0.
	Category string   `json:"category,omitempty"`
	Severity string   `json:"severity"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Evidence []string `json:"evidence,omitempty"`
	// Objects is the per-Evidence-row stable object identity for an AGGREGATE
	// finding (one finding listing many objects), aligned index-for-index with
	// Evidence. It lets an object-scoped [[ignore]] rule drop just the matching
	// rows and keep the finding on the rest (B2 per-object suppression for
	// aggregates). Empty for single-object findings (their top-level Object covers
	// them) and for aggregates whose rows have no stable name (PIDs, wait events).
	Objects []string `json:"objects,omitempty"`
	// Unlisted is how many more objects there are where a long list was cut: ignoring
	// every listed one does not settle them. Since 1.8.0.
	Unlisted    int64  `json:"unlisted,omitempty"`
	Remediation string `json:"remediation,omitempty"` // the actionable "what to do", human-facing
	// Impact ranks findings against each other; Confidence says how sure we are;
	// Caveats are the load-bearing "but…" clauses that render inline, never in a
	// footnote — the ones that stop pgbot from confidently recommending an outage.
	Impact     Impact   `json:"impact"`
	Confidence float64  `json:"confidence"` // 0.0–1.0; below 0.5 renders as "possible", not an assertion
	Caveats    []string `json:"caveats,omitempty"`
	Related    []string `json:"related,omitempty"` // ids of findings that travel with this one (rendered adjacently)
	// Safety carries the DETERMINISTIC, machine-actionable guards against a
	// destructive or irreversible action (DROP INDEX, VACUUM FULL, dropping a slot,
	// a table rewrite). Unlike Caveats (free-form context a summarizing model may
	// reword away), these are guaranteed present in --json, SARIF, and the MCP
	// payloads, and asserted by model-free tests keyed on guard ID. Text rendering
	// is a view over this field, never its origin. nil when the finding guards no
	// destructive action.
	Safety *Safety `json:"safety,omitempty"`
	// Suppression state, set by a matching [[ignore]] rule (B2-2). A suppressed
	// finding is never DELETED — it stays in --json (so an agent can explain why
	// it isn't reporting it) and does not affect the exit code. A suppressed
	// CRITICAL still renders in the report (visibly marked); lesser severities
	// drop to a footer/--full section.
	Suppressed        bool   `json:"suppressed,omitempty"`
	SuppressionReason string `json:"suppression_reason,omitempty"`
	SuppressionRule   string `json:"suppression_rule,omitempty"` // which rule matched, e.g. `checksums_disabled object=*`
	// SeverityRemapped, when non-empty, is the original severity before a
	// [severity] override changed it — so the change is auditable in --json.
	SeverityRemapped string `json:"severity_remapped,omitempty"`
	// ClusterScoped marks a finding that comes from a cluster-wide source (settings,
	// replication, archiving, wraparound, cluster activity) rather than the
	// connected database. In an --all-databases run it is reported once, on the
	// first database, and omitted from the rest (B3) — this flag says so.
	ClusterScoped bool `json:"cluster_scoped,omitempty"`
	// Preexisting is set by --fail-on-new (D3-2): this finding (or all of an
	// aggregate's rows) was already present in the base report, so it is NOT a
	// regression this change introduced. Preexisting findings stay in --json (so
	// nothing is hidden) but are excluded from SARIF and the exit code, and not
	// annotated — only what the change newly introduced is acted on.
	Preexisting bool `json:"preexisting,omitempty"`
	// NewObjects are the entries of Objects that --fail-on-new did not find in the
	// base report, or found there with a lower severity. Since 1.7.0.
	NewObjects []string `json:"new_objects,omitempty"`
	// RowKeys tell apart rows that share an object: the columns of a foreign key,
	// the narrow column, the collation. They hold no sizes or counts, so a row keeps
	// its key from run to run. Aligned with Evidence. Since 1.7.0.
	RowKeys []string `json:"row_keys,omitempty"`

	// Fix is the SQL for this finding, only where it can be stated exactly. Since 1.8.0.
	Fix *Fix `json:"fix,omitempty"`

	// For the renderers of this process only.
	NewNames []string `json:"-"` // the new rows as people read them, one per NewObjects entry
	RowBytes []int64  `json:"-"` // the size behind each row of Objects, where the text adds them up
	// RowSeverities are the severities of the rows in Objects where they differ, so that
	// ignoring the worst row lowers Severity. They stay in the process.
	RowSeverities []string `json:"-"`
	AllBytes      int64    `json:"-"` // that sum, as the text has it
	NewBytes      int64    `json:"-"` // the part of it that is new against the base
}

// Fix is a statement for review. PGBot never runs it.
type Fix struct {
	SQL   string   `json:"sql"`             // one statement per line
	Risk  string   `json:"risk"`            // low | medium: what running it can break
	Notes []string `json:"notes,omitempty"` // what to know or check before running it

	Rows []string `json:"-"` // the statement for each row of Objects, "" for none
}

// Risk of a Fix.
const (
	RiskLow    = "low"    // blocks neither reads nor writes, and dropping what it made undoes it
	RiskMedium = "medium" // removes something: check the notes first
)

// NewFix joins the statements of the rows. It is nil when no row has one.
func NewFix(rows []string, risk string, notes []string) *Fix {
	var sql []string
	for _, s := range rows {
		// Two foreign keys can need the same index. A name with a line break or
		// an invisible character is left out: the statement would not read as what it is.
		if s != "" && !slices.Contains(sql, s) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }) {
			sql = append(sql, s)
		}
	}
	if len(sql) == 0 {
		return nil
	}
	return &Fix{SQL: strings.Join(sql, "\n"), Risk: risk, Notes: notes, Rows: rows}
}

// Impact is why a finding matters and how much, in ONE dimension. Two findings
// in different dimensions (43 GB of storage vs 2.1s/min of latency) are not
// commensurable, so the renderer sorts within a dimension and labels which one.
type Impact struct {
	Score     float64 `json:"score"`     // 0–100 sort key WITHIN a dimension
	Dimension string  `json:"dimension"` // latency | throughput | storage | risk | cost
	Estimate  string  `json:"estimate"`  // magnitude, e.g. "≈43 GB", "≈2.1s/min of query time"
	Basis     string  `json:"basis"`     // how it was derived — must be human-checkable
}

// Impact dimensions.
const (
	DimLatency    = "latency"
	DimThroughput = "throughput"
	DimStorage    = "storage"
	DimRisk       = "risk" // time-to-incident; pinned to the top of the report
	DimCost       = "cost"
)

// Deltas is the temporal differentiator: what changed vs the baseline store.
type Deltas struct {
	Against       time.Time  `json:"against"` // timestamp of the baseline compared to
	YesterdayHour *time.Time `json:"yesterday_hour,omitempty"`
	Changes       []Delta    `json:"changes"`
}

type Delta struct {
	ID            string     `json:"id"`      // e.g. "query.mean_ms", "table.seq_scans"
	Subject       string     `json:"subject"` // object name / queryid
	Severity      string     `json:"severity"`
	Before        float64    `json:"before"`
	After         float64    `json:"after"`
	PctChange     *float64   `json:"pct_change,omitempty"` // nil when Before == 0 (new)
	FirstObserved *time.Time `json:"first_observed,omitempty"`
	Note          string     `json:"note,omitempty"`
}

var rePlaceholder = regexp.MustCompile(`^\[(?:role|application|address|transaction) \d+\]$`)

// IsPlaceholder reports whether a name was replaced before the document left the
// machine it was made on (see internal/mask). It means nothing outside this
// document, so advice must say how to find the real name instead of using it.
func IsPlaceholder(name string) bool { return rePlaceholder.MatchString(name) }
