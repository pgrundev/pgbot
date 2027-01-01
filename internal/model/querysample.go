package model

import "time"

// QuerySample is a short look at the statements running now: what each one waits
// for, and who blocks whom. It is evidence for `pgbot queries --analyze`, not part
// of a Context.
type QuerySample struct {
	From, To time.Time
	Polls    int // of the activity, that worked
	Failed   int
	Waits    []QueryWaitCount
	Looks    []LockLook
}

// QueryWaitCount counts the samples of one statement in one wait class and event.
type QueryWaitCount struct {
	QueryID      int64
	Class, Event string // as CountedWait returns them
	Samples      int
}

// LockLook is the lock graph at one moment.
type LockLook struct {
	Waiters []LockWaiter
	Holders []LockHolder // everyone who blocks somebody
}

// LockWaiter is a session that waits for others.
type LockWaiter struct {
	PID       int
	QueryID   int64
	BlockedBy []int // 0 is a prepared transaction
	WaitS     float64
}

// LockHolder is a session that blocks others. Query is scrubbed, and is the last
// statement the session sent, not proof of which one took the lock.
type LockHolder struct {
	PID     int
	State   string
	XactS   float64
	Query   string
	User    string
	App     string
	OtherDB bool
}
