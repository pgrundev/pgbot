package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/spf13/cobra"
)

// deepFlags belong to `advise --kind`; plain `advise` keeps its old behaviour.
type deepFlags struct {
	kind      string
	noStore   bool
	storePath string
	history   string
	since     time.Duration
	config    string
	// readHistory uses local history without adding to it (MCP). It implies noStore.
	readHistory bool
}

func (d *deepFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVar(&d.kind, "kind", "", "run the wider advisors: "+strings.Join(analysis.Kinds, "|"))
	fl.BoolVar(&d.noStore, "no-store", false, "with --kind: do not read or write the local store, nor read the monitor history (no comparison, no states)")
	fl.StringVar(&d.storePath, "store", "", "with --kind: baseline DB path (default: XDG state dir)")
	fl.StringVar(&d.history, "history", "", "with --kind: history file of `pgbot monitor run` (default ~/.local/state/pgbot/history.db)")
	fl.DurationVar(&d.since, "since", time.Duration(analysis.WindowDefaults.LengthSeconds)*time.Second, "with --kind: how long the recent period is that queries are judged on; the time before it is the baseline")
	fl.StringVar(&d.config, "config", "", "with --kind: path to .pgbot.toml")
}

func (d *deepFlags) changed(cmd *cobra.Command) string {
	for _, name := range []string{"no-store", "store", "history", "since", "config"} {
		if cmd.Flags().Changed(name) {
			return name
		}
	}
	return ""
}

func runAdviseKind(cmd *cobra.Command, args []string, f adviseFlags) error {
	if !slices.Contains(analysis.Kinds, f.deep.kind) {
		return usageErrf("--kind must be %s, got %q", strings.Join(analysis.Kinds, "|"), f.deep.kind)
	}
	connString := firstNonEmpty(argAt(args, 0), os.Getenv("DATABASE_URL"), os.Getenv("PGBOT_DATABASE_URL"), pgServiceFallback())
	if connString == "" {
		return fmt.Errorf("no connection string (pass one or set $DATABASE_URL)")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), f.timeout)
	defer cancel()
	r, err := adviseKind(ctx, connString, f)
	if err != nil {
		return err
	}
	if f.json {
		return writeDoc(cmd.OutOrStdout(), r)
	}
	return render.Analysis(cmd.OutOrStdout(), r, useColor(f.noColor), terminalWidth())
}

// adviseKind collects once, asks the planner about indexes when it can, and
// runs the advisors. Shared by the command and the MCP `advise` tool.
func adviseKind(ctx context.Context, connString string, f adviseFlags) (*analysis.Report, error) {
	r, _, err := adviseEvidence(ctx, connString, f)
	return r, err
}

// adviseEvidence is adviseKind, and returns what the advisors judged as well.
func adviseEvidence(ctx context.Context, connString string, f adviseFlags) (*analysis.Report, analysis.Evidence, error) {
	c, _, err := gather(ctx, connString, inspectFlags{interval: time.Second, timeout: f.timeout,
		noStore: f.deep.noStore, storePath: f.deep.storePath, config: f.deep.config, noHistory: true})
	ev := analysis.Evidence{Snapshot: c}
	if err != nil {
		return nil, ev, err
	}
	var notes []string
	if f.deep.kind == "all" || f.deep.kind == advice.AdvisorIndex {
		const only = ", so proposals rest on workload statistics only"
		switch res, err := adviseRun(ctx, connString, f.top, f.minImprovement); {
		case err != nil: // the statistics-only advice still stands
			ev.PlannerNote = "the planner check failed (" + err.Error() + ")" + only
		case res.Reason != "":
			ev.PlannerNote = "no planner check" + only + " — " + res.Reason
		default:
			ev.Validated, ev.Planned, ev.Unplanned = analysis.FromPlanner(c, res.Recs), res.Stats.PlannedIDs, res.Stats.Unplanned
			ev.Stale = res.Stats.StaleIDs
			if n := res.Stats.SkippedStaleStats; n > 0 {
				notes = append(notes, fmt.Sprintf("index: %d candidate(s) skipped because the table's statistics are stale; run ANALYZE first", n))
			}
		}
	}
	if f.deep.noStore && !f.deep.readHistory {
		r := analysis.Analyze(ev, f.deep.kind)
		r.Notes = append(r.Notes, notes...)
		return r, ev, nil
	}
	st, err := store.Open(f.deep.storePath)
	if err != nil {
		return nil, ev, fmt.Errorf("local store: %w (use --no-store to run without history)", err)
	}
	defer st.Close()
	stored, err := storedWindows(st, c, f.deep.since)
	if err != nil {
		return nil, ev, err
	}
	collected := readHistoryWindows(f.deep.history, c, f.deep.since, stored)
	ev.Windows = collected.windows
	if collected.note != "" && (f.deep.kind == "all" || f.deep.kind == advice.AdvisorQuery) {
		notes = append(notes, "query: "+collected.note)
	}
	if ev.Plans, err = st.PlansFor(c.Fingerprint); err != nil {
		return nil, ev, err
	}
	ev.Plans = append(ev.Plans, collected.plans...)
	ev.PlanFlags = planFlags(f.deep.storePath, f.deep.history)
	if ev.Dismissed, err = st.DismissedAdvice(c.Fingerprint); err != nil {
		return nil, ev, err
	}
	r := analysis.Analyze(ev, f.deep.kind)
	r.Notes = append(r.Notes, notes...)
	if f.deep.readHistory {
		return r, ev, nil
	}
	r.States, err = st.SyncAdvice(c.Fingerprint, c.CollectedAt, r.Advice, r.Evaluated(c))
	return r, ev, err
}

