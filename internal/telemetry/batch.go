// Package telemetry defines the versioned batch the continuous collector
// (`pgbot monitor run`) produces. The same document is written to the local
// history store, printed as NDJSON, and — only when an operator configures a
// destination — sent to a hosted endpoint. There is one shape so local and
// hosted analysis cannot drift.
//
// Everything in a Batch is already sanitized: query text has been through
// conn.ScrubQueryText, plans through the plan sanitizer, log records through the
// log classifier. A Batch never carries bind values, client addresses,
// connection strings or another database's statements.
package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// SchemaVersion versions the Batch document independently of model.Context.
// Additive fields keep the major version; readers ignore unknown fields and
// refuse an unknown major version.
const SchemaVersion = "1.0.0"

// Batch is one flush of the collector for one target.
type Batch struct {
	SchemaVersion string `json:"telemetry_schema_version"`
	// BatchID is globally unique and is the idempotency key: storing the same
	// BatchID twice must have no second effect.
	BatchID     string `json:"batch_id"`
	CollectorID string `json:"collector_id"`
	// Epoch identifies one uninterrupted counter history: it changes when the
	// collector process starts, the server restarts or statistics are reset.
	// Seq increases by one per batch within an epoch, so a reader can see a gap.
	Epoch  string    `json:"epoch"`
	Seq    int64     `json:"seq"`
	Target Target    `json:"target"`
	Mode   string    `json:"mode"`  // eco | balanced | live | custom
	Start  time.Time `json:"start"` // source clock, UTC, inclusive
	End    time.Time `json:"end"`   // source clock, UTC, exclusive
	SentAt time.Time `json:"sent_at"`
	// Backfill marks data replayed from the spool after an outage. It may fill
	// history but must never open or resolve an alert, or count as freshness.
	Backfill bool `json:"backfill,omitempty"`

	Coverage   Coverage          `json:"coverage"`
	Collectors []CollectorStatus `json:"collectors,omitempty"`
	Metrics    []Metric          `json:"metrics,omitempty"`
	Load       []LoadSample      `json:"load,omitempty"`
	Sessions   []SessionSample   `json:"sessions,omitempty"`
	Blocking   []BlockEdge       `json:"blocking,omitempty"`
	Queries    []QueryDelta      `json:"queries,omitempty"`
	Logs       []LogEvent        `json:"logs,omitempty"`
	Plans      []PlanRecord      `json:"plans,omitempty"`
	Host       *HostSample       `json:"host,omitempty"`
	// Snapshot is a full model.Context (`inspect --json`), present only on the
	// batches that carry a periodic inspection. Findings are computed from it by
	// the same engine everywhere.
	Snapshot json.RawMessage `json:"snapshot,omitempty"`
}

// Target is the monitored database as the collector identified it. A hosted
// receiver derives authorization from the collector's credentials, never from
// this block; it only checks that they agree.
type Target struct {
	Fingerprint string `json:"fingerprint"`
	Database    string `json:"database"`
	VersionNum  int    `json:"version_num"`
	InRecovery  bool   `json:"in_recovery,omitempty"`
	Provider    string `json:"provider,omitempty"`
}

// Coverage says how much of [Start, End) was actually observed. Averages divide
// by CoveredSeconds; a gap is never idle time.
type Coverage struct {
	WallSeconds    float64 `json:"wall_seconds"`
	CoveredSeconds float64 `json:"covered_seconds"`
	ExpectedPolls  int     `json:"expected_polls"`
	Polls          int     `json:"polls"`
	FailedPolls    int     `json:"failed_polls,omitempty"`
	MissedPolls    int     `json:"missed_polls,omitempty"`    // skipped: overload, overlap, backoff
	DroppedItems   int64   `json:"dropped_items,omitempty"`   // records discarded by a size/age budget
	DroppedBatches int64   `json:"dropped_batches,omitempty"` // whole batches discarded since the last one sent
}

// Ratio is covered/wall in 0..1.
func (c Coverage) Ratio() float64 {
	if c.WallSeconds <= 0 {
		return 0
	}
	return math.Min(1, c.CoveredSeconds/c.WallSeconds)
}

// Collector status values.
const (
	StatusOK          = "ok"
	StatusDenied      = "permission_denied"
	StatusUnsupported = "unsupported"
	StatusError       = "error"
	StatusSkipped     = "skipped"
	StatusUnreachable = "source_unreachable"
)

// CollectorStatus is the health of one collection category.
type CollectorStatus struct {
	Name   string `json:"name"` // activity | throughput | statements | relations | inspect | logs | host
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"` // redacted; no server text beyond SQLSTATE class
}

// Metric kinds.
const (
	KindGauge = "gauge" // value at At
	KindDelta = "delta" // increase over [At-IntervalSeconds, At), reset-safe
)

// Metric is one numeric observation. Names and dimension keys come from the
// allowlist in metrics.go; anything else is rejected, which is what bounds the
// series count downstream.
type Metric struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Unit            string            `json:"unit"`
	At              time.Time         `json:"at"`
	IntervalSeconds float64           `json:"interval_seconds,omitempty"`
	Value           float64           `json:"value"`
	Dims            map[string]string `json:"dims,omitempty"`
}

