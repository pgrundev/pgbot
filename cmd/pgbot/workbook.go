package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/verifydoc"
	"github.com/pgrundev/pgbot/internal/workbook"
	"github.com/spf13/cobra"
)

// newWorkbookCmd edits workbook files. A workbook is data: nothing in it is ever
// run, and no command here connects to a database.
func newWorkbookCmd() *cobra.Command {
	var storePath string
	cmd := &cobra.Command{
		Use:   "workbook",
		Short: "Record one query's optimization: baseline, variants, plans, evidence (offline)",
		Long: "A workbook is one JSON file you can keep next to the code: the query, its baseline,\n" +
			"the variants you tried, their sanitized plans and timings, and how anybody knows a\n" +
			"variant still returns the same rows. A variant that returns other rows never wins,\n" +
			"however fast it is, and one nobody checked is not a winner either.\n\n" +
			"Nothing in a workbook is executed, and no command here connects to a database.",
	}
	cmd.PersistentFlags().StringVar(&storePath, "store", "", "baseline DB path (default: XDG state dir)")

	var title, sqlFile string
	var q workbook.Query
	create := &cobra.Command{
		Use: "create <file>", Short: "Start a workbook", Args: cobra.ExactArgs(1),
		Example: `  pgbot workbook create orders.workbook.json --title "Order lookup" --query-id 4711 --sql query.sql`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if sqlFile != "" {
				raw, err := readRegular(sqlFile, cmd.InOrStdin(), workbook.MaxBytes)
				if err != nil {
					return err
				}
				q.Text = string(raw)
			}
			w, err := workbook.New(title, q, time.Now())
			if err != nil {
				return usageError{err}
			}
			if err := saveWorkbook(args[0], w, false); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s (%s)\n", args[0], w.ID)
			return nil
		},
	}
	fl := create.Flags()
	fl.StringVar(&title, "title", "", "what this is about (required)")
	fl.StringVar(&sqlFile, "sql", "", "file with the statement; constants are removed")
	fl.StringVar(&q.QueryID, "query-id", "", "pg_stat_statements queryid")
	fl.StringVar(&q.Database, "database", "", "database name")
	fl.StringVar(&q.Fingerprint, "fingerprint", "", "pgbot fingerprint of the target")
	fl.IntVar(&q.VersionNum, "server-version", 0, "server_version_num, e.g. 170002")

	var v variantFlags
	add := &cobra.Command{
		Use:   "add-variant <file> <name>",
		Short: "Add a variant, or extend it (the name \"baseline\" is the reference)",
		Example: "  pgbot workbook add-variant wb.json baseline --plan before.json --median-ms 34.1 --runs 20\n" +
			"  pgbot workbook add-variant wb.json idx --verify-result result.json",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := openWorkbook(args[0], cmd.InOrStdin())
			if err != nil {
				return err
			}
			if err := v.apply(cmd, w, args[1], storePath); err != nil {
				return err
			}
			return saveWorkbook(args[0], w, true)
		},
	}
	v.register(add)

	var link workbook.Link
	note := &cobra.Command{
		Use: "note <file> [text]", Short: "Add a note or a link", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := openWorkbook(args[0], cmd.InOrStdin())
			if err != nil {
				return err
			}
			var l *workbook.Link
			if link.URL != "" {
				link.Title = firstNonEmpty(link.Title, link.URL)
				l = &link
			}
			if l == nil && argAt(args, 1) == "" {
				return usageErrf("give a text, or --link")
			}
			if err := w.Annotate(argAt(args, 1), l, time.Now()); err != nil {
				return usageError{err}
			}
			return saveWorkbook(args[0], w, true)
		},
	}
	note.Flags().StringVar(&link.URL, "link", "", "http(s) address to keep")
	note.Flags().StringVar(&link.Title, "link-title", "", "text for the link")

	var cmpJSON bool
	compare := &cobra.Command{
		Use: "compare <file>", Short: "Judge every variant against the baseline", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := openWorkbook(args[0], cmd.InOrStdin())
			if err != nil {
				return err
			}
			c := w.Compare()
			if cmpJSON {
				return writeDoc(cmd.OutOrStdout(), c)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "VARIANT\tSTANDING\tCHANGE\tRUNS\tWHY")
			for _, r := range c.Rows {
				change := "-"
				if r.ChangePct != nil {
					change = fmt.Sprintf("%+.1f%%", *r.ChangePct)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", r.Name, strings.ReplaceAll(r.Standing, "_", " "), change, r.Runs, r.Why)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "\nwinner: %s — %s\n", firstNonEmpty(c.Winner, "none"), c.Reason)
			return err
		},
	}
	compare.Flags().BoolVar(&cmpJSON, "json", false, "emit JSON")

	show := &cobra.Command{
		Use: "show <file>", Short: "Print a workbook as Markdown", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := openWorkbook(args[0], cmd.InOrStdin())
			if err == nil {
				_, err = io.WriteString(cmd.OutOrStdout(), w.Markdown())
			}
			return err
		},
	}

	var format, out string
	export := &cobra.Command{
		Use: "export <file|workbook-id>", Short: "Write a checked copy as Markdown or JSON", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := findWorkbook(args[0], storePath, cmd.InOrStdin())
			if err != nil {
				return err
			}
			var data []byte
			switch format {
			case "markdown":
				data = []byte(w.Markdown())
			case "json":
				if data, err = w.Encode(); err != nil {
					return err
				}
			default:
				return usageErrf("--format must be markdown or json")
			}
			return emit(cmd.OutOrStdout(), out, data)
		},
	}
	export.Flags().StringVar(&format, "format", "markdown", "markdown | json")
	export.Flags().StringVar(&out, "out", "", "new file to write (default: standard output)")

	imp := &cobra.Command{
		Use: "import <file|->", Short: "Check a workbook and keep a copy in the local store (for `list` and MCP)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w, err := openWorkbook(args[0], cmd.InOrStdin())
			if err != nil {
				return err
			}
			st, err := store.Open(storePath)
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.SaveWorkbook(w, time.Now()); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "stored %s: %s\n", w.ID, render.OneLine(w.Title, 100))
			return err
		},
	}
	list := &cobra.Command{
		Use: "list", Short: "List workbooks kept in the local store", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := store.Open(storePath)
			if err != nil {
				return err
			}
			defer st.Close()
			items, err := st.ListWorkbooks()
			if err != nil {
				return err
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no workbooks stored — add one with `pgbot workbook import <file>`")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "WORKBOOK\tUPDATED\tTITLE")
			for _, i := range items {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", i.ID, i.UpdatedAt.Format("2006-01-02 15:04"), render.OneLine(i.Title, 80))
			}
			return tw.Flush()
		},
	}
	cmd.AddCommand(create, add, note, compare, show, export, imp, list)
	return cmd
}

