package main

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/spf13/cobra"
)

// newPlanCmd keeps captured plans: import, list, show, diff. None of them
// connects to a database, and none of them runs a query.
func newPlanCmd() *cobra.Command {
	var storePath, historyPath, fingerprint string
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Import, show and compare captured query plans (offline)",
		Long: "Works on plans you already have: EXPLAIN (FORMAT JSON) output, or the JSON that\n" +
			"auto_explain logs. Import removes constants, parameter values and comments before\n" +
			"anything is stored. No command here connects to a database or runs a query.\n\n" +
			"To plan a query without running it, use `pgbot sql explain`.",
	}
	cmd.PersistentFlags().StringVar(&storePath, "store", "", "baseline DB path (default: XDG state dir)")
	cmd.PersistentFlags().StringVar(&historyPath, "history", "", "history file of `pgbot monitor run`, where show and diff also look for a plan id")

	var f planImportFlags
	imp := &cobra.Command{
		Use:   "import <file|->",
		Short: "Sanitize and store one plan",
		Example: "  psql -XAtf explain.sql | pgbot plan import - --query-id 4711\n" +
			"  pgbot plan import plan.json --server-version 170002",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := f.read(args[0], cmd.InOrStdin())
			if err != nil {
				return err
			}
			if f.asJSON {
				defer func() { _ = writeDoc(cmd.OutOrStdout(), d) }()
			}
			if f.noStore {
				if !f.asJSON {
					fmt.Fprint(cmd.OutOrStdout(), planText(d))
				}
				return nil
			}
			st, err := store.Open(storePath)
			if err != nil {
				return err
			}
			defer st.Close()
			fp, err := st.ResolveFingerprint(fingerprint)
			if err != nil {
				return err
			}
			fresh, err := st.SavePlan(fp, d, time.Now())
			if err != nil || f.asJSON {
				return err
			}
			word := "already stored"
			if fresh {
				word = "stored"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s plan %s (%s, structure %s)\n", word, d.PlanID, d.Mode, d.StructureHash)
			if d.Removed > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "left out %d field(s) that can hold data or that pgbot does not know\n", d.Removed)
			}
			if d.QueryID == "" {
				fmt.Fprintln(cmd.OutOrStdout(), "no query id: pass --query-id to link the plan to a statement")
			}
			return nil
		},
	}
	imp.Flags().StringVar(&f.queryID, "query-id", "", "pg_stat_statements queryid the plan belongs to")
	imp.Flags().IntVar(&f.version, "server-version", 0, "server_version_num of the server that made it, e.g. 170002")
	imp.Flags().StringVar(&f.at, "at", "", "when the plan was captured, RFC 3339 (default: now)")
	imp.Flags().StringVar(&fingerprint, "fingerprint", "", "target the plan belongs to (fingerprint or unique prefix)")
	imp.Flags().BoolVar(&f.noStore, "no-store", false, "print the sanitized plan and keep nothing")
	imp.Flags().BoolVar(&f.asJSON, "json", false, "print the sanitized document")

	var queryID string
	var listJSON bool
	var limit int
	list := &cobra.Command{
		Use: "list", Short: "List stored plans, newest first", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 1000 {
				return usageErrf("--limit must be from 1 to 1000")
			}
			st, err := store.Open(storePath)
			if err != nil {
				return err
			}
			defer st.Close()
			fp, err := st.ResolveFingerprint(fingerprint)
			if err != nil {
				return err
			}
			items, err := st.ListPlans(fp, queryID, limit)
			if err != nil {
				return err
			}
			if listJSON {
				if items == nil {
					items = []store.PlanItem{}
				}
				return writeDoc(cmd.OutOrStdout(), items)
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no plans stored — add one with `pgbot plan import <file>`")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "PLAN\tOBSERVED\tMODE\tSTRUCTURE\tQUERY ID\tQUERY")
			for _, p := range items {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.PlanID, p.ObservedAt.Format("2006-01-02 15:04"), p.Mode,
					p.StructureHash, firstNonEmpty(p.QueryID, "-"), render.OneLine(p.Query, 60))
			}
			return tw.Flush()
		},
	}
	list.Flags().StringVar(&queryID, "query-id", "", "only this statement")
	list.Flags().StringVar(&fingerprint, "fingerprint", "", "only this target")
	list.Flags().IntVar(&limit, "limit", 50, "most rows to print")
	list.Flags().BoolVar(&listJSON, "json", false, "emit JSON")

	var showJSON bool
	show := &cobra.Command{
		Use: "show <plan-id|file>", Short: "Show one plan as a tree", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ds, err := loadPlans(storePath, historyPath, cmd.InOrStdin(), args...)
			if err != nil {
				return err
			}
			if showJSON {
				return writeDoc(cmd.OutOrStdout(), ds[0])
			}
			_, err = io.WriteString(cmd.OutOrStdout(), planText(ds[0]))
			return err
		},
	}
	show.Flags().BoolVar(&showJSON, "json", false, "emit the sanitized document")

	var diffAsJSON bool
	dif := &cobra.Command{
		Use: "diff <before> <after>", Short: "Compare two plans: structure, estimates, work and time",
		Long: "Each side is a stored plan id (or unique prefix) or a file. The result says whether\n" +
			"the structure changed, only the time changed, or the evidence to tell is missing.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ds, err := loadPlans(storePath, historyPath, cmd.InOrStdin(), args...)
			if err != nil {
				return err
			}
			d := plan.Compare(ds[0], ds[1])
			if diffAsJSON {
				return writeDoc(cmd.OutOrStdout(), d)
			}
			_, err = io.WriteString(cmd.OutOrStdout(), planDiffText(d))
			return err
		},
	}
	dif.Flags().BoolVar(&diffAsJSON, "json", false, "emit JSON")

	cmd.AddCommand(imp, list, show, dif)
	return cmd
}

