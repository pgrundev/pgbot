package sampler

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pggo"
)

//go:embed sql/activity.sql
var sqlActivity string

//go:embed sql/blocking.sql
var sqlBlocking string

//go:embed sql/throughput.sql
var sqlThroughput string

//go:embed sql/relations.sql
var sqlRelations string

//go:embed sql/statements.sql
var sqlStatements string

//go:embed sql/statement_text.sql
var sqlStatementText string

type activityRow struct {
	At             time.Time `db:"at"`
	Started        time.Time `db:"started"`
	InRecovery     bool      `db:"in_recovery"`
	MaxConnections int       `db:"max_connections"`
	Reserved       int       `db:"reserved"`
	Used           int       `db:"used"`
	Active         int       `db:"n_active"`
	Idle           int       `db:"n_idle"`
	IdleXact       int       `db:"n_idle_xact"`
	IdleAborted    int       `db:"n_idle_aborted"`
	Other          int       `db:"n_other"`
	Masked         int       `db:"n_masked"`
	SeesAll        bool      `db:"sees_all"`

	PID          int        `db:"pid"`
	LeaderPID    int        `db:"leader_pid"`
	State        string     `db:"state"`
	WaitType     string     `db:"wait_event_type"`
	WaitEvent    string     `db:"wait_event"`
	QueryID      int64      `db:"query_id"`
	BackendType  string     `db:"backend_type"`
	BackendStart *time.Time `db:"backend_start"`
	XactS        float64    `db:"xact_s"`
	QueryS       float64    `db:"query_s"`
	StateS       float64    `db:"state_s"`
	Query        string     `db:"query"`
}

func (r activityRow) active() bool {
	return r.State == "active" || r.State == "fastpath function call"
}

type blockingRow struct {
	At           time.Time  `db:"at"`
	WaiterPID    int        `db:"waiter_pid"`
	WaiterStart  time.Time  `db:"waiter_start"`
	LockType     string     `db:"lock_type"`
	WaitS        float64    `db:"wait_s"`
	BlockerPID   int        `db:"blocker_pid"`
	BlockerStart *time.Time `db:"blocker_start"`
	Foreign      bool       `db:"is_foreign"`
	State        *string    `db:"state"`
	QueryID      *int64     `db:"query_id"`
	Query        *string    `db:"query"`
	XactS        *float64   `db:"xact_s"`
	QueryS       *float64   `db:"query_s"`
}

type throughputRow struct {
	At            time.Time  `db:"at"`
	Started       time.Time  `db:"started"`
	StatsReset    *time.Time `db:"stats_reset"`
	Commits       int64      `db:"xact_commit"`
	Rollbacks     int64      `db:"xact_rollback"`
	Hit           int64      `db:"blks_hit"`
	Read          int64      `db:"blks_read"`
	TempBytes     int64      `db:"temp_bytes"`
	TempFiles     int64      `db:"temp_files"`
	Deadlocks     int64      `db:"deadlocks"`
	Standby       bool       `db:"standby"`
	WALPos        float64    `db:"wal_pos"`
	CkptTimed     int64      `db:"ckpt_timed"`
	CkptRequested int64      `db:"ckpt_requested"`
	ArchiveFailed int64      `db:"archive_failed"`
	ArchiveReset  *time.Time `db:"archive_reset"`
	Replicas      int        `db:"replicas"`
	ReplicaLag    float64    `db:"replica_lag"`
	SlotActive    float64    `db:"slot_active"`
	SlotInactive  float64    `db:"slot_inactive"`
	Slots         int        `db:"slots"`
}

type relationsRow struct {
	At      time.Time `db:"at"`
	Size    float64   `db:"size"`
	XIDAge  float64   `db:"xid_age"`
	MXIDAge float64   `db:"mxid_age"`
	Dead    float64   `db:"dead"`
	Live    float64   `db:"live"`
}

type statementRow struct {
	At       time.Time  `db:"at"`
	DBID     uint32     `db:"dbid"`
	UserID   uint32     `db:"userid"`
	TopLevel bool       `db:"toplevel"`
	QueryID  int64      `db:"queryid"`
	Calls    int64      `db:"calls"`
	TotalMS  float64    `db:"total_ms"`
	Rows     int64      `db:"rows"`
	Hit      int64      `db:"shared_blks_hit"`
	Read     int64      `db:"shared_blks_read"`
	Temp     int64      `db:"temp_blks"`
	WAL      float64    `db:"wal_bytes"`
	Since    *time.Time `db:"since"`
}

