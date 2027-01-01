package findings

import "github.com/pgrundev/pgbot/internal/model"

// Limits of conditions that are judged twice: by a finding, from one inspection,
// and by an incident (internal/incident), from continuous samples. Both read them
// here. Where the two differ on purpose, both values stand together with the reason.
const (
	// Connections, as a share of the slots open to ordinary roles. Pools are often
	// sized to 80% of the slots and then stay there, so 0.80 would warn for ever.
	ConnSaturationWarn = 0.85
	ConnSaturationCrit = 0.95

	// Buffer cache hits. A "read" may still come from the operating system's cache,
	// so healthy servers do sit below 0.95.
	CacheHitWarn = 0.90

	// A transaction open for longer than this holds back vacuum. No critical level:
	// a nightly dump runs for hours. txid_wraparound and vacuum_horizon_blocked say
	// when an old transaction does harm.
	LongXactWarnSec = 300

	// Idle in transaction. The finding describes the moment somebody looked, so it
	// warns early; an incident calls somebody, so it waits until the session is
	// clearly forgotten.
	IdleInTxnWarnSec     = 60
	IdleInTxnIncidentSec = 300

	// The longest wait for a lock; see BlockingSeverity.
	BlockedWarnSec = 30
	BlockedCritSec = 300

	// Age of the oldest unfrozen transaction or multixact id; writes stop at 2.1
	// billion. At 1.6 billion PostgreSQL itself declares an emergency
	// (vacuum_failsafe_age), so an age above it means that vacuum is losing.
	XIDAgeWarn = 1_000_000_000
	XIDAgeCrit = 1_600_000_000

	// WAL a standby has not replayed. One bulk load puts any standby 256 MB behind
	// for some seconds, so a single look needs more. Staying that far behind for
	// minutes does not need it, and by 1 GiB (the default max_wal_size) a standby
	// without a slot may already have lost the WAL it needs.
	ReplicaBehindWarnBytes     = 1 << 30
	ReplicaBehindIncidentBytes = 256 << 20

	// WAL kept for a replication slot nobody reads. A consumer that reconnects leaves
	// some behind, so little of it is no news; at 8 GiB it is a serious part of many
	// data disks, and it only grows.
	SlotRetainWarnBytes = 512 << 20
	SlotRetainCritBytes = 8 << 30

	// Temporary files. work_mem_low is advice, worth giving at 1 MiB/s. Reports sort
	// on disk all day at that rate, so an incident needs ten times as much.
	TempSpillWarnBytesPerSec     = 1 << 20
	TempSpillIncidentBytesPerSec = 10 << 20

	// Time per call against the query's own past.
	QuerySlowdownFactor = 2.0
)

// BlockingSeverity grades lock waits by the longest one. Short waits are how
// locks work; after half a minute people notice, after five an application has
// usually run out of connections. When the wait is not known (0: the role may not
// see the waiting session) it is a warning, because neither claim can be made.
func BlockingSeverity(longestWaitSec float64) string {
	switch {
	case longestWaitSec >= BlockedCritSec:
		return model.SeverityCritical
	case longestWaitSec >= BlockedWarnSec || longestWaitSec <= 0:
		return model.SeverityWarn
	}
	return model.SeverityInfo
}
