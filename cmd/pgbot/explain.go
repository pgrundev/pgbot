package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/ai"
	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/spf13/cobra"
)

// newExplainCmd is the OPTIONAL AI layer. It runs the exact same deterministic
// collection as `inspect`, prints that report unchanged (the findings are still
// computed in Go), then asks a model to explain it in plain language. The model
// never generates a finding — it only interprets the ones pgbot computed.
func newExplainCmd() *cobra.Command {
	var f inspectFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   "explain <connection-string>",
		Short: "Inspect, then have an AI explain the findings in plain language",
		Long: "Runs the same read-only inspection as `pgbot inspect`, prints the deterministic\n" +
			"report, then sends the PII-free findings to a model for a plain-language\n" +
			"explanation. The findings are still computed locally in Go — the model only\n" +
			"explains them, never invents them.\n\n" +
			"Configure Gemini, Anthropic, OpenAI, xAI, or an OpenAI-compatible endpoint. Keys\n" +
			"are read from the environment, never a flag. With a remote model, the payload is\n" +
			"the same PII-free Context you can\n" +
			"inspect with `pgbot inspect --json`.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runExplain(cmd, args, f, yes)
		},
	}
	fl := cmd.Flags()
	fl.DurationVar(&f.interval, "interval", time.Second, "gap between the two counter samples (min 500ms)")
	fl.BoolVar(&f.noColor, "no-color", false, "disable ANSI color")
	fl.BoolVar(&f.noStore, "no-store", false, "do not read or write the local baseline store")
	fl.StringVar(&f.storePath, "store", "", "baseline DB path (default: XDG state dir)")
	fl.BoolVar(&f.strictPooler, "strict-pooler", false, "refuse (exit 3) if connected through a transaction pooler")
	fl.IntVar(&f.ashHz, "ash-hz", 10, "active-session sampling rate in Hz (0 disables the wait-event profile)")
	fl.DurationVar(&f.window, "window", 5*time.Second, "active-session sampling window")
	fl.BoolVar(&yes, "yes", false, "skip the data-disclosure confirmation prompt")
	fl.StringVar(&f.config, "config", "", "path to .pgbot.toml (default: discover from cwd upward)")
	fl.StringArrayVar(&f.ignore, "ignore", nil, "suppress a finding for this run: finding[:object] (repeatable)")
	fl.StringVar(&f.failOn, "fail-on", "warn", "exit non-zero on findings at/above this severity: critical|warn|info|none")
	return cmd
}

