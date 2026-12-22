package main

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/pgrundev/pgbot/internal/evaluate"
)

func newEvaluateCmd() *cobra.Command {
	var describe bool
	cmd := &cobra.Command{
		Use:   "evaluate",
		Short: "Judge evidence from standard input: findings, incidents, history, verdicts (for programs)",
		Long: `The machine interface to PGBot's diagnosis. It reads JSON requests from standard
input, one after another, and prints one answer a line in the same order:

  {"evaluate_schema_version": "1.0.0", "id": "optional", "kind": "incidents", "input": {…}}

An answer has a "result" or an "error" with a code. The exit status is 0 only
when every answer has a result. ` + "`--describe`" + ` lists the kinds, their versions
and their default thresholds.

An evaluation opens no connection, reads no configuration, keeps nothing and takes
the time from its input: the same request always gets the same answer. What must
last between requests is in the answer, for the caller to keep and hand back.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if describe {
				return writeDoc(cmd.OutOrStdout(), evaluateKinds())
			}
			err := evaluate.Serve(cmd.InOrStdin(), cmd.OutOrStdout(), version)
			var e *evaluate.Error
			if errors.As(err, &e) {
				return usageError{err}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&describe, "describe", false, "list the kinds of evaluation with their versions and defaults")
	return cmd
}

func evaluateKinds() map[string]any {
	return map[string]any{"evaluate_schema_version": evaluate.SchemaVersion, "engine_version": version, "kinds": evaluate.Kinds()}
}
