//go:build !darwin

package main

import (
	"fmt"
	"io"
)

// PgBot Monitor only ever ran on macOS: nothing to clean up elsewhere.
func cleanupMonitor(_ monitorLeftovers, out io.Writer, all bool) error {
	if all {
		fmt.Fprintln(out, "Nothing to clean up — PgBot Monitor only ran on macOS.")
	}
	return nil
}
