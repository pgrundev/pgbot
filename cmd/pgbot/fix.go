package main

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/mask"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// fixDoc is what `pgbot fix … --json` prints.
type fixDoc struct {
	SchemaVersion string        `json:"fix_schema_version"`
	Target        string        `json:"target"`
	Fixes         []history.Fix `json:"fixes"`
}

const fixSchemaVersion = "1.0.0"

// newFixCmd — `pgbot fix`: what was done about a problem, and whether it helped.
func newFixCmd() *cobra.Command {
	var path, target string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "fix",
		Short: "Record what was done about a problem, and see whether it helped in production",
		Long: `Keeps fixes in the local history file; it never connects to a database and never
changes one. ` + "`pgbot monitor run`" + ` judges an applied fix after 1 hour, 24 hours and
7 days: it compares the statements the fix was for with the same time before the change,
and says confirmed, no_change, worse or inconclusive.`,
	}
	pf := cmd.PersistentFlags()
	pf.StringVar(&path, "history", "", "history file (default ~/.local/state/pgbot/history.db)")
	pf.StringVar(&target, "target", "", "target fingerprint, when the file holds several databases")
	pf.BoolVar(&asJSON, "json", false, "emit the versioned document")

	// with opens the history for one command and prints the fixes it returns.
	with := func(cmd *cobra.Command, do func(s *history.Store, target string) ([]history.Fix, error), text func(io.Writer, []history.Fix)) error {
		s, err := history.OpenExisting(path)
		if err != nil {
			return err
		}
		defer s.Close() //nolint:errcheck // every change is already committed
		t, err := s.Target(target)
		if err != nil {
			return err
		}
		fixes, err := do(s, t.Fingerprint)
		if errors.Is(err, outcome.ErrFix) {
			return usageError{err}
		}
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(cmd.OutOrStdout(), fixDoc{SchemaVersion: fixSchemaVersion, Target: t.Fingerprint, Fixes: fixes})
		}
		text(cmd.OutOrStdout(), fixes)
		return nil
	}

	var in struct {
		kind, object, table, incident, recommendation string
		queries                                       []string
	}
	var when fixTime
	add := &cobra.Command{
		Use:   "add",
		Short: "Record a fix, proposed or already applied",
		Long: `Records a fix. Without --at it is proposed. A proposed index or setting that names its
object is marked applied when an inspection of ` + "`pgbot monitor run`" + ` sees it.`,
		Example: `  pgbot fix add --kind create_index --object public.orders.orders_customer_idx --query 4711
  pgbot fix add --kind rewrite --query 4711=4712 --at now --by ci
  pgbot fix add --kind set_config --object work_mem --query 4711 --incident query_regression`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f := outcome.Fix{ID: "fix_" + sampler.NewID()[:12], Kind: in.kind, Object: in.object, Table: in.table, RecommendationID: in.recommendation, State: outcome.StateProposed}
			if err := fixNames(&f, in.queries); err != nil {
				return err
			}
			if err := when.apply(&f, time.Now()); err != nil {
				return err
			}
			return with(cmd, func(s *history.Store, target string) ([]history.Fix, error) {
				if in.incident != "" {
					kind, key, _ := strings.Cut(in.incident, "/")
					ref, err := s.FindIncident(target, kind, key)
					if err != nil {
						return nil, err
					}
					f.Incident = ref
				}
				if err := s.AddFix(target, f); err != nil {
					return nil, err
				}
				return oneFix(s.Fix(target, f.ID))
			}, func(w io.Writer, fixes []history.Fix) {
				fmt.Fprintf(w, "%s %s\n", fixes[0].ID, fixes[0].State)
			})
		},
	}
	fl := add.Flags()
	fl.StringVar(&in.kind, "kind", "", "what was changed: "+strings.Join(outcome.Kinds, ", "))
	fl.StringVar(&in.object, "object", "", "the index as schema.table.index, the table, or the setting")
	fl.StringVar(&in.table, "table", "", "schema.table the change belongs to, when the object does not say it")
	fl.StringSliceVar(&in.queries, "query", nil, "id of a statement it is meant to help; OLD=NEW when it was rewritten; can be repeated")
	fl.StringVar(&in.incident, "incident", "", "the incident it is for: KIND or KIND/KEY, the newest episode")
	fl.StringVar(&in.recommendation, "recommendation", "", "id of the recommendation it carries out (adv_…)")
	when.register(add)

	var marked fixTime
	mark := &cobra.Command{
		Use:   "mark <id> applied|verified",
		Short: "Say that a fix was applied, and when, or that it was tested on a branch",
		Long: `Marks a fix. For applied, --at is when the change was in effect (default now). A
different time for a fix that was applied already starts its checks again.`,
		Example: `  pgbot fix mark fix_0123456789ab applied --at 2026-03-01T12:00:00Z --by ci
  pgbot fix mark fix_0123456789ab verified`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			state := args[1]
			if state != outcome.StateApplied && state != outcome.StateVerified {
				return usageErrf("unknown state %q (valid: applied, verified)", state)
			}
			if state == outcome.StateVerified && (marked.at != "" || marked.began != "") {
				return usageErrf("--at and --began-at belong to applied")
			}
			if state == outcome.StateApplied && marked.at == "" {
				marked.at = "now"
			}
			return with(cmd, func(s *history.Store, target string) ([]history.Fix, error) {
				if _, err := s.ChangeFix(target, args[0], func(f *history.Fix) error {
					if state == outcome.StateVerified {
						if f.AppliedAt != nil {
							return usageErrf("%s is applied already", f.ID)
						}
						f.State = state
						return nil
					}
					return marked.apply(&f.Fix, time.Now())
				}); err != nil {
					return nil, err
				}
				return oneFix(s.Fix(target, args[0]))
			}, func(w io.Writer, fixes []history.Fix) {
				fmt.Fprintf(w, "%s %s\n", fixes[0].ID, fixes[0].State)
			})
		},
	}
	marked.register(mark)

	cmd.AddCommand(add, mark, &cobra.Command{
		Use:   "list",
		Short: "List fixes with their state and newest verdict",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return with(cmd, func(s *history.Store, target string) ([]history.Fix, error) { return s.Fixes(target) }, writeFixes)
		},
	}, &cobra.Command{
		Use:   "show <id>",
		Short: "Show one fix: every check with its numbers, reasons and what else changed",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return with(cmd, func(s *history.Store, target string) ([]history.Fix, error) { return oneFix(s.Fix(target, args[0])) },
				func(w io.Writer, fixes []history.Fix) { writeFix(w, &fixes[0], time.Now()) })
		},
	})
	return cmd
}

