package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

// applyFailOnNew loads a base report and marks every head finding already present
// in it as Preexisting, so the exit code, SARIF, and terminal act only on what
// this change introduced (D3-2). A file path is the only base source, which
// supports both CI patterns without pgbot knowing about either: run twice in one
// job (base branch, then head), or download an artifact main's CI produced.
func applyFailOnNew(c *model.Context, path string) error {
	base, err := loadBaseReport(path)
	if err != nil {
		return err
	}
	if err := validateBase(base, c); err != nil {
		return err
	}
	if ids := markPreexisting(c, base); len(ids) > 0 {
		fmt.Fprintf(os.Stderr, "pgbot: the base report is from an older version, so %s could only be compared by count per object; write it again with this version\n", strings.Join(ids, " and "))
	}
	return nil
}

func loadBaseReport(path string) (*model.Context, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, usageErrf("--fail-on-new: cannot read base report %q: %v", path, err)
	}
	var base model.Context
	if err := json.Unmarshal(raw, &base); err != nil {
		return nil, usageErrf("--fail-on-new: %q is not a pgbot JSON report: %v", path, err)
	}
	return &base, nil
}

// validateBase refuses a comparison that would be silently wrong — a wrong
// comparison is worse than none. A schema-incompatible base, or one taken under a
// different --profile (a full base vs a schema head would mark every workload
// finding "resolved" and treat every schema finding as suspect), is a hard error.
func validateBase(base, head *model.Context) error {
	if base.SchemaVersion == "" {
		return usageErrf("--fail-on-new: base report has no schema_version — not a pgbot report")
	}
	if majorVersion(base.SchemaVersion) != majorVersion(head.SchemaVersion) {
		return usageErrf("--fail-on-new: base schema_version %s is incompatible with this build's %s",
			base.SchemaVersion, head.SchemaVersion)
	}
	if base.Profile != head.Profile {
		return usageErrf("--fail-on-new: base was --profile=%s but this run is --profile=%s — compare like with like",
			profileName(base.Profile), profileName(head.Profile))
	}
	return nil
}

func majorVersion(v string) string {
	if i := strings.IndexByte(v, '.'); i >= 0 {
		return v[:i]
	}
	return v
}

func profileName(p string) string {
	if p == "" {
		return "full"
	}
	return p
}

// markPreexisting flags every head finding whose rows are all already in base at
// the same or a lower severity, and names the rows that are not.
//
// A row is identified by finding, object and key (model.Finding.RowKeys), never by
// its text, so a changed size is not news while a second unindexed foreign key on
// the same table is. Equal rows are counted. A base written before RowKeys existed
// can only be counted per object; the findings that needed this are returned.
func markPreexisting(head, base *model.Context) (countedOnly []string) {
	type seen struct{ count, rank int }
	exact, perObject := map[rowID]seen{}, map[rowID]seen{}
	keyed := map[string]bool{}
	note := func(m map[rowID]seen, id rowID, rank int) {
		s := m[id]
		m[id] = seen{s.count + 1, max(s.rank, rank)}
	}
	for _, f := range base.Findings {
		keyed[f.ID] = keyed[f.ID] || len(f.RowKeys) > 0
		for _, r := range findingRows(f) {
			note(exact, r, severityRank(f.Severity))
			r.key = ""
			note(perObject, r, severityRank(f.Severity))
		}
		if len(f.Objects) == 0 { // an old base lists such rows only as evidence
			id := rowID{finding: f.ID, object: f.Object}
			perObject[id] = seen{max(len(f.Evidence), 1), perObject[id].rank}
		}
	}
	for i := range head.Findings {
		f := &head.Findings[i]
		rows, known, rank := findingRows(*f), exact, severityRank(f.Severity)
		// The base may not have the finding at all; then everything is new anyway.
		old := len(f.RowKeys) > 0 && !keyed[f.ID]
		if old {
			known = perObject
		}
		used := map[rowID]int{}
		var added, escalated []int
		for i, r := range rows {
			if old {
				r.key = ""
			}
			b := known[r]
			if used[r]++; used[r] > b.count {
				added = append(added, i)
			} else if rank > b.rank {
				escalated = append(escalated, i)
			}
			if old && b.count > 0 && !slices.Contains(countedOnly, f.ID) {
				countedOnly = append(countedOnly, f.ID)
			}
		}
		if len(added) == 0 { // a new row that raises the severity is the news, not the old ones
			added = escalated
		}
		f.Preexisting = len(added) == 0
		for _, i := range added {
			r := rows[i]
			if len(f.Objects) == 0 && len(f.RowKeys) == 0 {
				continue // the finding is its own only row
			}
			name := r.object
			switch {
			case len(f.Objects) == 0:
				name = r.key
			case r.key != "" && !(old && perObject[rowID{r.finding, r.object, ""}].count > 0): // which of them is new is unknown there
				name += " (" + r.key + ")"
			}
			if len(f.Objects) > 0 {
				f.NewObjects = append(f.NewObjects, r.object)
			}
			f.NewNames = append(f.NewNames, name)
			if i < len(f.RowBytes) {
				f.NewBytes += f.RowBytes[i]
			}
		}
	}
	return countedOnly
}

type rowID struct{ finding, object, key string }

// findingRows are the identities in a finding, aligned with its rows: a finding
// without rows is one.
func findingRows(f model.Finding) []rowID {
	rows := make([]rowID, max(len(f.Objects), len(f.RowKeys), 1))
	for i := range rows {
		rows[i] = rowID{finding: f.ID, object: f.Object}
		if i < len(f.Objects) {
			rows[i].object = f.Objects[i]
		}
		if i < len(f.RowKeys) {
			rows[i].key = f.RowKeys[i]
		}
	}
	return rows
}