func runExplain(cmd *cobra.Command, args []string, f inspectFlags, yes bool) error {
	if !validFailOn(f.failOn) {
		return usageErrf("--fail-on must be critical|warn|info|none, got %q", f.failOn)
	}
	llm, aiUnavailable, err := resolveExplainModel(yes)
	if err != nil {
		return err
	}

	connString := firstNonEmpty(argAt(args, 0), os.Getenv("DATABASE_URL"), os.Getenv("PGBOT_DATABASE_URL"), pgServiceFallback())
	if connString == "" {
		return fmt.Errorf("no connection string (pass one or set $DATABASE_URL)")
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
	defer cancel()

	target, err := conn.Connect(ctx, connString)
	if err != nil {
		return fmt.Errorf("connect: %s", conn.RedactConnString(err.Error()))
	}
	defer target.Close()

	if target.Pooler.Detected {
		if f.strictPooler {
			fmt.Fprintln(os.Stderr, target.Pooler.StrictMessage())
			os.Exit(exitFailure)
		}
		fmt.Fprintln(os.Stderr, target.Pooler.Note())
	}

	// Never keep raw query text here — the payload leaves the machine.
	c, err := collect.Run(ctx, target, collect.Options{Interval: f.interval, ASHHz: f.ashHz, ASHWindow: f.window})
	if err != nil {
		return fmt.Errorf("collect: %s", conn.RedactConnString(err.Error()))
	}
	c.Server.ViaPooler = target.Pooler.Detected
	host, port := hostPort(target)
	c.Fingerprint = store.Fingerprint(host, port, c.Server.Database, target.Caps.SystemIdentifier)

	var trends map[string][]float64
	var baselinePath string
	if !f.noStore {
		trends, baselinePath = withStore(f.storePath, c)
	}
	if err := computeFindings(c, f); err != nil {
		return err
	}

	// 1. The deterministic report — the truth, printed exactly as `inspect` would.
	color := useColor(f.noColor)
	opts := render.Options{Color: color, Trends: trends, BaselinePath: baselinePath, Width: terminalWidth(), Host: host}
	if err := render.Terminal(os.Stdout, c, opts); err != nil {
		return err
	}

	// 2. The AI explanation — clearly labeled as model-generated. If it fails, the
	// deterministic report above still stands; we just note the explanation is
	// unavailable and exit on the findings' code.
	// Give the model its own deadline instead of the remainder of collection's
	// budget. Local models may need substantially longer than hosted providers.
	explanation, aiErr, modelName := "", aiUnavailable, ""
	if llm != nil {
		aiCtx, aiCancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
		defer aiCancel()
		explanation, aiErr = ai.Explain(aiCtx, llm, c)
		modelName = llm.Model()
	}
	printAISection(color, modelName, explanation, aiErr, aiOnFindings)
	// The destructive-action guards, reasserted by code AFTER the model text — so a
	// reworded or truncated explanation can never be the thing that drops them.
	if aiErr == nil {
		printSafetyFooter(color, c)
	}

	os.Exit(exitCode(c.Findings, f.failOn))
	return nil
}

// resolveExplainModel builds the model and asks for consent BEFORE connecting,
// so the user knows what leaves the machine before a full inspection. The model
// is optional for `explain`: when none is configured (no key), the inspection
// still runs and the reason becomes the AI section's "unavailable" note — the
// deterministic report always stands. Only a refused consent is an error.
func resolveExplainModel(yes bool) (llm ai.LanguageModel, unavailable, err error) {
	llm, rerr := ai.Resolve()
	if rerr != nil {
		return nil, rerr, nil
	}
	if !confirmDisclosure("pgbot explain", llm, yes) {
		return nil, nil, fmt.Errorf("aborted")
	}
	return llm, nil, nil
}

// confirmDisclosure identifies the remote destination before data is sent.
// Local endpoints do not send findings off the machine and need no confirmation.
func confirmDisclosure(cmdName string, llm ai.LanguageModel, yes bool) bool {
	return confirmDisclosureOf(cmdName, "the PII-free findings (same as `inspect --json`)", llm, yes)
}

// confirmDisclosureOf is confirmDisclosure with the payload named: `sql explain
// --ai` sends the user's SQL text and its plan, which — unlike the findings —
// can carry literal values, so the prompt must say exactly that.
func confirmDisclosureOf(cmdName, payload string, llm ai.LanguageModel, yes bool) bool {
	if ai.Local(llm.Endpoint()) {
		fmt.Fprintf(os.Stderr, "%s: using a local model at %s (%s) — %s does not leave this machine.\n",
			cmdName, ai.Host(llm.Endpoint()), llm.Model(), payload)
		return true
	}
	fmt.Fprintf(os.Stderr, "%s: this sends %s to %s at %s (model %s).\n",
		cmdName, payload, llm.Provider(), ai.Host(llm.Endpoint()), llm.Model())
	if strings.HasPrefix(strings.ToLower(llm.Endpoint()), "http://") {
		// Not local (that returned above), and not TLS: the API key and the
		// findings cross the network in the clear. Say so; it is usually a LAN
		// address copied from a "local model" recipe.
		fmt.Fprintf(os.Stderr, "%s: WARNING — %s is plain http, so the key and the payload travel unencrypted.\n",
			cmdName, ai.Host(llm.Endpoint()))
	}
	if yes {
		return true
	}
	if !isInteractive() {
		// No one can answer the prompt (CI, a pipe, an agent's shell). Silence is
		// not consent: only --yes sends data off the machine unattended.
		fmt.Fprintf(os.Stderr, "%s: stdin is not a terminal, so consent cannot be asked — re-run with --yes to send %s to %s.\n",
			cmdName, payload, ai.Host(llm.Endpoint()))
		return false
	}
	fmt.Fprint(os.Stderr, "Continue? [y/N] ")
	var resp string
	fmt.Fscanln(os.Stdin, &resp)
	r := strings.ToLower(strings.TrimSpace(resp))
	return r == "y" || r == "yes"
}

// aiSubject is what the AI section explains — it decides how the footer names
// the deterministic output printed above it.
type aiSubject int

const (
	aiOnFindings aiSubject = iota // explain / ask: pgbot's computed findings
	aiOnPlan                      // sql explain: PostgreSQL's query plan
)

// printAISection renders the labeled AI block. The banner makes it unmistakable
// that this text is model-generated and must be verified before acting.
func printAISection(color bool, modelName, text string, aiErr error, subject aiSubject) {
	unavailable := "The findings above are complete and were computed without the model."
	authoritative := "The findings above are authoritative and computed deterministically; the text"
	if subject == aiOnPlan {
		unavailable = "The query plan above is complete and was read without the model."
		authoritative = "The query plan above is PostgreSQL's own (estimated) plan; the text"
	}
	st := render.NewStyler(color)
	rule := strings.Repeat("─", 64)
	fmt.Println()
	fmt.Println(st.Dim(rule))
	if modelName == "" {
		fmt.Println(st.AI("🤖 AI explanation · no model configured"))
	} else {
		fmt.Println(st.AI(fmt.Sprintf("🤖 AI explanation · generated by %s — verify before acting", modelName)))
	}
	fmt.Println(st.Dim(rule))
	fmt.Println()
	if errors.Is(aiErr, ai.ErrNoModel) {
		fmt.Println("  No AI key is set, so there is no explanation — this is optional.")
		fmt.Println()
		for _, l := range strings.Split(ai.SetupHelp, "\n") {
			fmt.Println(st.Dim("  " + l))
		}
		fmt.Println()
		fmt.Println(st.Dim("  " + unavailable))
		return
	}
	if aiErr != nil {
		fmt.Println(st.Dim("  (explanation unavailable: " + aiErr.Error() + ")"))
		fmt.Println(st.Dim("  " + unavailable))
		return
	}
	fmt.Println(text)
	fmt.Println()
	fmt.Println(st.Dim(authoritative))
	fmt.Println(st.Dim("in this section is a model's interpretation and may be wrong."))
}

// printNoModelHelp is what an AI-only command (`ask`) prints when no key is
// configured: what is missing and how to add it — informational, not an error.
func printNoModelHelp(w io.Writer, cmdName string) {
	fmt.Fprintf(w, "%s needs an AI model, and no API key is set.\n\n%s\n\n", cmdName, ai.SetupHelp)
	fmt.Fprintln(w, "No key is needed for the deterministic health report: pgbot inspect")
}
