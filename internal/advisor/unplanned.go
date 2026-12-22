package advisor

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pgrundev/pggo"
)

// Why a considered query was not planned.
const (
	ReasonPermission = "permission_denied"
	ReasonNotSelect  = "not_plain_select"
	ReasonTimeout    = "out_of_time"
	ReasonOther      = "planning_error"
	ReasonRunsCode   = "runs_function" // counted with the other errors
)

// Unplanned is one query the planner could not be asked about. It carries the
// SQLSTATE and at most an object name: server messages can quote literals.
type Unplanned struct {
	QueryID  int64
	SharePct float64 // of the time spent in this database's SELECTs
	Reason   string
	SQLState string
	Object   string // "table orders", for permission_denied
}

// Why is the reason in words.
func (u Unplanned) Why() string {
	s := map[string]string{
		ReasonPermission: "permission denied", ReasonNotSelect: "not one plain SELECT",
		ReasonTimeout: "ran out of time", ReasonOther: "PostgreSQL could not plan it",
		ReasonRunsCode: "planning alone would run",
	}[u.Reason]
	if u.Reason == ReasonRunsCode {
		if u.Object == "" {
			return "a quoted name is unreadable, so planning might run a function"
		}
		return s + " the " + u.Object
	}
	if u.Object != "" {
		s += " for " + u.Object
	}
	if u.SQLState != "" {
		s += " (SQLSTATE " + u.SQLState + ")"
	}
	return s
}

// "permission denied for table orders". The server translates messages, so a
// miss only loses the name.
var reDenied = regexp.MustCompile(`^permission denied for ((?:foreign |partitioned )?table|view|materialized view|schema|sequence|function) (\S{1,63})$`)

func classify(ctx context.Context, q QueryInput, err error) Unplanned {
	u := Unplanned{QueryID: q.QueryID, SharePct: q.SharePct, Reason: ReasonOther}
	var pg *pggo.PgError
	var runs *RunsFunctionError
	switch {
	case errors.As(err, &runs):
		u.Reason = ReasonRunsCode
		if runs.Name != "" {
			u.Object = "function " + runs.Name
		}
	case errors.As(err, &pg):
		u.SQLState = pg.Code
		if pg.Code == "42501" {
			u.Reason = ReasonPermission
			if m := reDenied.FindStringSubmatch(pg.Message); m != nil {
				u.Object = m[1] + " " + m[2]
			}
		}
	case ctx.Err() != nil:
		u.Reason = ReasonTimeout
	}
	return u
}

// NotPlanned sums up the queries without an answer. While it exists, finding no
// index proves nothing about them.
type NotPlanned struct {
	Queries          int      `json:"queries"`
	Considered       int      `json:"considered,omitempty"`
	SelectTimePct    float64  `json:"select_time_pct"` // of the time spent in this database's SELECTs
	PermissionDenied int      `json:"permission_denied"`
	NotPlainSelect   int      `json:"not_plain_select"`
	OutOfTime        int      `json:"out_of_time"`
	OtherError       int      `json:"other_error"`
	Reasons          []string `json:"reasons"`
	Next             string   `json:"next"`
}

// NotPlanned returns nil when every considered query was planned.
func (s Stats) NotPlanned() *NotPlanned {
	if len(s.Unplanned) == 0 {
		return nil
	}
	n := &NotPlanned{Queries: len(s.Unplanned), Considered: s.QueriesConsidered}
	for _, u := range s.Unplanned {
		n.SelectTimePct += u.SharePct
		switch u.Reason {
		case ReasonPermission:
			n.PermissionDenied++
		case ReasonNotSelect:
			n.NotPlainSelect++
		case ReasonTimeout:
			n.OutOfTime++
		default:
			n.OtherError++
		}
		if w := u.Why(); !slices.Contains(n.Reasons, w) {
			n.Reasons = append(n.Reasons, w)
		}
	}
	const noGrant = "`pgbot advise --kind index` proposes indexes from workload statistics instead, labelled workload_evidence; " +
		"have such a proposal tested on a separate copy (`pgbot verify request`) before building it."
	n.Next = noGrant
	if n.PermissionDenied > 0 {
		n.Next = "Planning a query needs SELECT on its tables, and granting that also lets this role read their rows. " +
			"It is your choice, table by table. Without a grant, " + noGrant
	} else if n.OutOfTime > 0 {
		n.Next = "Allow more time with --timeout. Until then, " + noGrant
	}
	return n
}

// Summary says how much is unknown and why, in one sentence without a full stop.
func (n *NotPlanned) Summary() string {
	of := ""
	if n.Considered > 0 {
		of = fmt.Sprintf(" of %d", n.Considered)
	}
	share := fmt.Sprintf("%.0f%%", n.SelectTimePct)
	if share == "100%" && n.Queries < n.Considered {
		share = "over 99%"
	}
	return fmt.Sprintf("%d%s slow SELECTs (%s of SELECT time) could not be planned: %s", n.Queries, of, share, strings.Join(n.Reasons, "; "))
}
