package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/ai"
	"github.com/spf13/cobra"
)

// aiCheckSchemaVersion versions the `pgbot ai check --json` object. Additive
// keys bump the minor.
const aiCheckSchemaVersion = "1.0.0"

// newAICmd — `pgbot ai …`: the AI layer on its own, without a database.
func newAICmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ai",
		Short: "The AI provider on its own: check it, name statements",
	}
	cmd.AddCommand(newAICheckCmd(), newAITitleCmd())
	return cmd
}

type aiCheckFlags struct {
	jsonOut bool
	timeout time.Duration
}

// aiCheckOutput is the `--json` contract.
type aiCheckOutput struct {
	SchemaVersion string        `json:"ai_check_schema_version"`
	OK            bool          `json:"ok"`
	Provider      string        `json:"provider,omitempty"`
	Model         string        `json:"model,omitempty"`
	Host          string        `json:"host,omitempty"`
	Local         bool          `json:"local"`
	LatencyMS     int64         `json:"latency_ms"`
	Note          string        `json:"note,omitempty"`
	Error         *aiCheckError `json:"error,omitempty"`
}

type aiCheckError struct {
	// Kind is one of: config, auth, model, quota, network, provider.
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func newAICheckCmd() *cobra.Command {
	var f aiCheckFlags
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Send a one-word test prompt to verify the AI key, model and endpoint",
		Long: "Resolves the provider exactly like `pgbot ask` (PGBOT_AI_PROVIDER, PGBOT_AI_API_KEY,\n" +
			"PGBOT_AI_MODEL, PGBOT_AI_BASE_URL or the vendor's own key variable) and sends a\n" +
			"fixed test prompt. No database is contacted and no findings are sent. Exits 0\n" +
			"when the provider answered, 1 when it didn't.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := runAICheck(cmd.Context(), f.timeout)
			return emitAICheck(cmd.OutOrStdout(), cmd.ErrOrStderr(), f.jsonOut, out)
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&f.jsonOut, "json", false, "emit the machine-readable result")
	fl.DurationVar(&f.timeout, "timeout", 30*time.Second, "give up after this long")
	return cmd
}

func runAICheck(ctx context.Context, timeout time.Duration) aiCheckOutput {
	out := aiCheckOutput{SchemaVersion: aiCheckSchemaVersion}
	llm, err := ai.Resolve()
	if err != nil {
		out.Error = &aiCheckError{Kind: "config", Message: scrubAIError(err.Error())}
		return out
	}
	out.Provider, out.Model = llm.Provider(), llm.Model()
	out.Host, out.Local = ai.Host(llm.Endpoint()), ai.Local(llm.Endpoint())

	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	_, err = llm.Generate(ctx, ai.Call{
		System: "You are a connectivity check. Answer with one word.",
		Prompt: "Reply with OK.",
	})
	out.LatencyMS = time.Since(start).Milliseconds()
	if err == nil {
		out.OK = true
		return out
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.Error = &aiCheckError{Kind: "network", Message: fmt.Sprintf("no answer from %s within %s", out.Host, timeout)}
		return out
	}
	msg := scrubAIError(err.Error())
	kind := classifyAIError(msg)
	if kind == "" {
		// The provider accepted the key and model and answered, just not with
		// text (a reasoning model that spent the cap thinking). Good enough.
		out.OK = true
		out.Note = msg
		return out
	}
	out.Error = &aiCheckError{Kind: kind, Message: msg}
	return out
}

// classifyAIError maps the providers' error texts (see internal/ai) to a kind
// the UI can act on. "" means the request reached the model and was answered.
func classifyAIError(msg string) string {
	m := strings.ToLower(msg)
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(m, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("output cap", "empty explanation"):
		return ""
	case has("http 401", "http 403", "authentication", "unauthenticated", "permission_denied", "invalid x-api-key",
		"incorrect api key", "invalid api key", "api key not valid", "api_key_invalid", "invalid_api_key", "no api key", "unauthorized"):
		return "auth"
	case has("http 429", "rate_limit", "rate limit", "quota", "resource_exhausted", "insufficient", "credit", "billing", "overloaded"):
		return "quota"
	case has("http 404", "not_found", "not found", "does not exist", "unknown model", "invalid model", "model_not_found", "no such model"):
		return "model"
	case has("calling ", "dial tcp", "no such host", "connection refused", "timeout", "tls", "eof"):
		return "network"
	default:
		return "provider"
	}
}

// aiKeyShape matches the vendor key formats a provider error might echo back
// (OpenAI prints a masked copy of a wrong key).
var aiKeyShape = regexp.MustCompile(`(sk-[A-Za-z0-9_\-*]{6,}|xai-[A-Za-z0-9_\-*]{6,}|gsk_[A-Za-z0-9_*]{6,}|AIza[A-Za-z0-9_\-*]{6,})`)

func scrubAIError(msg string) string {
	if k := strings.TrimSpace(os.Getenv("PGBOT_AI_API_KEY")); len(k) >= 6 {
		msg = strings.ReplaceAll(msg, k, "[redacted]")
	}
	return aiKeyShape.ReplaceAllString(msg, "[redacted]")
}

func emitAICheck(w, errw io.Writer, jsonOut bool, out aiCheckOutput) error {
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return err
		}
	} else if out.OK {
		where := out.Host
		if out.Local {
			where += " (local)"
		}
		fmt.Fprintf(w, "OK  %s · %s at %s · %d ms\n", out.Provider, out.Model, where, out.LatencyMS)
		if out.Note != "" {
			fmt.Fprintf(w, "    note: %s\n", out.Note)
		}
	} else {
		fmt.Fprintf(errw, "AI check failed (%s): %s\n", out.Error.Kind, out.Error.Message)
	}
	if !out.OK {
		os.Exit(exitFailure)
	}
	return nil
}