type planImportFlags struct {
	queryID, at     string
	version         int
	noStore, asJSON bool
}

func (f planImportFlags) read(path string, in io.Reader) (*plan.Document, error) {
	at := time.Now()
	if f.at != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, f.at); err != nil {
			return nil, usageErrf("--at must be an RFC 3339 time such as 2026-01-31T14:00:00Z")
		}
	}
	if _, err := strconv.ParseInt(f.queryID, 10, 64); f.queryID != "" && err != nil {
		return nil, usageErrf("--query-id must be the number pg_stat_statements shows")
	}
	raw, err := readRegular(path, in, plan.MaxInputBytes)
	if err != nil {
		return nil, err
	}
	return parsePlan(raw, plan.ImportOptions{ObservedAt: at, QueryID: f.queryID, VersionNum: f.version})
}

// parsePlan accepts PostgreSQL's JSON and PGBot's own sanitized document.
func parsePlan(raw []byte, opt plan.ImportOptions) (*plan.Document, error) {
	if d, err := plan.DecodeDocument(raw); err == nil {
		return d, nil
	} else if strings.Contains(string(raw), `"plan_schema_version"`) {
		return nil, err
	}
	return plan.Import(raw, opt)
}

var rePlanID = regexp.MustCompile(`^plan_[0-9a-f]+$`)

// loadPlans resolves each argument: plan_… is looked up among the imported plans,
// then among those `pgbot monitor run` captured; anything else is a file.
func loadPlans(storePath, historyPath string, in io.Reader, args ...string) ([]*plan.Document, error) {
	out := make([]*plan.Document, len(args))
	var st *store.Store
	for i, a := range args {
		var err error
		if !rePlanID.MatchString(a) {
			if out[i], err = (planImportFlags{}).read(a, in); err != nil {
				return nil, fmt.Errorf("%s: %w", a, err)
			}
			continue
		}
		if st == nil {
			if st, err = store.Open(storePath); err != nil {
				return nil, err
			}
			defer st.Close()
		}
		if out[i], err = findPlan(st, historyPath, a); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func findPlan(st *store.Store, historyPath, id string) (*plan.Document, error) {
	d, err := st.GetPlan(id)
	if errors.Is(err, store.ErrNotFound) {
		if h, herr := historyPlan(historyPath, id); h != nil || herr != nil {
			return h, herr
		}
		err = fmt.Errorf("plan %q: %w (pgbot plan list and pgbot history plans show what is stored)", id, store.ErrNotFound)
	}
	return d, err
}

func planText(d *plan.Document) string {
	var b strings.Builder
	kind := "estimated: the planner's guesses, nothing was measured"
	if d.Mode == plan.ModeExecuted {
		kind = "executed: the statement ran while this was recorded"
	}
	fmt.Fprintf(&b, "plan %s · %s\n", d.PlanID, kind)
	fmt.Fprintf(&b, "structure %s · observed %s · source %s", d.StructureHash, d.ObservedAt.Format("2006-01-02 15:04 MST"), d.Source)
	if d.QueryID != "" {
		fmt.Fprintf(&b, " · query %s", d.QueryID)
	}
	b.WriteString("\n")
	if d.DurationMS != nil {
		fmt.Fprintf(&b, "duration %.3f ms\n", *d.DurationMS)
	}
	if d.Query != "" {
		fmt.Fprintf(&b, "query %s\n", render.OneLine(d.Query, 200))
	}
	fmt.Fprintf(&b, "\n%s", d.Tree())
	if obs := d.Observations(); len(obs) > 0 {
		b.WriteString("\n")
		for _, o := range obs {
			fmt.Fprintf(&b, "● %s\n  → %s\n", o.Title, o.Next)
		}
	}
	return b.String()
}

func planDiffText(d *plan.Diff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", map[string]string{
		plan.DiffStructure: "structure changed", plan.DiffTiming: "same structure, different time",
		plan.DiffSame: "no meaningful change", plan.DiffUnknown: "same structure, time not comparable",
	}[d.Result], d.Before+" → "+d.After)
	if d.SameQuery != nil && !*d.SameQuery {
		b.WriteString("the two plans carry different query ids\n")
	}
	if p := d.DurationMS; p != nil {
		fmt.Fprintf(&b, "duration: %.3f ms → %.3f ms\n", p.Before, p.After)
	}
	if len(d.Changes) > 0 {
		b.WriteString("\n")
		tw := tabwriter.NewWriter(&b, 0, 2, 2, ' ', 0)
		for _, c := range d.Changes {
			fmt.Fprintf(tw, "  %s\t%s\t%s → %s\n", c.Aspect, firstNonEmpty(c.Object, "-"), firstNonEmpty(c.Before, "none"), firstNonEmpty(c.After, "none"))
		}
		_ = tw.Flush()
	}
	for _, m := range d.Missing {
		fmt.Fprintf(&b, "\nnot compared: %s", m)
	}
	fmt.Fprintf(&b, "\n%s\n", d.Caution)
	return b.String()
}