// LoadSample is sampled database time: Seconds of session activity represented
// by the samples in this batch for one (wait class, event, query). The category
// "none" means active with no reported wait — it is not measured CPU.
type LoadSample struct {
	WaitClass string  `json:"wait_class"` // none | IO | Lock | LWLock | WAL | Client | IPC | Other
	WaitEvent string  `json:"wait_event,omitempty"`
	QueryID   string  `json:"query_id,omitempty"` // "" = not attributable
	Seconds   float64 `json:"seconds"`
	Samples   int     `json:"samples"`
}

// SessionSample is one long-lived or blocked session worth keeping. Identity is
// (PID, BackendStart): a PID alone is reused.
type SessionSample struct {
	PID          int       `json:"pid"`
	BackendStart time.Time `json:"backend_start"`
	At           time.Time `json:"at"`
	State        string    `json:"state"`
	WaitClass    string    `json:"wait_class,omitempty"`
	WaitEvent    string    `json:"wait_event,omitempty"`
	XactSeconds  float64   `json:"xact_seconds"`
	QuerySeconds float64   `json:"query_seconds"`
	QueryID      string    `json:"query_id,omitempty"`
	QueryText    string    `json:"query_text,omitempty"` // scrubbed; the LAST statement seen, not proof it took the lock
	// BackendType is set when this is not a client: a word of PostgreSQL such as
	// "autovacuum worker", or "background worker".
	BackendType string `json:"backend_type,omitempty"`
}

// BlockEdge is one waiter→blocker edge seen at one instant.
type BlockEdge struct {
	At                  time.Time `json:"at"`
	WaiterPID           int       `json:"waiter_pid"`
	WaiterBackendStart  time.Time `json:"waiter_backend_start"`
	BlockerPID          int       `json:"blocker_pid"`
	BlockerBackendStart time.Time `json:"blocker_backend_start"`
	// ForeignBlocker: the blocker is in another database, so only its existence
	// is recorded.
	ForeignBlocker bool    `json:"foreign_blocker,omitempty"`
	WaitSeconds    float64 `json:"wait_seconds"`
	LockType       string  `json:"lock_type,omitempty"`
}

// QueryDelta is pg_stat_statements movement for one entry over the interval.
// Mean latency is TotalMS/Calls — never an average of means.
type QueryDelta struct {
	QueryID    string  `json:"query_id"`
	UserScope  string  `json:"user_scope,omitempty"` // opaque hash of userid
	TopLevel   bool    `json:"top_level"`
	Text       string  `json:"text,omitempty"` // scrubbed; sent once per epoch
	Calls      int64   `json:"calls"`
	TotalMS    float64 `json:"total_ms"`
	Rows       int64   `json:"rows"`
	SharedHit  int64   `json:"shared_blks_hit"`
	SharedRead int64   `json:"shared_blks_read"`
	TempBlocks int64   `json:"temp_blks"`
	WALBytes   int64   `json:"wal_bytes"`
	// Partial: the entry appeared, was reset or evicted inside the interval, so
	// these numbers are a floor.
	Partial bool `json:"partial,omitempty"`
}

// LogEvent is one classified, sanitized server log record. Raw text never
// leaves the process that parsed it.
type LogEvent struct {
	EventID  string    `json:"event_id"` // hash of the source position/identity: dedup key
	At       time.Time `json:"at"`
	Category string    `json:"category"` // see pglog categories; "unknown" stays unknown
	Severity string    `json:"severity"`
	SQLState string    `json:"sqlstate,omitempty"`
	PID      int       `json:"pid,omitempty"`
	QueryID  string    `json:"query_id,omitempty"`
	// Scope is "database" only when the record itself names this database.
	Scope      string             `json:"scope"` // database | cluster
	Summary    string             `json:"summary"`
	Values     map[string]float64 `json:"values,omitempty"` // duration_ms, temp_bytes, ...
	PlanID     string             `json:"plan_id,omitempty"`
	Count      int                `json:"count,omitempty"` // >1 when identical events were folded
	Redactions int                `json:"redactions,omitempty"`
}

// PlanRecord is a sanitized captured or imported plan.
type PlanRecord struct {
	PlanID        string            `json:"plan_id"`
	ObservedAt    time.Time         `json:"observed_at"`
	Source        string            `json:"source"` // auto_explain | import | branch
	Mode          string            `json:"mode"`   // estimated | executed
	QueryID       string            `json:"query_id,omitempty"`
	Linkage       string            `json:"linkage"` // query_id | ambiguous | none
	StructureHash string            `json:"structure_hash"`
	VersionNum    int               `json:"version_num,omitempty"`
	Settings      map[string]string `json:"settings,omitempty"`
	DurationMS    *float64          `json:"duration_ms,omitempty"`
	HasTiming     bool              `json:"has_timing"`
	HasBuffers    bool              `json:"has_buffers"`
	Plan          json.RawMessage   `json:"plan"` // internal/plan sanitized document
}

