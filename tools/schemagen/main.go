// Command schemagen generates the JSON Schema for pgbot's public JSON contracts
// from the Go types themselves — a hand-written schema drifts the moment a field
// is added, so this is the single source. Run `go run ./tools/schemagen`; the
// committed output under schema/ is diffed against a fresh generation by
// TestSchema_matchesModel (the CI drift guard, B7-2 DoD 10).
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/verifydoc"
	"github.com/pgrundev/pgbot/internal/workbook"
)

func main() {
	dir := "schema"
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	writes := []struct {
		name string
		blob []byte
	}{
		{fmt.Sprintf("pgbot-context-%s.json", model.SchemaVersion), model.ContextSchema()},
		{fmt.Sprintf("pgbot-advise-%s.json", advisor.SchemaVersion), advisor.ReportSchema()},
		{fmt.Sprintf("pgbot-analyze-input-%s.json", analysis.SchemaVersion), analysis.InputSchema()},
		{fmt.Sprintf("pgbot-analysis-%s.json", analysis.SchemaVersion), analysis.ReportSchema()},
		{fmt.Sprintf("pgbot-query-analysis-%s.json", analysis.TopVersion), analysis.TopSchema()},
		{fmt.Sprintf("pgbot-plan-%s.json", plan.DocumentVersion), plan.Schema()},
		{fmt.Sprintf("pgbot-workbook-%s.json", workbook.SchemaVersion), workbook.Schema()},
		{fmt.Sprintf("pgbot-verify-request-%s.json", verifydoc.RequestVersion), verifydoc.RequestSchema()},
		{fmt.Sprintf("pgbot-verify-result-%s.json", verifydoc.ResultVersion), verifydoc.ResultSchema()},
	}
	for _, w := range writes {
		p := filepath.Join(dir, w.name)
		if err := os.WriteFile(p, w.blob, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("wrote", p)
	}

	// The findings-catalogue index is generated from the same catalog the pages
	// are checked against, so it can't drift.
	idx := filepath.Join("docs", "findings", "README.md")
	if err := os.WriteFile(idx, findings.CatalogIndexMarkdown(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("wrote", idx)
}