func openWorkbook(path string, in io.Reader) (*workbook.Workbook, error) {
	raw, err := readRegular(path, in, workbook.MaxBytes)
	if err != nil {
		return nil, err
	}
	w, err := workbook.Read(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return w, nil
}

// findWorkbook opens a file, or a stored copy when no such file exists.
func findWorkbook(arg, storePath string, in io.Reader) (*workbook.Workbook, error) {
	if _, err := os.Lstat(arg); arg == "-" || err == nil {
		return openWorkbook(arg, in)
	}
	st, err := store.Open(storePath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return st.GetWorkbook(arg)
}

func saveWorkbook(path string, w *workbook.Workbook, overwrite bool) error {
	data, err := w.Encode()
	if err != nil {
		return err
	}
	return writeRegular(path, data, overwrite)
}

type variantFlags struct {
	v                         workbook.Variant
	sqlFile, plan, result     string
	resultQuery, environment  string
	median, mean, p95, stddev float64
	runs                      int
}

func (f *variantFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVar(&f.v.Description, "description", "", "what is different")
	fl.StringVar(&f.sqlFile, "sql", "", "file with the rewrite or DDL; constants are removed")
	fl.StringVar(&f.plan, "plan", "", "plan file, or id of a stored plan")
	fl.StringVar(&f.v.Correctness, "correctness", "", "equivalent | different | unverified")
	fl.StringVar(&f.v.CorrectnessBasis, "correctness-basis", "", "how that is known")
	fl.IntVar(&f.runs, "runs", 0, "how many timed runs the numbers rest on")
	fl.Float64Var(&f.median, "median-ms", 0, "median time per run")
	fl.Float64Var(&f.mean, "mean-ms", 0, "mean time per run")
	fl.Float64Var(&f.p95, "p95-ms", 0, "95th percentile")
	fl.Float64Var(&f.stddev, "stddev-ms", 0, "standard deviation")
	fl.StringVar(&f.environment, "environment", "", "where it was measured")
	fl.StringVar(&f.result, "verify-result", "", "take measurements and correctness from this runner result")
	fl.StringVar(&f.resultQuery, "verify-query", "", "query id inside the result (default: its only target)")
}

func (f *variantFlags) apply(cmd *cobra.Command, w *workbook.Workbook, name, storePath string) error {
	v := f.v
	v.Name = name
	if f.sqlFile != "" {
		raw, err := readRegular(f.sqlFile, cmd.InOrStdin(), workbook.MaxBytes)
		if err != nil {
			return err
		}
		v.SQL = string(raw)
	}
	if f.plan != "" {
		ds, err := loadPlans(storePath, "", cmd.InOrStdin(), f.plan)
		if err != nil {
			return err
		}
		v.Plan = ds[0]
	}
	now := time.Now().UTC().Truncate(time.Second)
	m := workbook.Measurement{At: now, Source: "manual", Runs: f.runs, Environment: f.environment}
	for flag, dst := range map[string]**float64{"median-ms": &m.MedianMS, "mean-ms": &m.MeanMS, "p95-ms": &m.P95MS, "stddev-ms": &m.StddevMS} {
		if cmd.Flags().Changed(flag) {
			x, _ := cmd.Flags().GetFloat64(flag)
			*dst = &x
		}
	}
	measured := m.MedianMS != nil || m.MeanMS != nil || m.P95MS != nil
	if measured && f.runs < 1 {
		return usageErrf("--runs is required with timings")
	}
	switch {
	case f.result != "" && (measured || v.Correctness != ""):
		return usageErrf("--verify-result already carries timings and correctness")
	case f.result != "":
		if name == workbook.BaselineName {
			return usageErrf("give the variant's name; the result's control becomes the baseline measurement")
		}
		return f.fromResult(cmd, w, v, now)
	case measured:
		v.Measurements = []workbook.Measurement{m}
	case v.Plan != nil && v.Plan.Mode == plan.ModeExecuted && v.Plan.DurationMS != nil:
		v.Measurements = []workbook.Measurement{{At: v.Plan.ObservedAt, Source: "plan", Runs: 1, MeanMS: v.Plan.DurationMS, Environment: f.environment}}
	}
	if err := w.Put(v, now); err != nil {
		return usageError{err}
	}
	return nil
}

// fromResult records both sides of a runner's experiment: they were timed
// together, so each is only comparable with the other.
func (f *variantFlags) fromResult(cmd *cobra.Command, w *workbook.Workbook, v workbook.Variant, now time.Time) error {
	raw, err := readRegular(f.result, cmd.InOrStdin(), verifydoc.MaxBytes)
	if err != nil {
		return err
	}
	r, _, err := verifydoc.ReadResult(raw, verifydoc.ReadOptions{})
	if err != nil {
		return err
	}
	var hits []verifydoc.Query
	for _, q := range r.Queries {
		if f.resultQuery == q.ID || f.resultQuery == "" && q.Role == "target" {
			hits = append(hits, q)
		}
	}
	if len(hits) != 1 {
		return usageErrf("the result has %d matching queries; name one with --verify-query", len(hits))
	}
	q := hits[0]
	side := func(s verifydoc.Side) []workbook.Measurement {
		return []workbook.Measurement{{At: r.FinishedAt, Source: "verify_result", Runs: s.Calls, MedianMS: s.MedianMS, P95MS: s.P95MS,
			StddevMS: s.StddevMS, SharedBlocks: s.SharedBlocks, ResultDigest: r.Provenance.Digest,
			Environment: firstNonEmpty(f.environment, r.Manifest.Provider+" copy of "+r.Manifest.Snapshot+", PostgreSQL "+r.Manifest.PostgresVersion)}}
	}
	switch q.Correctness {
	case "identical":
		v.Correctness, v.CorrectnessBasis = workbook.Equivalent, "runner job "+r.JobID+" compared the returned rows"
	case "different":
		v.Correctness, v.CorrectnessBasis = workbook.Different, "runner job "+r.JobID+" got different rows"
	default:
		v.Correctness = workbook.Unverified
	}
	v.Measurements = side(q.Candidate)
	if err := w.Put(workbook.Variant{Name: workbook.BaselineName, Measurements: side(q.Control)}, now); err != nil {
		return err
	}
	return w.Put(v, now)
}
