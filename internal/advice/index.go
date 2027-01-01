package advice

import (
	"fmt"
	"strings"

	"github.com/pgrundev/pgbot/internal/conn"
)

// The statements about indexes and what they cost, in one place for the index
// advisor and for the fix of a finding.

const (
	ConcurrentlyNote = "CONCURRENTLY cannot run inside a transaction block; it blocks neither reads nor writes but waits for older transactions"
	FailedBuildNote  = "a failed or cancelled concurrent build leaves an INVALID index: drop it before trying again"
	IndexWriteNote   = "every insert and every non-HOT update must also maintain it"
)

// BuildNote says what a concurrent build costs. size may be empty.
func BuildNote(size string) string {
	if size != "" {
		size = " (" + size + ")"
	}
	return "the build reads the whole table" + size + " twice and needs disk space for the index"
}

// CreateIndex is the statement that builds an index and the one that removes it
// again. keys are SQL: quoted columns, with a sort direction if one is needed.
func CreateIndex(schema, table string, keys []string) (sql, rollback string) {
	name := indexName(table, keys)
	return fmt.Sprintf("CREATE INDEX CONCURRENTLY %s ON %s.%s (%s);", conn.QuoteIdent(name), conn.QuoteIdent(schema), conn.QuoteIdent(table), strings.Join(keys, ", ")),
		fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s.%s;", conn.QuoteIdent(schema), conn.QuoteIdent(name))
}

// DropIndex is the statement for any index that is not partitioned.
func DropIndex(schema, name string) string {
	return fmt.Sprintf("DROP INDEX CONCURRENTLY %s.%s;", conn.QuoteIdent(schema), conn.QuoteIdent(name))
}

func indexName(table string, keys []string) string {
	s := table
	for _, k := range keys {
		s += "_" + strings.Trim(strings.TrimSuffix(k, " DESC"), `"`)
	}
	s = strings.ReplaceAll(s, `""`, `"`) + "_idx"
	for len(s) > 63 { // NAMEDATALEN - 1, cut on a rune boundary
		r := []rune(strings.TrimSuffix(s, "_idx"))
		s = string(r[:len(r)-1]) + "_idx"
	}
	return s
}
