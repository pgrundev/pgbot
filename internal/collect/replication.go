package collect

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

//go:embed sql/replication.sql
var sqlReplication string

// replication = standbys connected (on a primary) or replay lag (on a replica),
// plus replication-slot health (an inactive slot pins WAL and can fill the disk)
// and logical-subscription health (a stalled apply worker means data drift).
type replicationCollector struct{}

type replRow struct {
	ClientAddr   string   `db:"client_addr"`
	AppName      string   `db:"application_name"`
	State        string   `db:"state"`
	SyncState    string   `db:"sync_state"`
	SyncPriority int      `db:"sync_priority"`
	ReplayLagSec *float64 `db:"replay_lag_sec"`
	WriteLagB    int64    `db:"write_lag_bytes"`
	FlushLagB    int64    `db:"flush_lag_bytes"`
	ReplayLagB   int64    `db:"replay_lag_bytes"`
	SendLagB     *int64   `db:"send_lag_bytes"`
	ReplyAgeS    *float64 `db:"reply_age_sec"`
}

type slotRow struct {
	Name           string     `db:"slot_name"`
	Type           string     `db:"slot_type"`
	Active         bool       `db:"active"`
	Database       string     `db:"database"`
	RetainedBytes  int64      `db:"retained_bytes"`
	WALStatus      string     `db:"wal_status"`
	XminAge        *int64     `db:"xmin_age"`
	CatalogXminAge *int64     `db:"catalog_xmin_age"`
	SafeWAL        *int64     `db:"safe_wal"`
	InactiveSince  *time.Time `db:"inactive_since"`
	Invalidation   string     `db:"invalidation"`
}

type subRow struct {
	Name          string  `db:"subname"`
	WorkerRunning bool    `db:"worker_running"`
	LastMsgAgeSec float64 `db:"last_msg_age_sec"`
	Enabled       *bool   `db:"enabled"`
	ApplyErrors   *int64  `db:"apply_errors"`
	SyncErrors    *int64  `db:"sync_errors"`
}

type receiverRow struct {
	Behind  *int64   `db:"behind"`
	Status  *string  `db:"status"`
	MsgAgeS *float64 `db:"msg_age_s"`
}

type replSample struct {
	IsReplica bool
	Repl      []replRow
	RecvLag   *float64
	Slots     []slotRow
	Subs      []subRow
	Receiver  *receiverRow
	Missing   []string
}

func (replicationCollector) Name() string                     { return "replication" }
func (replicationCollector) Kind() Kind                       { return KindGauge }
func (replicationCollector) Available(conn.Capabilities) bool { return true }

