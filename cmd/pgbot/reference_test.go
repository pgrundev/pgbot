package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/evaluate"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

var updateReference = flag.Bool("update-reference", false, "rewrite docs/reference.md")

// docs/reference.md lists everything there is, from the code itself. Rewrite it
// with: go test ./cmd/pgbot -run TestReference -update-reference
func TestReference(t *testing.T) {
	const path = "../../docs/reference.md"
	want := reference()
	if *updateReference {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Error("docs/reference.md is out of date; see the comment above this test")
	}
}

func reference() string {
	var b strings.Builder
	cell := func(s string) string { return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", "\\|") }
	table := func(title, intro string, rows [][]string) {
		fmt.Fprintf(&b, "\n## %s (%d)\n\n%s\n\n", title, len(rows)-1, intro)
		for i, r := range rows {
			for j := range r {
				r[j] = cell(r[j])
			}
			fmt.Fprintf(&b, "| %s |\n", strings.Join(r, " | "))
			if i == 0 {
				fmt.Fprintf(&b, "|%s\n", strings.Repeat("---|", len(r)))
			}
		}
	}
	b.WriteString("# Everything pgbot has\n\nWritten by a test from the code itself; do not edit.\n")

	rows := [][]string{{"Command", "What it does"}}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, s := range c.Commands() {
			if s.Hidden || s.Name() == "help" || s.Name() == "completion" {
				continue
			}
			if s.Runnable() {
				rows = append(rows, []string{"`" + s.CommandPath() + "`", s.Short})
			}
			walk(s)
		}
	}
	walk(newRootCmd())
	table("Commands", "`pgbot <command> --help` explains each. `help` and `completion` come on top.", rows)

	rows = [][]string{{"Tool", "What it does"}}
	for _, tool := range pgbotTools() {
		first, _, _ := strings.Cut(tool.Description, ". ")
		rows = append(rows, []string{"`" + tool.Name + "`", strings.TrimSuffix(first, ".")})
	}
	table("MCP tools", "Served by `pgbot mcp`.", rows)

	rows = [][]string{{"Kind", "Version", "What it judges"}}
	for _, k := range evaluate.Kinds() {
		rows = append(rows, []string{"`" + k.Name + "`", k.Version, k.Summary})
	}
	table("Kinds of evaluation", "Asked with `pgbot evaluate` or the MCP tool of that name; see [evaluate.md](evaluate.md).", rows)

	rows = [][]string{{"Finding", "Severity", "Critical when", "Health category"}}
	for _, id := range slices.Sorted(slices.Values(findings.CatalogIDs())) {
		m, _ := findings.MetaFor(id)
		rows = append(rows, []string{fmt.Sprintf("[`%s`](findings/%s.md)", id, id), m.Severity, m.CriticalWhen, m.Category})
	}
	table("Findings", "Reported by `pgbot inspect`, and by `lint` for those that need only the schema.", rows)

	// These have no catalogue; their ids are read from the source.
	src, err := os.ReadFile("../../internal/schemasnap/diff.go")
	if err != nil {
		panic(err)
	}
	changes := map[string]bool{}
	for _, m := range regexp.MustCompile(`ID: +(?:[a-z]+\.Kind \+ "_|")([a-z0-9_]+)"`).FindAllStringSubmatch(string(src), -1) {
		id := m[1]
		if strings.Contains(m[0], ".Kind") {
			id = "<object>_" + id
		}
		changes[id] = true
	}
	rows = [][]string{{"Change"}}
	for _, id := range slices.Sorted(maps.Keys(changes)) {
		rows = append(rows, []string{"`" + id + "`"})
	}
	table("Schema changes", "Reported by `pgbot schema diff` and `schema compare`; `<object>` is table, view, matview or sequence.", rows)

	rows = [][]string{{"Advice", "What it says"}}
	for _, id := range slices.Sorted(maps.Keys(advice.Rules)) {
		rows = append(rows, []string{"`" + id + "`", advice.Rules[id]})
	}
	table("Advice", "Given by the four advisors, `pgbot advise --kind index`, `query`, `vacuum` and `plan`.", rows)

	rows = [][]string{{"Incident rule", "Title", "Severity", "Opens at", "Critical at", "For", "What it watches"}}
	for _, r := range incident.Defaults() {
		crit := "–"
		if r.Critical != nil {
			crit = fmt.Sprintf("%.10g", *r.Critical)
		}
		rows = append(rows, []string{"`" + r.Kind + "`", r.Title, r.Severity, fmt.Sprintf("%.10g %s", r.Threshold, r.Unit), crit, fmt.Sprintf("%d s", r.ForSeconds), r.Description})
	}
	table("Incident rules", "Evaluated by `pgbot monitor run`; the limits can be changed, see [configuration.md](configuration.md#incident-rules).", rows)

	rows = [][]string{{"Metric", "Unit", "Kind", "Split by"}}
	for _, name := range slices.Sorted(maps.Keys(telemetry.Metrics)) {
		m := telemetry.Metrics[name]
		rows = append(rows, []string{"`" + name + "`", strings.ReplaceAll(m.Unit, "_", " "), m.Kind, strings.Join(slices.Sorted(maps.Keys(m.Dims)), ", ")})
	}
	table("Metrics", "Collected over time by `pgbot monitor run`. Statements, waits, blocking, log events, plans and host values are kept as records beside them.", rows)
	return b.String()
}
