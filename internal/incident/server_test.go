package incident

import (
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// labelled is gauge or delta for a metric with one dimension.
func labelled(name, dim, value string, v float64) change {
	return func(b *telemetry.Batch) {
		m := telemetry.Metric{Name: name, Kind: telemetry.Metrics[name].Kind, Unit: telemetry.Metrics[name].Unit, At: b.End.Add(-time.Second), Value: v, Dims: map[string]string{dim: value}}
		if err := m.Validate(); err != nil {
			panic(err)
		}
		b.Metrics = append(b.Metrics, m)
	}
}

func disk(fs string, used float64) change {
	return func(b *telemetry.Batch) {
		labelled("host_fs_total", "fs", fs, 100<<30)(b)
		labelled("host_fs_available", "fs", fs, (1-used)*(100<<30))(b)
	}
}

func TestDiskFillsUp(t *testing.T) {
	s := play(t)
	s.times(3, disk("data", 0.85), disk("wal", 0.40))
	s.expect("room left", "")
	s.send(disk("data", 0.92), disk("wal", 0.40))
	s.expect("nearly full", "opened low_disk_space")
	if in := s.incident(DiskSpace); in.Key != "data" || in.Severity != "warn" || in.Title != "Data disk nearly full" {
		t.Errorf("%+v", in)
	}
	s.send(disk("data", 1), disk("wal", 0.96))
	s.expect("full, and the other one too", "escalated low_disk_space, opened low_disk_space")
	s.times(5)
	s.send(labelled("host_fs_available", "fs", "data", 90<<30)) // of an unknown total
	s.expect("no host metrics is not an empty disk", "")
	s.times(3, disk("data", 0.88), disk("wal", 0.96))
	s.expect("between the limits", "")
	s.send(disk("data", 0.60), disk("wal", 0.96))
	s.expect("cleaned up", "resolved low_disk_space recovered")
	s.times(3, disk("other", 1))
	s.expect("a disk nobody described", "")
}

func TestArchivingFails(t *testing.T) {
	failed := func(n float64) change { return gauge("pg_archive_failures", n) }
	s := play(t)
	s.send(failed(3))
	s.send(failed(0))
	s.expect("one blip", "")
	s.times(30, failed(3))
	s.send() // not measured
	s.send(failed(0))
	s.times(5, failed(3))
	s.expect("reported once", "opened wal_archiving_failed")
	if in := s.incident(ArchiveFailures); in.Severity != "critical" {
		t.Errorf("%+v", in)
	}
	s.times(20)
	s.expect("nothing measured is not repaired", "")
	s.times(10, failed(0))
	s.expect("no failure for ten minutes", "resolved wal_archiving_failed recovered")

	s = play(t)
	s.times(5, failed(3), func(b *telemetry.Batch) { b.Target.Provider = "rds" })
	s.expect("the provider archives in its own way", "")
}

func TestInactiveSlotKeepsWAL(t *testing.T) {
	slot := func(kept float64) change {
		return func(b *telemetry.Batch) {
			gauge("pg_replicas", 0)(b)
			labelled("pg_slot_retained_wal", "active", "true", 90<<30)(b)
			labelled("pg_slot_retained_wal", "active", "false", kept)(b)
		}
	}
	s := play(t)
	s.times(5, slot(100<<20))
	s.expect("an active slot far behind is the lag of its consumer", "")
	s.times(3, slot(findings.SlotRetainWarnBytes))
	s.send(slot(findings.SlotRetainCritBytes))
	s.expect("kept", "opened slot_retains_wal, escalated slot_retains_wal")
	s.times(5)
	s.expect("not measured", "")
	s.send(gauge("pg_replicas", 0))
	s.expect("the last slot was dropped", "resolved slot_retains_wal recovered")
}

func TestReplicaDisconnects(t *testing.T) {
	n := func(v float64) change { return gauge("pg_replicas", v) }
	s := play(t)
	s.times(120, n(0))
	s.expect("a server that never had a replica misses none", "")
	s.times(30, n(1))
	s.times(20, n(0))
	s.expect("a replica tried out for half an hour", "")
	s.times(61, n(2))
	s.times(3, n(1))
	s.send(n(2))
	s.expect("a restart", "")
	s.times(20, n(1))
	s.expect("one of two is gone", "opened replica_disconnected")
	if x := s.last.Transitions[0]; x.ObservedText != "1 replica fewer than usual" || x.Evidence["usual_replicas"] != 2.0 {
		t.Errorf("%+v", x)
	}
	s.times(30)
	s.expect("not measured", "")
	s.send(n(2))
	s.expect("back", "resolved replica_disconnected recovered")

	s.length = 15 * time.Minute
	s.times(110, n(1))
	if got := s.incident(ReplicaGone); got.Active {
		t.Errorf("%+v", got)
	}
	s.expect("removed on purpose", "recurred replica_disconnected, resolved replica_disconnected became_usual")
	s.times(5, n(0))
	s.expect("the last one goes too", "recurred replica_disconnected")
}
