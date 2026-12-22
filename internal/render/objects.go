package render

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

const objectNamesCap = 10

// namedObjects are the distinct objects a reader has to act on: with a base
// report the new ones, otherwise all of them.
func namedObjects(f *model.Finding) []string {
	rows := f.Objects
	if len(f.NewObjects) > 0 {
		rows = f.NewObjects
	}
	return distinct(rows)
}

func distinct(rows []string) []string {
	seen := map[string]bool{}
	var names []string
	for _, o := range rows {
		if o != "" && !seen[o] {
			seen[o] = true
			names = append(names, o)
		}
	}
	return names
}

// objectNames lists them for people, with what tells rows of one object apart. It
// is "" when the finding has no named rows.
func objectNames(f *model.Finding) string {
	names := f.NewNames
	if len(names) == 0 {
		for i, o := range f.Objects {
			if i < len(f.RowKeys) && f.RowKeys[i] != "" {
				o += " (" + f.RowKeys[i] + ")"
			}
			names = append(names, o)
		}
	}
	names, more := distinct(names), ""
	if n := len(names) - objectNamesCap; n > 0 {
		names, more = names[:objectNamesCap], fmt.Sprintf(" and %d more", n)
	}
	list := strings.Join(names, ", ") + more
	if list != "" && len(f.NewNames) > 0 {
		return "new: " + list
	}
	return list
}

// remediation adds up only what is new, where the text states a total.
func remediation(f *model.Finding) string {
	if n := len(f.NewObjects); n == 0 || n == len(f.Objects) || f.AllBytes == 0 {
		return f.Remediation
	}
	return strings.Replace(f.Remediation, humanBytes(f.AllBytes), humanBytes(f.NewBytes), 1)
}

// headline is the title. When only some rows are new it counts those, and drops
// the total size or worst value behind the count, which describe all rows.
func headline(f *model.Finding) string {
	n, all := len(f.NewObjects), len(f.Objects)
	if n == 0 || n == all {
		return f.Title
	}
	rest, ok := strings.CutPrefix(f.Title, strconv.Itoa(all)+" ")
	if !ok || f.ID == "checksum_failures" { // that one counts failures, not databases
		return fmt.Sprintf("%s (%d of %d new)", f.Title, n, all)
	}
	rest, _, _ = strings.Cut(rest, " · ")
	rest, _, _ = strings.Cut(rest, " (worst ")
	return fmt.Sprintf("%d new %s", n, rest)
}
