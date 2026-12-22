package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/reviewprompt"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/verifydoc"
	"github.com/spf13/cobra"
)

func newVerifyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Exchange files with an external runner that tests changes on a copy (offline)",
		Long: "PGBot never applies a change and never creates a database. `verify request` writes a\n" +
			"file that asks a separate runner to test one reviewed change on isolated copies;\n" +
			"`verify result` checks and shows what that runner reported. Both only touch files.",
	}
	cmd.AddCommand(newVerifyRequestCmd(), newVerifyResultCmd())
	return cmd
}

type verifyRequestFlags struct {
	storePath, fingerprint, alias, reviewer, out string
	rewrite, migration, rollback, queryID        string
	minEffect                                    float64
	allowRegression, keepLiterals, noImprovement bool
}

func newVerifyRequestCmd() *cobra.Command {
	var f verifyRequestFlags
	cmd := &cobra.Command{
		Use:   "request [advice-id]",
		Short: "Export a request to test one reviewed change",
		Long: "The change is the CREATE INDEX of a stored index recommendation, or a file you give\n" +
			"with --rewrite (one SELECT) or --migration. The request holds no connection\n" +
			"details: the runner's operator maps --target-alias to a database.",
		Example: "  pgbot verify request adv_… --target-alias shop --reviewed-by dana --out request.json\n" +
			"  pgbot verify request --rewrite faster.sql --query-id 4711 --target-alias shop --reviewed-by dana",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := f.build(argAt(args, 0), cmd.InOrStdin())
			if err != nil {
				return err
			}
			if (verifydoc.HasLiterals(r.Change.SQL) || verifydoc.HasLiterals(r.Change.Rollback)) && !f.keepLiterals {
				return usageErrf("the SQL holds constants or comments, which the request would carry as they are; use $1 placeholders, or pass --include-literals after checking them")
			}
			data, err := r.Encode()
			if err != nil {
				return usageError{err}
			}
			if err := emit(cmd.OutOrStdout(), f.out, data); err != nil || f.out == "" {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (request %s); nothing was started\n", f.out, r.RequestID)
			return err
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.storePath, "store", "", "baseline DB path (default: XDG state dir)")
	fl.StringVar(&f.fingerprint, "fingerprint", "", "target of the recommendation (fingerprint or unique prefix)")
	fl.StringVar(&f.alias, "target-alias", "", "the runner operator's name for the database (required)")
	fl.StringVar(&f.reviewer, "reviewed-by", "", "who read the change (required)")
	fl.StringVar(&f.out, "out", "", "new file to write (default: standard output)")
	fl.StringVar(&f.rewrite, "rewrite", "", "file with a rewritten SELECT")
	fl.StringVar(&f.migration, "migration", "", "file with a migration")
	fl.StringVar(&f.rollback, "rollback", "", "file with the SQL that undoes --migration")
	fl.StringVar(&f.queryID, "query-id", "", "statement the change is meant to help")
	fl.Float64Var(&f.minEffect, "min-effect", 0.1, "smallest relative improvement that counts")
	fl.BoolVar(&f.noImprovement, "no-improvement-needed", false, "pass when nothing gets worse")
	fl.BoolVar(&f.allowRegression, "allow-regression", false, "accept slower neighbouring queries")
	fl.BoolVar(&f.keepLiterals, "include-literals", false, "export SQL that holds constants or comments")
	return cmd
}

func (f verifyRequestFlags) build(adviceID string, in io.Reader) (*verifydoc.Request, error) {
	r := &verifydoc.Request{RequestID: verifydoc.NewRequestID(), CreatedAt: time.Now().UTC().Truncate(time.Second), TargetAlias: f.alias,
		Change:     verifydoc.Change{ReviewedBy: f.reviewer},
		Success:    verifydoc.Success{MinEffect: f.minEffect, RequireImprovement: !f.noImprovement, AllowRegression: f.allowRegression},
		Provenance: verifydoc.Source{Tool: "pgbot", ToolVersion: version}}
	given := 0
	for _, x := range []struct{ kind, path string }{{verifydoc.KindRewrite, f.rewrite}, {verifydoc.KindMigration, f.migration}} {
		if x.path == "" {
			continue
		}
		given++
		raw, err := readRegular(x.path, in, 64<<10)
		if err != nil {
			return nil, err
		}
		r.Change.Kind, r.Change.SQL = x.kind, strings.TrimSpace(string(raw))
	}
	if adviceID != "" && given == 0 {
		given++
	}
	if given != 1 {
		return nil, usageErrf("name one change: an index recommendation, --rewrite or --migration")
	}
	if f.rollback != "" {
		raw, err := readRegular(f.rollback, in, 64<<10)
		if err != nil {
			return nil, err
		}
		r.Change.Rollback = strings.TrimSpace(string(raw))
	}
	st, err := store.Open(f.storePath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	fp, err := st.ResolveFingerprint(f.fingerprint)
	if err != nil {
		return nil, err
	}
	table, queryID := "", f.queryID
	if adviceID != "" {
		rec, err := st.GetAdvice(fp, adviceID)
		if err != nil {
			return nil, err
		}
		a := rec.Advice
		fp, queryID = rec.Fingerprint, firstNonEmpty(queryID, a.QueryID)
		r.AdviceID, r.Evidence, r.Risks, r.Limitations = a.ID, a.Evidence, a.Risks, a.Limitations
		if r.Change.Kind == "" {
			if a.Verify.Kind != "create_index" || a.SQL == "" {
				return nil, usageErrf("%s is not an index to create; a runner can test that, a --rewrite or a --migration", a.ID)
			}
			r.Change.Kind, r.Change.SQL, r.Change.Rollback = verifydoc.KindCreateIndex, a.SQL, a.Rollback
			table, _, _ = strings.Cut(a.Object, "(")
			table = strings.TrimSpace(table[strings.LastIndex(table, ".")+1:])
		}
	}
	if fp == "" { // no recommendation and no --fingerprint: usable without history
		if queryID != "" {
			r.Affected = []verifydoc.AffectedQuery{{QueryID: queryID, Role: "target"}}
		}
		return r, nil
	}
	snap, err := st.Previous(fp, time.Now(), 0)
	if err != nil {
		return nil, err
	}
	var c *model.Context
	if snap != nil {
		c = snap.Context
		r.VersionNum = c.Server.VersionNum
	}
	r.Affected = affected(c, queryID, table)
	return r, nil
}

// affected names the target statement and up to five others that mention the
// same table, busiest first: a change must not make those slower.
func affected(c *model.Context, queryID, table string) (out []verifydoc.AffectedQuery) {
	if queryID != "" {
		out = append(out, verifydoc.AffectedQuery{QueryID: queryID, Role: "target"})
	}
	if c == nil || c.Queries == nil {
		return out
	}
	var mentions *regexp.Regexp
	if table != "" {
		mentions = regexp.MustCompile(`(?i)(^|[^\w$])` + regexp.QuoteMeta(table) + `($|[^\w$])`)
	}
	for _, q := range c.Queries.Top {
		id, text := strconv.FormatInt(q.QueryID, 10), conn.ScrubQueryText(q.Query)
		switch {
		case id == queryID:
			out[0].Text, out[0].Calls = text, q.Calls
		case mentions != nil && len(out) < 6 && mentions.MatchString(text):
			out = append(out, verifydoc.AffectedQuery{QueryID: id, Role: "neighbor", Text: text, Calls: q.Calls})
		}
	}
	return out
}

func newVerifyResultCmd() *cobra.Command {
	var headSHA, request, keyEnv string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "result <file|->",
		Short: "Check and show a runner's result",
		Long: "Refuses a result that is damaged, incomplete, contradictory, from an incompatible\n" +
			"schema, or for another request or commit than the one you name.\n\n" +
			"Exit code: 0 pass, 2 fail, 1 unsupported, incomplete or error, 3 refused.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opt := verifydoc.ReadOptions{HeadSHA: headSHA}
			if keyEnv != "" {
				if opt.Key = []byte(os.Getenv(keyEnv)); len(opt.Key) == 0 {
					return usageErrf("$%s is empty", keyEnv)
				}
			}
			if request != "" {
				raw, err := readRegular(request, nil, verifydoc.MaxBytes)
				if err != nil {
					return err
				}
				if opt.Request, err = verifydoc.ReadRequest(raw); err != nil {
					return fmt.Errorf("%s: %w", request, err)
				}
			}
			raw, err := readRegular(args[0], cmd.InOrStdin(), verifydoc.MaxBytes)
			if err != nil {
				return err
			}
			r, sig, err := verifydoc.ReadResult(raw, opt)
			if err != nil {
				return fmt.Errorf("refused: %w", err)
			}
			if asJSON {
				err = writeDoc(cmd.OutOrStdout(), struct {
					Signature string            `json:"signature_check"`
					Result    *verifydoc.Result `json:"result"`
				}{sig, r})
			} else {
				_, err = io.WriteString(cmd.OutOrStdout(), resultText(r, sig))
			}
			if err != nil {
				return err
			}
			if code := verdictExit(r.Verdict); code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&request, "request", "", "the exported request this must answer")
	cmd.Flags().StringVar(&headSHA, "head-sha", "", "the commit this must be about")
	cmd.Flags().StringVar(&keyEnv, "key-env", "", "environment variable with the key to check the signature")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func verdictExit(v string) int {
	switch v {
	case verifydoc.VerdictPass:
		return 0
	case verifydoc.VerdictFail:
		return 2
	}
	return 1
}

func resultText(r *verifydoc.Result, sig string) string {
	var b strings.Builder
	line := func(s string) string { return conn.RedactConnString(strings.Join(strings.Fields(s), " ")) }
	fmt.Fprintf(&b, "verdict: %s\nperformance: %s\n", r.Verdict, r.Performance)
	for _, s := range r.Reasons {
		fmt.Fprintf(&b, "  - %s\n", line(s))
	}
	fmt.Fprintf(&b, "\nchange: %s, sha256 %s\n", r.Change.Kind, r.Change.SHA256)
	if r.Change.SQL != "" {
		fmt.Fprintf(&b, "  %s\n", line(r.Change.SQL))
	}
	for _, s := range r.Change.ControlDrift {
		fmt.Fprintf(&b, "  the control changed too: %s\n", line(s))
	}
	b.WriteString("\n")
	tw := tabwriter.NewWriter(&b, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "QUERY\tROLE\tOUTCOME\tCONTROL\tCANDIDATE\tCHANGE\tROWS")
	ms := func(v *float64) string {
		if v == nil {
			return "not measured"
		}
		return fmt.Sprintf("%.3f ms", *v)
	}
	for _, q := range r.Queries {
		change := "-"
		if q.ChangePct != nil {
			change = fmt.Sprintf("%+.1f%%", *q.ChangePct)
			if len(q.CI95Pct) == 2 {
				change += fmt.Sprintf(" (95%% interval %+.1f to %+.1f)", q.CI95Pct[0], q.CI95Pct[1])
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", line(q.ID), q.Role, q.Outcome, ms(q.Control.MedianMS), ms(q.Candidate.MedianMS), change, strings.ReplaceAll(q.Correctness, "_", " "))
	}
	_ = tw.Flush()
	for _, c := range r.Checks {
		if c.Status != "pass" {
			fmt.Fprintf(&b, "check %s: %s — %s\n", line(c.Name), c.Status, line(c.Detail))
		}
	}
	fmt.Fprintf(&b, "scope: %s\n", line(r.Scope))
	fmt.Fprintf(&b, "copies: %s", r.Cleanup.Status)
	if r.Cleanup.Detail != "" {
		fmt.Fprintf(&b, " (%s)", line(r.Cleanup.Detail))
	}
	p := r.Provenance
	fmt.Fprintf(&b, "\nfrom: %s %s, job %s, %s", line(p.Runner), line(p.RunnerRevision), line(r.JobID), r.FinishedAt.UTC().Format("2006-01-02 15:04 UTC"))
	if p.HeadSHA != "" {
		fmt.Fprintf(&b, ", commit %s", line(p.HeadSHA))
	}
	fmt.Fprintf(&b, "\nintegrity: digest matches, %s\n", sig)
	return render.Plain(b.String())
}

// newPromptCmd writes a review brief. It calls no model.
func newPromptCmd() *cobra.Command {
	var storePath, fingerprint, object, out string
	cmd := &cobra.Command{
		Use:   "prompt <advice-id|finding-id>",
		Short: "Write a review brief for a recommendation or finding (no AI involved)",
		Long: "Prints Markdown for a colleague or a coding assistant: the evidence, what is not\n" +
			"known, how to investigate, what not to do, acceptance tests and rollback. It reads\n" +
			"the local store only. Constants and connection details are removed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := reviewBrief(storePath, fingerprint, args[0], object)
			if err != nil {
				return err
			}
			return emit(cmd.OutOrStdout(), out, []byte(s))
		},
	}
	cmd.Flags().StringVar(&storePath, "store", "", "baseline DB path (default: XDG state dir)")
	cmd.Flags().StringVar(&fingerprint, "fingerprint", "", "which database (fingerprint or unique prefix)")
	cmd.Flags().StringVar(&object, "object", "", "which one, when a finding was reported for several objects")
	cmd.Flags().StringVar(&out, "out", "", "new file to write (default: standard output)")
	return cmd
}

var errWhichTarget = errors.New("the local store holds several databases; choose one with --fingerprint (see `pgbot baselines list`)")

// latestSnapshot returns the newest stored run of the target, or of the only
// target there is.
func latestSnapshot(st *store.Store, fp string) (*model.Context, error) {
	if fp == "" {
		items, err := st.List()
		if err != nil {
			return nil, err
		}
		switch len(items) {
		case 0:
			return nil, errors.New("no stored runs yet — run `pgbot inspect` first")
		case 1:
			fp = items[0].Fingerprint
		default:
			return nil, errWhichTarget
		}
	}
	s, err := st.Previous(fp, time.Now(), 0)
	if err != nil || s == nil {
		return nil, err
	}
	return s.Context, nil
}

// reviewBrief finds the recommendation or finding in the local store and writes
// its brief. Shared by the command and the MCP tool.
func reviewBrief(storePath, fingerprint, id, object string) (string, error) {
	st, err := store.Open(storePath)
	if err != nil {
		return "", err
	}
	defer st.Close()
	fp, err := st.ResolveFingerprint(fingerprint)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(id, "adv_") {
		rec, err := st.GetAdvice(fp, id)
		if err != nil {
			return "", err
		}
		c, err := latestSnapshot(st, rec.Fingerprint)
		if err != nil {
			return "", err
		}
		return reviewprompt.ForAdvice(rec.Advice, reviewprompt.FromSnapshot(c, rec.Advice.QueryID)), nil
	}
	c, err := latestSnapshot(st, fp)
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", errors.New("no stored run for this database — run `pgbot inspect` first")
	}
	// A stored run keeps the evidence, not the findings, and the schema apart.
	if objs, err := st.LoadLatestSchema(c.Fingerprint); err == nil && objs != nil {
		c.Schema = &model.SchemaFingerprint{Objects: objs}
	}
	if p, err := st.Previous(c.Fingerprint, c.CollectedAt, 15*time.Minute); err == nil && p != nil && c.DeltaSuppressedReason == "" {
		c.Baseline = p.Context
	}
	c.Findings = findings.Compute(c)
	c.NotChecked = analysis.NotChecked(c)
	var hits []model.Finding
	var objects []string
	for _, f := range c.Findings {
		if f.ID == id && (object == "" || object == f.Object) {
			hits, objects = append(hits, f), append(objects, f.Object)
		}
	}
	if len(hits) == 1 {
		return reviewprompt.ForFinding(hits[0], reviewprompt.FromSnapshot(c, strings.TrimPrefix(hits[0].Object, "q:"))), nil
	}
	if len(hits) > 1 {
		return "", fmt.Errorf("%s was reported for several objects; choose one with --object: %s", id, strings.Join(objects, ", "))
	}
	return "", fmt.Errorf("the latest stored run (%s) has no finding %q", c.CollectedAt.Format("2006-01-02 15:04"), id)
}