type statementText struct {
	QueryID int64  `db:"queryid"`
	Query   string `db:"query"`
	Own     bool   `db:"own"`
	Control bool   `db:"control"`
	Role    uint32 `db:"role"`
}

var errNotConnected = errors.New("not connected")

// pick returns yes on servers at or above version, else no.
func pick(caps conn.Capabilities, version int, yes, no string) string {
	if caps.VersionNum >= version {
		return yes
	}
	return no
}

func activitySQL(t *conn.Target) string {
	return t.ExcludeSelf(fmt.Sprintf(sqlActivity,
		pick(t.Caps, 130000, "leader_pid", "NULL::int"), pick(t.Caps, 140000, "query_id", "NULL::bigint")))
}

func blockingSQL(t *conn.Target) string {
	return t.ExcludeSelf(fmt.Sprintf(sqlBlocking,
		pick(t.Caps, 140000, "min(waitstart)", "NULL::timestamptz"), pick(t.Caps, 140000, "h.query_id", "NULL::bigint")))
}

func throughputSQL(caps conn.Capabilities) string {
	if caps.HasStatCheckpointer() {
		return fmt.Sprintf(sqlThroughput, "num_timed", "num_requested", "pg_stat_checkpointer")
	}
	return fmt.Sprintf(sqlThroughput, "checkpoints_timed", "checkpoints_req", "pg_stat_bgwriter")
}

func statementsSQL(caps conn.Capabilities) string {
	return fmt.Sprintf(sqlStatements, caps.Pgss("pg_stat_statements"),
		pick(caps, 140000, "s.toplevel", "true"), pick(caps, 170000, "s.stats_since", "NULL::timestamptz"))
}

// query runs one fixed statement. On a direct connection the session itself is
// pinned read-only, so a bare statement is one round trip and leaves no BEGIN in
// the server's statistics; behind a transaction pooler nothing is pinned and the
// statement needs its own READ ONLY transaction.
func query[T any](ctx context.Context, t *conn.Target, sql string, args ...any) (out []T, err error) {
	if !t.Pooler.SharedSessions {
		rows, err := t.Pool.Query(ctx, conn.Tag(sql), args...)
		if err != nil {
			return nil, err
		}
		return pggo.CollectStructs[T](rows)
	}
	err = t.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		rows, err := tx.Query(ctx, conn.Tag(sql), args...)
		if err != nil {
			return err
		}
		out, err = pggo.CollectStructs[T](rows)
		return err
	})
	return out, err
}

// int64Array renders ids for $1::bigint[].
func int64Array(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return "{" + strings.Join(s, ",") + "}"
}

// StatusError is a collection failure whose explanation is safe to store.
type StatusError struct{ Status, Reason string }

func (e *StatusError) Error() string { return e.Status + ": " + e.Reason }

// classify turns an error into a status without repeating server text, which can
// quote data, users and addresses.
func classify(err error) (status, reason string) {
	var pg *pggo.PgError
	var ce *pggo.ConnectError
	var ne net.Error
	var ae *pggo.AuthError
	var se *StatusError
	var te *pggo.TLSError
	switch {
	case errors.As(err, &se):
		return se.Status, se.Reason
	case err == nil:
		return telemetry.StatusOK, ""
	case errors.As(err, &pg):
		switch {
		case pg.Code == "42501" || strings.HasPrefix(pg.Code, "28"):
			return telemetry.StatusDenied, "SQLSTATE " + pg.Code
		case pg.Code == "57014":
			return telemetry.StatusError, "statement timeout"
		case strings.HasPrefix(pg.Code, "57P") || strings.HasPrefix(pg.Code, "08") || pg.Code == "53300":
			return telemetry.StatusUnreachable, "SQLSTATE " + pg.Code
		}
		return telemetry.StatusError, "SQLSTATE " + pg.Code
	case errors.As(err, &te):
		return telemetry.StatusUnreachable, "TLS failed"
	case errors.As(err, &ae):
		return telemetry.StatusDenied, "authentication failed"
	case errors.Is(err, context.DeadlineExceeded):
		return telemetry.StatusError, "no answer within the time budget"
	case errors.As(err, &ce), errors.As(err, &ne), errors.Is(err, pggo.ErrConnClosed),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, errNotConnected):
		return telemetry.StatusUnreachable, "connection failed"
	}
	return telemetry.StatusError, "collection failed"
}
