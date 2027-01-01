package findings

import (
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// A finding gets a statement only when the catalog names everything in it.
// Otherwise its remediation says in words what to do.

// foreignKeyFix builds the indexes that the foreign keys lack.
func foreignKeyFix(c *model.Context) *model.Fix {
	notes := []string{advice.ConcurrentlyNote, advice.BuildNote(""), advice.IndexWriteNote, advice.FailedBuildNote}
	partitioned := false
	var rows []string
	for _, fk := range c.Indexes.UnindexedFKs {
		sql := ""
		if len(fk.ColumnNames) > 0 && !fk.Partitioned {
			keys := make([]string, len(fk.ColumnNames))
			for i, col := range fk.ColumnNames {
				keys[i] = conn.QuoteIdent(col)
			}
			sql, _ = advice.CreateIndex(fk.Schema, fk.Table, keys)
		}
		partitioned = partitioned || fk.Partitioned
		rows = append(rows, sql)
	}
	if partitioned {
		notes = append(notes, "a partitioned table gets no statement here: build the index on each partition, then on the table")
	}
	return model.NewFix(rows, model.RiskLow, fixNotes(c, notes))
}

// dropInvalidFix drops the invalid indexes. An index still being built looks the
// same, so there is no statement if a build runs or cannot be ruled out.
func dropInvalidFix(c *model.Context, identities []string) *model.Fix {
	if c.Indexes == nil || c.Progress == nil || c.Progress.Exactness == model.ExactnessUnavailable || createIndexInProgress(c) {
		return nil
	}
	rows := make([]string, len(identities))
	for i, id := range identities {
		rows[i] = dropInvalid(c.Indexes.Catalog, id)
	}
	notes := []string{
		"check again that no CREATE INDEX or REINDEX CONCURRENTLY is running: its index is invalid until it ends",
		"save what pg_get_indexdef prints first, and build the index again if it is still wanted",
		advice.ConcurrentlyNote,
	}
	if slices.Contains(rows, "") {
		notes = append(notes, "an index without a statement here is part of a partitioned index, or its table is not among the 30 largest: look at it by hand")
	}
	return model.NewFix(rows, model.RiskMedium, fixNotes(c, notes))
}

// dropInvalid finds the index by its "schema.table.index" name. Names may hold
// dots, so more than one match is no match.
func dropInvalid(catalog []model.IndexDetail, identity string) string {
	var hits []model.IndexDetail
	for _, ix := range catalog {
		if ix.Schema+"."+ix.Table+"."+ix.Name == identity {
			hits = append(hits, ix)
		}
	}
	if len(hits) != 1 || hits[0].Valid || hits[0].Constraint != "" || strings.Contains(hits[0].Definition, " ON ONLY ") {
		return ""
	}
	return advice.DropIndex(hits[0].Schema, hits[0].Name)
}

func fixNotes(c *model.Context, notes []string) []string {
	if c.Replication != nil && c.Replication.IsReplica {
		notes = slices.Insert(notes, 0, "this server is a standby: run it on the primary")
	}
	return notes
}