func oneFix(f *history.Fix, err error) ([]history.Fix, error) {
	if err != nil {
		return nil, err
	}
	return []history.Fix{*f}, nil
}

// fixTime are the flags that say when a fix was applied.
type fixTime struct{ at, began, by string }

func (t *fixTime) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVar(&t.at, "at", "", "when the change was in effect: now, RFC 3339, or \"2006-01-02 15:04\" in UTC")
	fl.StringVar(&t.began, "began-at", "", "when it began, if it took long, as an index build does")
	fl.StringVar(&t.by, "by", outcome.SourceUser, "who says so: user or ci")
}

func (t *fixTime) apply(f *outcome.Fix, now time.Time) error {
	if t.by != outcome.SourceUser && t.by != outcome.SourceCI {
		return usageErrf("unknown --by %q (valid: user, ci)", t.by)
	}
	if t.at == "" {
		if t.began != "" {
			return usageErrf("--began-at needs --at")
		}
		return nil
	}
	now = now.UTC().Truncate(time.Second)
	at := now
	var err error
	if t.at != "now" {
		if at, err = parseMoment("--at", t.at); err != nil {
			return err
		}
	}
	if at.After(now.Add(time.Minute)) {
		return usageErrf("--at %q is in the future", t.at)
	}
	f.State, f.AppliedAt, f.BeganAt, f.AppliedSource = outcome.StateApplied, &at, nil, t.by
	if t.began != "" {
		began, err := parseMoment("--began-at", t.began)
		if err != nil {
			return err
		}
		if began.After(at) {
			return usageErrf("--began-at is later than --at")
		}
		f.BeganAt = &began
	}
	return nil
}

var (
	// Names only: SQL, and the values in it, have no place in the record.
	fixObject  = regexp.MustCompile(`^[^\s'";()=<>]{1,256}$`)
	fixQuery   = regexp.MustCompile(`^-?[0-9]{1,20}$`)
	fixAdvice  = regexp.MustCompile(`^adv_[0-9a-f]{16}$`)
	fixTableID = regexp.MustCompile(`^[^.]+\.[^.]+$`)
)

// fixNames checks what names the fix and splits the pairs of query ids.
func fixNames(f *outcome.Fix, queries []string) error {
	if !slices.Contains(outcome.Kinds, f.Kind) {
		return usageErrf("unknown --kind %q (valid: %s)", f.Kind, strings.Join(outcome.Kinds, ", "))
	}
	if f.Object == "" && slices.Contains([]string{outcome.CreateIndex, outcome.DropIndex, outcome.SetConfig}, f.Kind) {
		return usageErrf("--kind %s needs --object", f.Kind)
	}
	if f.Object != "" && !fixObject.MatchString(f.Object) || f.Table != "" && (!fixObject.MatchString(f.Table) || !fixTableID.MatchString(f.Table)) {
		return usageErrf("--object and --table take plain names, e.g. public.orders.orders_customer_idx and public.orders")
	}
	if f.RecommendationID != "" && !fixAdvice.MatchString(f.RecommendationID) {
		return usageErrf("--recommendation %q is no recommendation id (adv_…)", f.RecommendationID)
	}
	if parts := strings.Split(f.Object, "."); f.Table == "" && len(parts) == 3 && (f.Kind == outcome.CreateIndex || f.Kind == outcome.DropIndex) {
		f.Table = parts[0] + "." + parts[1]
	}
	if len(queries) == 0 {
		return usageErrf("--query is required: `pgbot history queries` shows the ids")
	}
	for _, q := range queries {
		old, renamed, pair := strings.Cut(q, "=")
		if !fixQuery.MatchString(old) || pair && !fixQuery.MatchString(renamed) {
			return usageErrf("--query %q is no query id", q)
		}
		f.QueryIDs = append(f.QueryIDs, old)
		if pair {
			if f.ReplacedBy == nil {
				f.ReplacedBy = map[string]string{}
			}
			f.ReplacedBy[old] = renamed
		}
	}
	return nil
}