// HostSample is an operator-mapped host measurement. Unmapped targets have none
// — host pressure is never inferred from sessions.
type HostSample struct {
	Source          string     `json:"source"`  // linux_proc | node_exporter | cloudwatch
	Scope           string     `json:"scope"`   // host | vm | container
	Mapping         string     `json:"mapping"` // operator_asserted | provider_verified
	At              time.Time  `json:"at"`
	IntervalSeconds float64    `json:"interval_seconds"`
	CPUCount        *float64   `json:"cpu_count,omitempty"`
	CPUBusyRatio    *float64   `json:"cpu_busy_ratio,omitempty"` // excludes iowait
	CPUIOWaitRatio  *float64   `json:"cpu_iowait_ratio,omitempty"`
	MemTotalBytes   *float64   `json:"mem_total_bytes,omitempty"`
	MemAvailBytes   *float64   `json:"mem_available_bytes,omitempty"`
	SwapUsedBytes   *float64   `json:"swap_used_bytes,omitempty"`
	Disks           []HostDisk `json:"disks,omitempty"`
	Filesystems     []HostFS   `json:"filesystems,omitempty"`
	Unavailable     []string   `json:"unavailable,omitempty"` // field names with no source
}

type HostDisk struct {
	Device         string  `json:"device"` // disk0, disk1, ... stable within an epoch
	ReadBytesPerS  float64 `json:"read_bytes_per_sec"`
	WriteBytesPerS float64 `json:"write_bytes_per_sec"`
	ReadsPerS      float64 `json:"reads_per_sec"`
	WritesPerS     float64 `json:"writes_per_sec"`
}

type HostFS struct {
	Name       string  `json:"name"` // data | wal | other
	TotalBytes float64 `json:"total_bytes"`
	AvailBytes float64 `json:"available_bytes"`
}

// Limits a reader enforces before decoding or storing a batch.
const (
	MaxBatchBytes = 8 << 20
	MaxInterval   = 15 * time.Minute
	MaxItems      = 20000 // per list
	MaxTextBytes  = 8 << 10
	// MaxQueries is how many statements a collector lists, by time spent. A
	// shorter list is complete: what is not on it did not run.
	MaxQueries = 200
)

// Decode parses and validates one batch.
func Decode(b []byte) (*Batch, error) {
	if len(b) > MaxBatchBytes {
		return nil, fmt.Errorf("batch is %d bytes, limit %d", len(b), MaxBatchBytes)
	}
	var out Batch
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("batch JSON: %w", err)
	}
	return &out, out.Validate()
}

// Validate checks structure and bounds. It cannot check authorization.
func (b *Batch) Validate() error {
	if major(b.SchemaVersion) != major(SchemaVersion) {
		return fmt.Errorf("unsupported telemetry schema %q (this build reads %s.x)", b.SchemaVersion, major(SchemaVersion))
	}
	switch {
	case b.BatchID == "" || len(b.BatchID) > 64:
		return errors.New("batch_id missing or too long")
	case b.Epoch == "" || b.CollectorID == "":
		return errors.New("epoch and collector_id are required")
	case b.Target.Fingerprint == "":
		return errors.New("target.fingerprint is required")
	case b.Start.IsZero() || !b.End.After(b.Start):
		return errors.New("end must be after start")
	case b.End.Sub(b.Start) > MaxInterval:
		return fmt.Errorf("batch spans %s, limit %s", b.End.Sub(b.Start), MaxInterval)
	}
	c := b.Coverage
	if c.WallSeconds < 0 || c.CoveredSeconds < 0 || c.CoveredSeconds > c.WallSeconds+0.5 {
		return errors.New("coverage is inconsistent")
	}
	for name, n := range map[string]int{"metrics": len(b.Metrics), "load": len(b.Load), "sessions": len(b.Sessions),
		"blocking": len(b.Blocking), "queries": len(b.Queries), "logs": len(b.Logs), "plans": len(b.Plans)} {
		if n > MaxItems {
			return fmt.Errorf("%s has %d items, limit %d", name, n, MaxItems)
		}
	}
	for i, m := range b.Metrics {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("metrics[%d]: %w", i, err)
		}
	}
	for i, l := range b.Load {
		if !WaitClasses[l.WaitClass] {
			return fmt.Errorf("load[%d]: unknown wait class %q", i, l.WaitClass)
		}
		if bad(l.Seconds) || l.Seconds < 0 {
			return fmt.Errorf("load[%d]: bad seconds", i)
		}
	}
	for i, q := range b.Queries {
		if q.QueryID == "" || q.Calls < 0 || q.TotalMS < 0 || bad(q.TotalMS) {
			return fmt.Errorf("queries[%d]: invalid delta", i)
		}
		if len(q.Text) > MaxTextBytes {
			return fmt.Errorf("queries[%d]: text too long", i)
		}
	}
	return nil
}

func bad(f float64) bool { return math.IsNaN(f) || math.IsInf(f, 0) }

func major(v string) string {
	for i := range v {
		if v[i] == '.' {
			return v[:i]
		}
	}
	return v
}
