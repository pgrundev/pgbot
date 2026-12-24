// Package waitevent explains in a sentence what a session waits for and what to look
// at next. It knows the common wait events by name and the others by their type. It
// judges nothing: how much waiting is too much depends on the load.
package waitevent

import (
	"cmp"
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

// Version of the documents.
const Version = "1.0.0"

// MaxEvents bounds a request.
const MaxEvents = 1000

// How an explanation was found.
const (
	ByEvent = "event"
	ByType  = "type"
	Unknown = "unknown" // a name of a newer PostgreSQL or of an extension
)

// Event is a wait as pg_stat_activity names it. An empty type is an active session
// without one.
type Event struct {
	Type  string `json:"type"`
	Event string `json:"event,omitempty"`
}

// Request asks for the explanation of some events. Without any it lists all.
type Request struct {
	Events []Event `json:"events,omitempty"`
}

// Explanation is what is known of one event.
type Explanation struct {
	Event
	Class    string `json:"class"`   // the class pgbot counts it in
	Matched  string `json:"matched"` // event | type | unknown
	Meaning  string `json:"meaning"`
	NextStep string `json:"next_step,omitempty"`
	// Idle: the session waits for work. That is no load.
	Idle bool `json:"idle,omitempty"`
}

// Result has one explanation for each event asked for, in the same order.
type Result struct {
	Events []Explanation `json:"events"`
}

type text struct{ meaning, next string }

const (
	slowReads   = "Find the statements that read the most blocks and look at their plans: an index, or fewer rows, saves reads. If the plans are good, compare shared_buffers and the storage with the size of the data in use."
	spills      = "Find the statement that writes temporary files and look at its plan. Sort or join fewer rows, or raise work_mem for that statement only."
	commits     = "Every commit waits for this. Group small transactions, and measure how long the storage takes to sync. synchronous_commit = off is faster but can lose the last commits in a crash."
	walVolume   = "Find what writes the most WAL: many small commits, unused indexes that are kept up to date, or full page writes after frequent checkpoints."
	blocker     = "Find the session that holds the lock and what it is doing. If it is idle in a transaction, the application forgot to commit or roll back."
	manyLocks   = "Usual causes are many partitions or indexes for each statement and many sessions at once. Prune partitions while planning, use prepared statements, and run fewer sessions at once with a pooler."
	hotBlock    = "Many sessions need the same block at once. Look for a row or an index page that everybody changes, such as a counter or the end of an index on a growing key, and run fewer sessions at once."
	parallel    = "This is normal while a parallel statement runs. If it lasts, look at the plan: the workers may have uneven work, or fewer of them were started than planned."
	subtrans    = "Look for savepoints or exception blocks in loops together with a long transaction: over 64 subtransactions in one transaction make every snapshot slower."
	multixact   = "Many sessions lock the same rows in shared mode, often through foreign keys to a few parent rows. Shorten those transactions, and check that vacuum keeps up."
	replication = "Look at the standby and at the network to it."
	uring       = "The time is spent on storage. "
)

// types explain what no entry of events does. The key is the type in PostgreSQL's
// spelling.
var types = map[string]text{
	"":               {"The session was active and reported no wait. It may be using the CPU or waiting for one: PostgreSQL does not say.", "Find the statements with the most time without a wait. More such sessions than the server has CPUs suggests that CPU is short; only the operating system can confirm it."},
	"IO":             {"The session waits for storage.", "Find the statements behind it and look at how many blocks they read and write."},
	"Lock":           {"The session waits for a lock that another session holds.", blocker},
	"LWLock":         {"The session waits for a short internal lock on shared memory.", "One of these now and then is normal. If the same one leads for long, too many sessions do the same work at once."},
	"IPC":            {"The session waits for another process of the server.", "Find out which process: a parallel worker, a standby or a background worker."},
	"Client":         {"The server waits for the program at the other end of the connection.", "Look at the application and the network, not at the database."},
	"Timeout":        {"The process sleeps for a set time.", "Usually nothing: the pause is intended."},
	"BufferPin":      {"The session waits until nobody else looks at a block in memory.", "Look for a cursor or a long statement that stays on the same block."},
	"Buffer":         {"The session waits for a block in memory that another session uses.", hotBlock},
	"Extension":      {"The session waits in the code of an extension.", "Read what the extension documents about this event."},
	"Activity":       {"A process of the server waits for work.", ""},
	"InjectionPoint": {"The session waits at a point that a test of PostgreSQL set.", "This does not belong on a server in use."},
}

// events are keyed by type:event in lower case, without underscores: PostgreSQL 17
// changed the spelling of many (WALSync became WalSync).
var events = map[string]text{
	"io:datafileread":          {"The session reads a block of a table or an index that is not in shared_buffers. It can come from the cache of the operating system or from storage.", slowReads},
	"io:datafileprefetch":      {"The session asks for blocks of a table ahead of time.", slowReads},
	"io:datafilewrite":         {"The session writes changed blocks itself, because it needs their place in memory.", "Background writing does not keep up. Look at shared_buffers, the bgwriter settings and the checkpoint interval."},
	"io:datafileextend":        {"A table or an index grows by new blocks.", "This is normal during bulk loads. Otherwise look for tables that grow because vacuum cannot reuse their space."},
	"io:datafilesync":          {"Changed blocks are forced to storage, usually by a checkpoint.", "Look at how often checkpoints run and how long their sync takes. A larger max_wal_size spreads them out."},
	"io:datafileimmediatesync": {"A new or rewritten table is forced to storage at once.", "It belongs to a rewrite or an index build. Run those when the server has little to do."},
	"io:buffileread":           {"The session reads back a temporary file, because a sort or a hash did not fit into work_mem.", spills},
	"io:buffilewrite":          {"The session writes a temporary file, because a sort or a hash did not fit into work_mem.", spills},
	"io:walsync":               {"The session waits until WAL is safely on storage.", commits},
	"io:walwrite":              {"The session writes WAL to its file.", walVolume},
	"io:walinitwrite":          {"A new WAL file is filled before its first use.", "WAL files are not reused often enough. Raise min_wal_size if this comes in bursts."},
	"io:walinitsync":           {"A new WAL file is forced to storage before its first use.", "WAL files are not reused often enough. Raise min_wal_size if this comes in bursts."},
	"io:walread":               {"A process reads WAL back, for a standby, a logical slot or a recovery.", "Look for a replication slot or a standby that is behind."},
	"io:aioiocompletion":       {"The session waits for a read or write that another process carries out.", uring + slowReads},
	"io:aioiouringexecution":   {"The session waits for a read or write it gave to the kernel.", uring + slowReads},

	"ipc:bufferio":             {"The session needs a block that another session is reading or writing at this moment.", "This is storage time, seen by several sessions at once. " + slowReads},
	"ipc:executegather":        {"A parallel statement waits for rows of its workers.", parallel},
	"ipc:parallelfinish":       {"A parallel statement waits for its workers to end.", parallel},
	"ipc:messagequeuesend":     {"A parallel worker waits until the leader takes its rows.", "The leader is the slow part. Look at the plan: rows should be filtered or added up in the workers, not above them."},
	"ipc:messagequeuereceive":  {"A process waits for a message of a parallel worker or of replication.", parallel},
	"ipc:bgworkerstartup":      {"A session waits for a background worker to start.", "If it is common, short statements run in parallel. Raise parallel_setup_cost."},
	"ipc:bgworkershutdown":     {"A session waits for a background worker to end.", parallel},
	"ipc:syncrep":              {"A commit waits for a synchronous standby to confirm it.", replication + " Every commit is as slow as that way there and back."},
	"ipc:procarraygroupupdate": {"Many transactions end at the same moment and do so together.", "Run fewer sessions at once with a pooler, and group small transactions."},
	"ipc:xactgroupupdate":      {"Many transactions record their commit at the same moment and do so together.", "Run fewer sessions at once with a pooler, and group small transactions."},
	"ipc:checkpointdone":       {"A session waits for a checkpoint to end.", "Something asked for one: a backup, CREATE DATABASE or a CHECKPOINT command."},
	"ipc:safesnapshot":         {"A deferrable read only transaction waits for a moment without conflicts.", "This is what DEFERRABLE asks for. Long serializable transactions make it longer."},

	"lock:relation":         {"The session waits for a lock on a table or an index.", "Usually a schema change, LOCK TABLE or a vacuum that truncates. " + blocker + " Set lock_timeout for schema changes: everybody who comes later queues behind them."},
	"lock:transactionid":    {"The session wants to change a row that another open transaction has changed.", blocker},
	"lock:tuple":            {"The session queues for a row, behind others that wait for the same row.", "Several sessions want one row. " + blocker + " If it returns, spread the updates of that row."},
	"lock:virtualxid":       {"The session waits for other transactions to end, as CREATE INDEX CONCURRENTLY does.", "Find the oldest open transaction."},
	"lock:advisory":         {"The session waits for a lock that the application defined.", "Find who holds it, and look at the application's use of pg_advisory_lock."},
	"lock:extend":           {"Several sessions want to add blocks to the same table.", "This comes from many inserts into one table at once. Load in larger batches from fewer sessions, or partition the table."},
	"lock:page":             {"The session waits for a page of an index, usually GIN.", "Look at concurrent writes to a GIN index."},
	"lock:object":           {"The session waits for a lock on something other than a table, such as a schema, a function or a database.", blocker},
	"lock:frozenid":         {"A vacuum waits for another one to record the age of the database.", "Look for several vacuums that end together, often on many small tables."},
	"lock:spectoken":        {"INSERT ... ON CONFLICT waits for another insert of the same key.", "Several sessions insert the same key at once. Let one of them do it."},
	"lock:applytransaction": {"A worker of a subscription waits for a transaction that another worker applies.", "Look at large transactions on the publisher."},

	"lwlock:walwrite":             {"The session waits while another one writes WAL to storage.", commits},
	"lwlock:walinsert":            {"The session waits for room to put WAL into memory.", walVolume},
	"lwlock:walbufmapping":        {"The session waits for a page in the WAL buffers to be replaced.", "Raise wal_buffers if it is small. " + walVolume},
	"lwlock:buffercontent":        {"The session waits for a block in memory that another session reads or changes.", hotBlock},
	"lwlock:buffermapping":        {"The session waits while the list of blocks in memory changes.", "Many sessions bring new blocks into shared_buffers at once. " + slowReads},
	"lwlock:lockmanager":          {"The session waits for the table of locks in shared memory.", manyLocks},
	"lwlock:lockfastpath":         {"The session waits for its own short list of locks, which another session reads.", manyLocks},
	"lwlock:procarray":            {"The session waits for the list of running transactions, to take a snapshot or to end.", "Many sessions take snapshots or commit at once. Run fewer at once with a pooler, and look for idle connections in the thousands."},
	"lwlock:xidgen":               {"The session waits for a new transaction number.", "Many small writing transactions start at once. Group them."},
	"lwlock:subtransslru":         {"The session looks up which transaction a savepoint belongs to.", subtrans},
	"lwlock:subtransbuffer":       {"The session waits for a block of savepoint data.", subtrans},
	"lwlock:multixactoffsetslru":  {"The session looks up who shares the lock on a row.", multixact},
	"lwlock:multixactmemberslru":  {"The session looks up who shares the lock on a row.", multixact},
	"lwlock:multixactgen":         {"The session records that several transactions lock one row.", multixact},
	"lwlock:predicatelockmanager": {"A serializable transaction records what it has read.", "Shorten serializable transactions and let them read less, with indexes, or use a lower isolation level where that is safe."},
	"lwlock:syncrep":              {"The session waits for the state of synchronous replication.", replication},

	"buffer:buffercleanup":        {"A vacuum or a cleanup waits until nobody else looks at a block.", "Look for a cursor or a long statement that stays on the same block."},
	"buffer:bufferexclusive":      {"The session wants to change a block that another session uses.", hotBlock},
	"buffer:buffershareexclusive": {"The session wants to write a block that another session changes.", hotBlock},
	"buffer:buffershared":         {"The session wants to read a block that another session changes.", hotBlock},

	"client:clientread":                 {"The server waits for the next command or for data from the application.", "In an open transaction this keeps locks: look for the application's work between its statements. Otherwise it is idle."},
	"client:clientwrite":                {"The server waits until the application takes the rows.", "The application reads slowly or asks for too much. Fetch fewer rows and columns, and look at the network."},
	"client:walsenderwaitforwal":        {"A sender to a standby waits for new WAL.", ""},
	"client:walsenderwritedata":         {"A sender waits for the standby or subscriber to take WAL.", replication},
	"client:waitforstandbyconfirmation": {"A logical sender waits until the physical standby has the WAL.", replication},

	"timeout:pgsleep":              {"The session called pg_sleep.", "Usually nothing. If an application polls that way, LISTEN and NOTIFY cost less."},
	"timeout:vacuumdelay":          {"A vacuum pauses to leave room for other work.", "If vacuum falls behind, raise autovacuum_vacuum_cost_limit or lower autovacuum_vacuum_cost_delay."},
	"timeout:vacuumtruncate":       {"A vacuum waits for a lock to give empty blocks at the end of a table back.", "It gives up by itself. vacuum_truncate = off for that table avoids it."},
	"timeout:spindelay":            {"The session waits for a very short internal lock that many want at once.", "Too many sessions work at once for this server. Run fewer with a pooler."},
	"timeout:checkpointwritedelay": {"A checkpoint spreads its writes over time.", ""},
	"timeout:registersyncrequest":  {"The queue of files to sync is full.", "The checkpointer does not keep up. Look at the storage and at how often checkpoints run."},
	"timeout:commitdelay":          {"A commit waits for others to join it, as commit_delay asks.", "Compare the commit time with commit_delay = 0."},
}

// idle are the waits of a session or process without work.
func idle(e Event) bool {
	k := key(e)
	return e.Type == "Activity" || k == "client:walsenderwaitforwal"
}

func key(e Event) string {
	return strings.ToLower(e.Type + ":" + strings.ReplaceAll(e.Event, "_", ""))
}

// Explain explains one event.
func Explain(e Event) Explanation {
	if e.Type == model.NoWait { // pgbot's own name for no reported wait
		e = Event{}
	}
	class, _ := model.CountedWait(e.Type, e.Event)
	x := Explanation{Event: e, Class: class, Idle: idle(e)}
	k := key(e)
	if class == "IO" && e.Type == "LWLock" {
		k = "ipc:bufferio" // its name before PostgreSQL 14
	}
	t, ok := events[k]
	x.Matched = ByEvent
	if !ok {
		t, ok = types[e.Type]
		x.Matched = ByType
	}
	if !ok {
		t = text{"This pgbot does not know this wait. It may come from a newer PostgreSQL.", "Look the name up in pg_wait_events (PostgreSQL 17 and later) or in the documentation of your version."}
		x.Matched = Unknown
	}
	x.Meaning, x.NextStep = t.meaning, t.next
	return x
}

// All explains every event known by name, and every type. The names are in lower case
// and without underscores, since their spelling differs between versions.
func All() []Explanation {
	var out []Explanation
	for k := range events {
		typ, ev, _ := strings.Cut(k, ":")
		for t := range types {
			if strings.EqualFold(t, typ) {
				typ = t
			}
		}
		out = append(out, Explain(Event{typ, ev}))
	}
	for t := range types {
		out = append(out, Explain(Event{Type: t}))
	}
	slices.SortFunc(out, func(a, b Explanation) int {
		return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Event.Event, b.Event.Event))
	})
	return out
}

// Evaluate answers a request.
func Evaluate(q Request) *Result {
	if len(q.Events) == 0 {
		return &Result{Events: All()}
	}
	out := &Result{Events: make([]Explanation, len(q.Events))}
	for i, e := range q.Events {
		out.Events[i] = Explain(e)
	}
	return out
}