func writeFixes(w io.Writer, fixes []history.Fix) {
	if len(fixes) == 0 {
		fmt.Fprintln(w, "no fixes recorded; add one with `pgbot fix add`")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tVERDICT\tKIND\tOBJECT\tAPPLIED (UTC)")
	for _, f := range fixes {
		verdict, applied := "-", "-"
		if f.Verdict != "" {
			verdict = f.Verdict + " after " + f.Check
		}
		if f.AppliedAt != nil {
			applied = f.AppliedAt.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", f.ID, f.State, verdict, f.Kind, firstNonEmpty(f.Object, "-"), applied)
	}
	_ = tw.Flush()
}

func writeFix(w io.Writer, f *history.Fix, now time.Time) {
	fmt.Fprintf(w, "%s  %s  %s %s\n", f.ID, f.State, f.Kind, f.Object)
	fmt.Fprintf(w, "  statements: %s\n", strings.Join(f.QueryIDs, ", "))
	if in := f.Incident; in != nil {
		fmt.Fprintf(w, "  for incident %s %s (episode %d)\n", in.Kind, in.Key, in.Episode)
	}
	if f.RecommendationID != "" {
		fmt.Fprintf(w, "  for recommendation %s\n", f.RecommendationID)
	}
	if f.AppliedAt == nil {
		fmt.Fprintln(w, "  not applied yet: nothing is judged")
		return
	}
	fmt.Fprintf(w, "  applied %s (from %s)\n", f.AppliedAt.Format("2006-01-02 15:04:05 UTC"), strings.ReplaceAll(f.AppliedSource, "_", " "))
	for _, c := range outcome.Defaults.Checks {
		i := slices.IndexFunc(f.Checks, func(x history.FixCheck) bool { return x.Name == c.Name })
		if i < 0 {
			due := c.Due(&f.Fix)
			text := "due " + due.Format("2006-01-02 15:04 UTC")
			if now.After(due) {
				text = "waits for `pgbot monitor run`"
			}
			fmt.Fprintf(w, "\nafter %s: %s\n", c.Name, text)
			continue
		}
		r := f.Checks[i].Report
		credit := ""
		if r.Credit != "" {
			credit = " (credit: " + strings.ReplaceAll(r.Credit, "_", " ") + ")"
		}
		fmt.Fprintf(w, "\nafter %s: %s%s\n", c.Name, r.Verdict, credit)
		if p, o := r.Periods, r.Observed; p != nil && o != nil && o.Before != nil {
			fmt.Fprintf(w, "  %s → %s (%.0f%% observed) with %s → %s (%.0f%% observed)\n", o.Before.From.Format("2006-01-02 15:04"), o.Before.To.Format("2006-01-02 15:04"), 100*o.Before.Ratio,
				o.After.From.Format("2006-01-02 15:04"), o.After.To.Format("2006-01-02 15:04 UTC"), 100*o.After.Ratio)
		}
		for _, x := range r.Reasons {
			id := ""
			if x.QueryID != "" {
				id = "statement " + x.QueryID + ": "
			}
			fmt.Fprintf(w, "  - %s%s\n", id, x.Text)
		}
		if r.Observed != nil {
			for _, x := range r.Observed.Unknown {
				fmt.Fprintf(w, "  - not known: %s\n", x)
			}
		}
	}
}

// storedChanges reads what earlier inspections saw change, from their own store.
func storedChanges(path string) func(target string, from, to time.Time) (*outcome.Changes, error) {
	return func(target string, from, to time.Time) (*outcome.Changes, error) {
		st, err := store.Open(path)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		events, first, last, err := st.Changes(target, from, to)
		if err != nil || first == nil {
			return nil, err
		}
		c := &model.Context{Events: events}
		mask.Context(c) // that store keeps originals
		out := &outcome.Changes{Watched: &timeline.Range{From: *first, To: *last}, Events: []outcome.Change{}}
		for _, e := range c.Events {
			out.Events = append(out.Events, outcome.Change{Kind: e.Kind, Object: e.Object, After: *e.OccurredAfter, Before: *e.OccurredBefore})
		}
		return out, nil
	}
}
