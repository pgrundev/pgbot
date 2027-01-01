package plan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pggo"
)

// ErrNotSelect is returned (wrapped) when the query is not a single plain SELECT.
var ErrNotSelect = errors.New("only a single plain SELECT can be explained — no writes, no WITH, no multiple statements, no utility statements")

// Fetch runs the plan-only EXPLAIN for query on target and returns the raw
// FORMAT JSON output. generic reports whether GENERIC_PLAN was used (PG16+),
// which the caller should say, since those estimates assume unknown parameter
// values. The query is planned inside a READ ONLY transaction and never
// executed; Prepare has already refused anything but one plain SELECT, and a query
// whose planning would run a user-defined function is refused here.
func Fetch(ctx context.Context, target *conn.Target, query string) (planJSON []byte, generic bool, err error) {
	return fetch(ctx, target, query, false)
}

// FetchVerbose is Fetch, and the plan names the schema of every table.
func FetchVerbose(ctx context.Context, target *conn.Target, query string) (planJSON []byte, generic bool, err error) {
	return fetch(ctx, target, query, true)
}

// explainStatement is the EXPLAIN pgbot sends, marked as pgbot's own so it never
// ranks among the application's top statements.
func explainStatement(query string, versionNum int, verbose bool) (string, error) {
	stmt, err := Prepare(query, versionNum)
	if err != nil {
		return "", err
	}
	if verbose {
		stmt = strings.Replace(stmt, "FORMAT JSON", "VERBOSE, FORMAT JSON", 1)
	}
	return conn.Tag(stmt), nil
}

func fetch(ctx context.Context, target *conn.Target, query string, verbose bool) (planJSON []byte, generic bool, err error) {
	stmt, err := explainStatement(query, target.Caps.VersionNum, verbose)
	if err != nil {
		return nil, false, err
	}
	generic = target.Caps.VersionNum >= 160000
	err = target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		if e := advisor.RefuseFunctionRun(ctx, tx, query); e != nil {
			return e
		}
		res, e := tx.Conn().SimpleQuery(ctx, stmt)
		if e != nil {
			return e
		}
		for _, r := range res {
			if len(r.Rows) > 0 && len(r.Rows[0]) > 0 {
				planJSON = r.Rows[0][0]
				return nil
			}
		}
		return fmt.Errorf("no plan returned")
	})
	var runs *advisor.RunsFunctionError
	if errors.As(err, &runs) {
		return nil, generic, runs
	}
	if err != nil {
		return nil, generic, fmt.Errorf("explain: %s", conn.ScrubErrorText(conn.RedactConnString(err.Error())))
	}
	return planJSON, generic, nil
}
