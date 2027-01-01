package telemetry

import (
	"fmt"
	"sort"
)

// WaitClasses are the only load categories. "none" is active with no reported
// wait; it is deliberately not called CPU.
var WaitClasses = map[string]bool{
	"none": true, "IO": true, "Lock": true, "LWLock": true, "WAL": true,
	"Client": true, "IPC": true, "Other": true,
}

// MetricDef is one allowlisted metric.
type MetricDef struct {
	Unit string
	Kind string
	// Dims maps each permitted dimension to its permitted values; a nil value
	// set means "bounded elsewhere" and is only used for diskN/fs names.
	Dims map[string][]string
}

func gauge(unit string) MetricDef { return MetricDef{Unit: unit, Kind: KindGauge} }
func delta(unit string) MetricDef { return MetricDef{Unit: unit, Kind: KindDelta} }

// Metrics is the complete metric catalog. Adding a name here is the only way to
// add a time series: raw SQL, PIDs, hostnames, users and query ids can never
// become labels.
var Metrics = map[string]MetricDef{
	"pg_up":                          gauge("bool"),
	"pg_sessions":                    {Unit: "sessions", Kind: KindGauge, Dims: map[string][]string{"state": SessionStates}},
	"pg_sessions_waiting":            gauge("sessions"),
	"pg_connections_used":            gauge("connections"),
	"pg_connections_max":             gauge("connections"),
	"pg_connections_usable":          gauge("connections"), // max minus the slots reserved for superusers and pg_use_reserved_connections
	"pg_blocked_sessions":            gauge("sessions"),
	"pg_longest_transaction":         gauge("seconds"),
	"pg_longest_idle_in_transaction": gauge("seconds"),
	"pg_load":                        {Unit: "seconds", Kind: KindDelta, Dims: map[string][]string{"wait_class": waitClassList()}},
	"pg_covered":                     delta("seconds"),
	"pg_commits":                     delta("transactions"),
	"pg_rollbacks":                   delta("transactions"),
	"pg_blocks_hit":                  delta("blocks"),
	"pg_blocks_read":                 delta("blocks"),
	"pg_temp_bytes":                  delta("bytes"),
	"pg_temp_files":                  delta("files"),
	"pg_deadlocks":                   delta("deadlocks"),
	"pg_wal_bytes":                   delta("bytes"),
	"pg_checkpoints":                 {Unit: "checkpoints", Kind: KindDelta, Dims: map[string][]string{"type": {"timed", "requested"}}},
	"pg_statement_calls":             delta("calls"),
	"pg_statement_time":              delta("milliseconds"),
	"pg_replication_lag":             gauge("bytes"),
	"pg_replicas":                    gauge("replicas"),
	"pg_slot_retained_wal":           {Unit: "bytes", Kind: KindGauge, Dims: map[string][]string{"active": {"true", "false"}}},
	"pg_archive_failures":            delta("failures"),
	"pg_database_size":               gauge("bytes"),
	"pg_dead_tuples":                 gauge("tuples"),
	"pg_live_tuples":                 gauge("tuples"),
	"pg_xid_age":                     gauge("transactions"),
	"pg_mxid_age":                    gauge("multixacts"),
	"host_cpu_busy":                  gauge("ratio"),
	"host_cpu_iowait":                gauge("ratio"),
	"host_memory_total":              gauge("bytes"),
	"host_memory_available":          gauge("bytes"),
	"host_swap_used":                 gauge("bytes"),
	"host_disk_read":                 {Unit: "bytes_per_second", Kind: KindGauge, Dims: map[string][]string{"device": nil}},
	"host_disk_write":                {Unit: "bytes_per_second", Kind: KindGauge, Dims: map[string][]string{"device": nil}},
	"host_disk_read_ops":             {Unit: "operations_per_second", Kind: KindGauge, Dims: map[string][]string{"device": nil}},
	"host_disk_write_ops":            {Unit: "operations_per_second", Kind: KindGauge, Dims: map[string][]string{"device": nil}},
	"host_fs_total":                  {Unit: "bytes", Kind: KindGauge, Dims: map[string][]string{"fs": {"data", "wal", "other"}}},
	"host_fs_available":              {Unit: "bytes", Kind: KindGauge, Dims: map[string][]string{"fs": {"data", "wal", "other"}}},
	"collector_sql_time":             delta("milliseconds"),
	"collector_polls":                {Unit: "polls", Kind: KindDelta, Dims: map[string][]string{"result": {"ok", "failed", "missed"}}},
}

// SessionStates are the pg_stat_activity states kept as a dimension.
var SessionStates = []string{"active", "idle", "idle_in_transaction", "idle_in_transaction_aborted", "other"}

// MaxDevices bounds the device dimension: disk0..disk15.
const MaxDevices = 16

func waitClassList() []string {
	out := make([]string, 0, len(WaitClasses))
	for k := range WaitClasses {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Validate rejects anything not in the catalog.
func (m Metric) Validate() error {
	def, ok := Metrics[m.Name]
	switch {
	case !ok:
		return fmt.Errorf("unknown metric %q", m.Name)
	case m.Unit != def.Unit || m.Kind != def.Kind:
		return fmt.Errorf("%s: want %s in %s", m.Name, def.Kind, def.Unit)
	case bad(m.Value):
		return fmt.Errorf("%s: value is not finite", m.Name)
	case m.At.IsZero():
		return fmt.Errorf("%s: no timestamp", m.Name)
	case def.Kind == KindDelta && (m.Value < 0 || m.IntervalSeconds <= 0):
		return fmt.Errorf("%s: a delta needs a non-negative value and an interval", m.Name)
	case len(m.Dims) != len(def.Dims):
		return fmt.Errorf("%s: wrong dimensions", m.Name)
	}
	for k, allowed := range def.Dims {
		v, ok := m.Dims[k]
		if !ok || !allowedDim(k, v, allowed) {
			return fmt.Errorf("%s: dimension %s=%q not allowed", m.Name, k, v)
		}
	}
	return nil
}

func allowedDim(key, v string, allowed []string) bool {
	if key == "device" {
		var n int
		if _, err := fmt.Sscanf(v, "disk%d", &n); err != nil {
			return false
		}
		return n >= 0 && n < MaxDevices && v == fmt.Sprintf("disk%d", n)
	}
	for _, a := range allowed {
		if a == v {
			return true
		}
	}
	return false
}