func (replicationCollector) Sample(ctx context.Context, t *conn.Target, caps conn.Capabilities) (any, error) {
	isReplica, err := scalar[bool](ctx, t, `SELECT pg_is_in_recovery() FROM (VALUES (0)) AS pgbot(probe)`)
	if err != nil {
		return nil, err
	}
	out := replSample{IsReplica: isReplica}
	if isReplica {
		out.RecvLag, _ = scalar[*float64](ctx, t, `SELECT extract(epoch FROM now() - pg_last_xact_replay_timestamp())`)
		// The receiver row is a left join, so "no receiver process" (status none)
		// stays distinct from "may not read it" (a NULL status with a row).
		if rr, err := queryOne[receiverRow](ctx, t, `
			SELECT pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())::bigint AS behind,
			       CASE WHEN w.pid IS NULL THEN 'none' ELSE w.status END                        AS status,
			       extract(epoch FROM now() - w.last_msg_receipt_time)::float8                  AS msg_age_s
			FROM (VALUES (0)) AS one(x) LEFT JOIN pg_stat_wal_receiver w ON true`); err == nil {
			out.Receiver = &rr
			if rr.Status == nil {
				out.Missing = append(out.Missing, "WAL receiver status (needs pg_read_all_stats)")
			}
		} else {
			out.Missing = append(out.Missing, "WAL receiver status")
		}
	} else {
		rows, err := queryMany[replRow](ctx, t, sqlReplication)
		if err != nil {
			return nil, err
		}
		out.Repl = rows
		for _, r := range rows {
			if r.State == "" && r.SendLagB == nil {
				out.Missing = append(out.Missing, "standby positions and state (needs pg_read_all_stats)")
				break
			}
		}
	}

	// Slots + subscriptions are best-effort: they need pg_monitor / pg_read_all_stats,
	// aren't present everywhere, and a permission error here must not sink the whole
	// replication section. wal_status is PG13+, so gate that column on the version.
	walStatus := "''::text"
	if caps.VersionNum >= 130000 {
		walStatus = "coalesce(wal_status::text, '')"
	}
	slotSQL := fmt.Sprintf(`
		SELECT slot_name,
		       coalesce(slot_type, '')                                        AS slot_type,
		       active,
		       coalesce(database, '')                                         AS database,
		       coalesce(pg_wal_lsn_diff(
		           CASE WHEN pg_is_in_recovery()
		                THEN pg_last_wal_receive_lsn()
		                ELSE pg_current_wal_lsn() END,
		           restart_lsn), 0)::bigint                                    AS retained_bytes,
		       %s                                                             AS wal_status,
		       age(xmin)::bigint                                              AS xmin_age,
		       age(catalog_xmin)::bigint                                      AS catalog_xmin_age,
		       (to_jsonb(s) ->> 'safe_wal_size')::bigint                      AS safe_wal,
		       (to_jsonb(s) ->> 'inactive_since')::timestamptz                AS inactive_since,
		       coalesce(to_jsonb(s) ->> 'invalidation_reason', '')            AS invalidation
		FROM pg_replication_slots s`, walStatus)
	if slots, err := queryMany[slotRow](ctx, t, slotSQL); err == nil {
		out.Slots = slots
	} else {
		out.Missing = append(out.Missing, "replication slots")
	}

	// Leader rows only: relid is set for table-sync workers, and parallel apply (PG16+)
	// and sequence-sync (PG19+) workers are told apart by worker_type (PG17+). Error counters are
	// PG15+; the join is written so an older server simply has none.
	errCols, errJoin := "NULL::bigint AS apply_errors, NULL::bigint AS sync_errors", ""
	if caps.VersionNum >= 150000 {
		syncErrs := "e.sync_error_count"
		if caps.VersionNum >= 190000 { // split into tables and sequences
			syncErrs = "e.sync_table_error_count + e.sync_seq_error_count"
		}
		errCols = "e.apply_error_count AS apply_errors, " + syncErrs + " AS sync_errors"
		errJoin = "LEFT JOIN pg_stat_subscription_stats e ON e.subid = s.subid"
	}
	if subs, err := queryMany[subRow](ctx, t, fmt.Sprintf(`
		SELECT s.subname,
		       (s.pid IS NOT NULL)                                                     AS worker_running,
		       coalesce(extract(epoch FROM now() - s.last_msg_receipt_time), 0)::float8 AS last_msg_age_sec,
		       (SELECT p.subenabled FROM pg_subscription p WHERE p.oid = s.subid)      AS enabled,
		       %s
		FROM pg_stat_subscription s %s
		WHERE s.relid IS NULL
		  AND coalesce(to_jsonb(s) ->> 'worker_type', 'apply') = 'apply'`, errCols, errJoin)); err == nil {
		out.Subs = subs
	} else {
		out.Missing = append(out.Missing, "logical subscriptions")
	}
	return out, nil
}

func (replicationCollector) Assemble(c *model.Context, _ conn.Capabilities, s sampled, _ time.Duration, _ Options) {
	rs, ok := s.A.(replSample)
	if s.Err != nil || !ok {
		c.Replication = &model.Replication{Section: unavail(s.Err, "replication stats unavailable")}
		return
	}
	r := &model.Replication{Section: model.Section{Exactness: model.ExactnessScraped}, IsReplica: rs.IsReplica, ReceiverLagSec: round2p(rs.RecvLag), Unavailable: rs.Missing}
	if rr := rs.Receiver; rr != nil {
		r.ReplayBehindBytes, r.ReceiverMsgAgeSec = rr.Behind, round2p(rr.MsgAgeS)
		if rr.Status != nil {
			r.ReceiverStatus = *rr.Status
		}
	}
	for _, row := range rs.Repl {
		r.Replicas = append(r.Replicas, model.ReplicaRow{
			ClientAddr: row.ClientAddr, AppName: row.AppName, State: row.State,
			SyncState: row.SyncState, SyncPriority: row.SyncPriority, ReplayLagSec: round2p(row.ReplayLagSec),
			WriteLagB: row.WriteLagB, FlushLagB: row.FlushLagB, ReplayLagB: row.ReplayLagB,
			SendLagB: row.SendLagB, ReplyAgeSec: round2p(row.ReplyAgeS),
		})
	}
	for _, row := range rs.Slots {
		r.Slots = append(r.Slots, model.ReplicationSlot{
			Name: row.Name, Type: row.Type, Active: row.Active, Database: row.Database,
			RetainedBytes: row.RetainedBytes, WALStatus: row.WALStatus,
			XminAge: row.XminAge, CatalogXminAge: row.CatalogXminAge, SafeWALBytes: row.SafeWAL,
			InactiveSince: row.InactiveSince, Invalidation: row.Invalidation,
		})
	}
	for _, row := range rs.Subs {
		r.Subscriptions = append(r.Subscriptions, model.Subscription{
			Name: row.Name, WorkerRunning: row.WorkerRunning, LastMsgAgeSec: round2(row.LastMsgAgeSec),
			Enabled: row.Enabled, ApplyErrors: row.ApplyErrors, SyncErrors: row.SyncErrors,
		})
	}
	c.Replication = r
}
