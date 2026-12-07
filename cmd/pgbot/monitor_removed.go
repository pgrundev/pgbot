package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// `pgbot monitor` (scheduled checks with macOS notifications) shipped in
// 0.11.0 and was removed in 0.12.0. What remains is cleanup for Macs that set
// it up: `pgbot monitor stop` removes the LaunchAgent, the saved connection in
// the Keychain, the settings/state files, the log and the PgBot.app notifier.
// The baseline history used by `inspect` / `diff` is never touched.

const monitorRemovedMsg = "`pgbot monitor` was removed in pgbot 0.12.0.\n" +
	"If you set it up with an earlier version, run `pgbot monitor stop` to remove\n" +
	"its schedule, saved settings and Keychain item"

// monitorLeftovers is where 0.11.x put things. PGBOT_MONITOR_LABEL /
// PGBOT_MONITOR_HOME / PGBOT_MONITOR_AGENT_DIR are honored as before, so a test
// setup is cleaned without touching a real one.
type monitorLeftovers struct {
	label    string
	plist    string
	files    []string // removed if present
	notifier string   // PgBot.app bundle
	dirs     []string // removed only if empty afterwards
}

func findMonitorLeftovers() (monitorLeftovers, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return monitorLeftovers{}, err
	}
	label := "dev.pgbot.monitor"
	if l := os.Getenv("PGBOT_MONITOR_LABEL"); l != "" {
		label = l
	}
	support := filepath.Join(home, "Library", "Application Support", "PgBot")
	dir := filepath.Join(support, "monitor")
	logDir := filepath.Join(home, "Library", "Logs", "PgBot")
	notifier := filepath.Join(support, "PgBot.app")
	if h := os.Getenv("PGBOT_MONITOR_HOME"); h != "" {
		dir, logDir, notifier, support = h, h, filepath.Join(h, "PgBot.app"), h
	}
	agentDir := filepath.Join(home, "Library", "LaunchAgents")
	if a := os.Getenv("PGBOT_MONITOR_AGENT_DIR"); a != "" {
		agentDir = a
	}
	return monitorLeftovers{
		label: label,
		plist: filepath.Join(agentDir, label+".plist"),
		files: []string{
			filepath.Join(dir, "config.json"), filepath.Join(dir, "state.json"),
			filepath.Join(dir, "monitor.lock"), filepath.Join(logDir, "monitor.log"),
		},
		notifier: notifier,
		dirs:     []string{dir, logDir, support},
	}, nil
}

func newMonitorCmd() *cobra.Command {
	removed := func(*cobra.Command, []string) error { return errors.New(monitorRemovedMsg) }
	cmd := &cobra.Command{
		Use:                "monitor",
		Short:              "Removed in 0.12.0 — `pgbot monitor stop` cleans up an earlier setup",
		Hidden:             true,
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE:               removed,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:                "stop",
			Short:              "Remove a PgBot Monitor setup made by pgbot 0.11.x",
			Args:               cobra.ArbitraryArgs, // tolerate the old --purge flag
			DisableFlagParsing: true,
			RunE: func(*cobra.Command, []string) error {
				l, err := findMonitorLeftovers()
				if err != nil {
					return err
				}
				return cleanupMonitor(l, os.Stdout, true)
			},
		},
		// A 0.11.x LaunchAgent still runs `pgbot monitor _run` on its schedule.
		// Unregister it so it stops failing; the Keychain item and settings stay
		// until the user runs `pgbot monitor stop`.
		&cobra.Command{
			Use: "_run", Hidden: true, Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
			RunE: func(*cobra.Command, []string) error {
				l, err := findMonitorLeftovers()
				if err != nil {
					return err
				}
				fmt.Fprintln(os.Stderr, monitorRemovedMsg)
				return cleanupMonitor(l, os.Stderr, false)
			},
		},
	)
	return cmd
}
