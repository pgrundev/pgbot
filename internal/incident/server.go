package incident

import (
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

const (
	replicaKey = "replicas"
	// risingKey holds a larger number of replicas that has not lasted long enough yet.
	risingKey = "replicas_rising"
	// replicaSeconds a number of replicas must hold to be the usual one, so that a
	// replica tried out for some minutes is not missed afterwards.
	replicaSeconds = 3600
)

// disks reads how full the two file systems are that stop PostgreSQL. "other" file
// systems are left out: nothing says what they are for.
func disks(b *telemetry.Batch) (out []reading) {
	for _, x := range [][2]string{{"data", "Data disk nearly full"}, {"wal", "WAL disk nearly full"}} {
		fs, title := x[0], x[1]
		total, okT := metric(b, "host_fs_total", "fs", fs)
		free, okF := metric(b, "host_fs_available", "fs", fs)
		if !okT || !okF || total.last <= 0 {
			continue
		}
		used := func(free float64) float64 { return min(1, max(0, 1-free/total.last)) }
		r := one(DiskSpace, fs, used(free.min), map[string]any{"file_system": fs, "total_bytes": total.last, "available_bytes": free.min})
		r.low, r.title = used(free.max), title
		out = append(out, r)
	}
	return out
}

// archiving reads the failed attempts of the batch. An inspection knows more: that
// nothing was archived since the last failure. That counts also where the metric is
// missing or shows no attempt, because one that hangs may take minutes to fail.
func (s *step) archiving(b *telemetry.Batch) []reading {
	if findings.ManagedProvider(b.Target.Provider) {
		return nil // as for the finding: its backups do not go through archive_command
	}
	failed, ok := metric(b, "pg_archive_failures")
	if s.seen != nil {
		found, critical := s.found(archivingFailing)
		switch a := s.seen.c.Archiver; {
		case critical && a != nil && a.HasArchiveCommand:
			n, ev := failed.sum, map[string]any{"failed_since_statistics_reset": a.FailedCount}
			if ok {
				ev["failed_attempts"] = failed.sum
			}
			if n < 1 {
				n = float64(max(1, a.FailedCount))
			}
			r := one(ArchiveFailures, "", n, ev)
			r.certain = true
			return []reading{r}
		case !ok && !found && s.seen.read(archivingFailing, nil):
			r := one(ArchiveFailures, "", 0, nil)
			r.certain = true
			return []reading{r}
		}
	}
	if !ok {
		return nil
	}
	return []reading{one(ArchiveFailures, "", failed.sum, map[string]any{"failed_attempts": failed.sum, "seconds": failed.seconds})}
}

// slots reads the metric of inactive slots. The collector leaves it out on a server
// without slots; pg_replicas comes from the same query and shows that it ran.
func slots(b *telemetry.Batch) []reading {
	kept, ok := metric(b, "pg_slot_retained_wal", "active", "false")
	if !ok {
		if _, ran := metric(b, "pg_replicas"); !ran {
			return nil
		}
	}
	r := one(SlotWAL, "", kept.max, map[string]any{"retained_bytes": kept.last})
	r.low = kept.min
	return []reading{r}
}

// replicas compares the connected replicas with the number that is usual. A larger
// number becomes usual once it held for replicaSeconds, a smaller one after a day in
// which the incident was open, so a replica removed on purpose does not alarm for ever.
func (s *step) replicas(b *telemetry.Batch) []reading {
	now, ok := metric(b, "pg_replicas")
	if !ok {
		return nil
	}
	usual, known := 0.0, false
	if x := s.baselines[replicaKey]; x != nil {
		usual, known = x.Calls, true
		x.At = &s.at
	}
	switch x := s.baselines[risingKey]; {
	case now.min > usual:
		if x == nil || x.Calls == 0 {
			x = &Baseline{Key: risingKey, Calls: now.min}
		}
		x.Calls, x.Seconds, x.At = min(x.Calls, now.min), x.Seconds+s.seconds, &s.at
		s.baselines[risingKey] = x
		if x.Seconds >= replicaSeconds {
			usual, known = x.Calls, true
			s.baselines[replicaKey] = &Baseline{Key: replicaKey, Calls: usual, At: &s.at}
			s.baselines[risingKey] = &Baseline{Key: risingKey, At: &s.at}
		}
	case x != nil: // emptied, not deleted: a caller may keep rows it is not given back
		s.baselines[risingKey] = &Baseline{Key: risingKey, At: &s.at}
	}
	r := reading{id: id{ReplicaGone, ""}, low: max(0, usual-now.max), high: max(0, usual-now.min),
		evidence: map[string]any{"replicas": now.last, "usual_replicas": usual}, sample: &Baseline{Key: replicaKey, Calls: now.last, At: &s.at}}
	if !known {
		if s.active(r.id) == nil {
			return nil
		}
		r.low, r.high = 0, 1 // what was usual is forgotten: undecided until the day is over
	}
	return []reading{r}
}