// storedWindows compares the time since the chosen earlier run with the period
// of about the same length before it.
func storedWindows(st *store.Store, c *model.Context, since time.Duration) (*analysis.WindowPair, error) {
	prev, err := st.Previous(c.Fingerprint, c.CollectedAt, max(since, time.Second))
	if err != nil || prev == nil {
		if err == nil {
			return &analysis.WindowPair{Unavailable: fmt.Sprintf("no earlier run at least %s old to compare with", since)}, nil
		}
		return nil, err
	}
	older, err := st.Previous(c.Fingerprint, prev.CollectedAt, max(c.CollectedAt.Sub(prev.CollectedAt), time.Second))
	if err != nil {
		return nil, err
	}
	var oc *model.Context
	if older != nil {
		oc = older.Context
	}
	return analysis.WindowsFromSnapshots(oc, prev.Context, c), nil
}

func writeDoc(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// addAdviceStateCmds adds list/show/dismiss/reopen, which read and write only
// the local store.
func addAdviceStateCmds(parent *cobra.Command) {
	var storePath, fingerprint string
	common := func(c *cobra.Command) *cobra.Command {
		c.Flags().StringVar(&storePath, "store", "", "baseline DB path (default: XDG state dir)")
		c.Flags().StringVar(&fingerprint, "fingerprint", "", "which database (fingerprint or unique prefix)")
		parent.AddCommand(c)
		return c
	}
	with := func(fn func(st *store.Store, fp string) error) error {
		st, err := store.Open(storePath)
		if err != nil {
			return err
		}
		defer st.Close()
		fp, err := st.ResolveFingerprint(fingerprint)
		if err != nil {
			return err
		}
		return fn(st, fp)
	}

	var all, asJSON bool
	list := common(&cobra.Command{
		Use: "list", Short: "List stored recommendations and their state", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return with(func(st *store.Store, fp string) error {
				rs, err := st.ListAdvice(fp, all, 500)
				if err != nil {
					return err
				}
				if asJSON {
					return writeDoc(cmd.OutOrStdout(), rs)
				}
				if len(rs) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "nothing stored — run `pgbot advise --kind all` first")
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATE\tSEVERITY\tRULE\tLAST SEEN\tTITLE")
				for _, r := range rs {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Advice.ID, r.State, r.Advice.Severity, r.Advice.Rule,
						r.LastSeen.Format("2006-01-02 15:04"), render.Plain(r.Advice.Title))
				}
				return tw.Flush()
			})
		},
	})
	list.Flags().BoolVar(&all, "all", false, "include dismissed and resolved recommendations")
	list.Flags().BoolVar(&asJSON, "json", false, "emit JSON")

	var showJSON bool
	show := common(&cobra.Command{
		Use: "show <advice-id>", Short: "Show one stored recommendation in full", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return with(func(st *store.Store, fp string) error {
				r, err := st.GetAdvice(fp, args[0])
				if err != nil {
					return err
				}
				if showJSON {
					return writeDoc(cmd.OutOrStdout(), r)
				}
				return render.OneAdvice(cmd.OutOrStdout(), r.Advice, r.State, useColor(false), terminalWidth())
			})
		},
	})
	show.Flags().BoolVar(&showJSON, "json", false, "emit JSON")

	var reason string
	set := func(use, short, state string) *cobra.Command {
		return common(&cobra.Command{
			Use: use + " <advice-id>", Short: short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if state == advice.StateDismissed && strings.TrimSpace(reason) == "" {
					return usageErrf("--reason is required, so the next reader knows why")
				}
				return with(func(st *store.Store, fp string) error {
					r, err := st.SetAdviceState(fp, args[0], state, reason, time.Now())
					if err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%s is now %s: %s\n", r.Advice.ID, r.State, render.Plain(r.Advice.Title))
					return nil
				})
			},
		})
	}
	set("dismiss", "Set a recommendation aside until it gets more severe", advice.StateDismissed).
		Flags().StringVar(&reason, "reason", "", "why (required)")
	set("reopen", "Bring a dismissed recommendation back", advice.StateReopened)
}

func newAnalyzeCmd() *cobra.Command {
	var stdin bool
	cmd := &cobra.Command{
		Use:   "analyze --stdin",
		Short: "Run the analyzers on an evidence document (no database, no local store)",
		Long: "Reads one versioned JSON document from standard input and prints the findings and\n" +
			"advice PGBot computes from it, with exactly the code `inspect` and `advise` use:\n\n" +
			"  {\"analyze_schema_version\": \"1.0.0\",\n" +
			"   \"snapshot\": <pgbot inspect --json>,\n" +
			"   \"previous_snapshot\": <an earlier one>,          optional\n" +
			"   \"query_windows\": {\"baseline\": …, \"current\": …},  optional\n" +
			"   \"plans\": [<plan records>],                      optional\n" +
			"   \"kind\": \"all\"}                                   optional\n\n" +
			"It opens no connection, reads no configuration and keeps nothing. Names of roles,\n" +
			"applications and standbys and the constants in index definitions are numbered in\n" +
			"the answer, as `monitor run` numbers them before sending. The schemas are\n" +
			"schema/pgbot-analyze-input-*.json and schema/pgbot-analysis-*.json.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !stdin {
				return usageErrf("pass --stdin and pipe the document in")
			}
			in, ev, err := analysis.ReadInput(cmd.InOrStdin())
			if errors.Is(err, analysis.ErrInput) {
				return usageError{err}
			}
			if err != nil {
				return err
			}
			return writeDoc(cmd.OutOrStdout(), analysis.AnalyzeInput(in, ev))
		},
	}
	cmd.Flags().BoolVar(&stdin, "stdin", false, "read the document from standard input")
	return cmd
}
