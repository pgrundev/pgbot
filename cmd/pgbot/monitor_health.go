package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/pglog"
	"github.com/pgrundev/pgbot/internal/push"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/spf13/cobra"
)

func newMonitorHealthCmd() *cobra.Command {
	var jsonOut bool
	var target string
	cmd := &cobra.Command{
		Use:   "health",
		Short: "Show whether `pgbot monitor run` is collecting (exit 3 if it is not)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			dir, err := collectorStateDir()
			if err != nil {
				return err
			}
			all, err := sampler.ReadStatuses(dir)
			if err != nil {
				return err
			}
			return printCollectorHealth(os.Stdout, all, target, jsonOut, time.Now())
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the status documents as JSON")
	cmd.Flags().StringVar(&target, "target", "", "only this target fingerprint")
	return cmd
}

func printCollectorHealth(w io.Writer, all []sampler.Status, target string, jsonOut bool, now time.Time) error {
	type entry struct {
		Healthy bool   `json:"healthy"`
		Problem string `json:"problem,omitempty"`
		sampler.Status
	}
	entries, bad := []entry{}, 0
	for _, s := range all {
		if target != "" && (s.Target == nil || s.Target.Fingerprint != target) {
			continue
		}
		e := entry{Problem: s.Problem(now), Status: s}
		if e.Healthy = e.Problem == ""; !e.Healthy {
			bad++
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return errors.New("no collector has run here; start one with `pgbot monitor run`")
	}
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(entries); err != nil {
			return err
		}
	} else {
		for _, e := range entries {
			word := "collecting"
			if !e.Healthy {
				word = e.Problem
			}
			fmt.Fprintf(w, "%s (%s)  %s\n", e.Target.Database, e.Target.Fingerprint, word)
			last := "never"
			if e.LastSampleAt != nil {
				last = e.LastSampleAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(w, "  mode %s · last sample %s · %d batches · polls failed %d, missed %d · dropped %d\n",
				e.Mode, last, e.Batches, e.FailedPolls, e.MissedPolls, e.DroppedItems)
			for _, c := range e.Collectors {
				if c.Reason != "" {
					fmt.Fprintf(w, "  %s: %s (%s)\n", c.Name, c.Status, c.Reason)
				}
			}
			if len(e.Push) > 0 {
				printPushHealth(w, e.Push)
			}
			if e.LastSinkError != "" {
				fmt.Fprintf(w, "  last write failed: %s\n", e.LastSinkError)
			}
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d collectors need attention", bad, len(entries))
	}
	return nil
}

// printPushHealth shows the outbound queue. A receiver that refuses batches does
// not make the collector unhealthy: restarting it would not help, and local
// history goes on.
func printPushHealth(w io.Writer, raw json.RawMessage) {
	var p push.Status
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	fmt.Fprintf(w, "  push to %s: %s", p.Endpoint, strings.ReplaceAll(p.State, "_", " "))
	if p.LastError != "" {
		fmt.Fprintf(w, " (%s)", p.LastError)
	}
	fmt.Fprintf(w, " · sent %d, waiting %d", p.Sent, p.Waiting)
	if p.Oldest != nil {
		fmt.Fprintf(w, " since %s", p.Oldest.Format(time.RFC3339))
	}
	if p.Rejected > 0 {
		fmt.Fprintf(w, " · %d refused for good (last: %s)", p.Rejected, p.LastRejected)
	}
	if p.Dropped > 0 {
		fmt.Fprintf(w, " · %d dropped by the spool limits", p.Dropped)
	}
	fmt.Fprintln(w)
}

func newMonitorCheckConfigCmd() *cobra.Command {
	var f collectorFlags
	cmd := &cobra.Command{
		Use:   "check-config [connection-string]",
		Short: "Validate `monitor run` options, the connection and its permissions, then exit",
		Long: `Takes the same options as ` + "`pgbot monitor run`" + `, collects nothing and changes nothing.
It prints the target fingerprint that --host-target asks for.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := f.loadSettings(cmd.Flags()); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			return checkCollector(ctx, os.Stdout, collectorConn(args), f)
		},
	}
	f.register(cmd.Flags())
	return cmd
}

func checkCollector(ctx context.Context, w io.Writer, connString string, f collectorFlags) error {
	st := render.NewStyler(useColor(false))
	failed := 0
	line := func(ok bool, what, detail string) {
		mark := st.Good("ok  ")
		if !ok {
			mark = st.Crit("FAIL")
			failed++
		}
		fmt.Fprintf(w, "%s  %-12s %s\n", mark, what, detail)
	}
	warn := func(what, detail string) { fmt.Fprintf(w, "%s  %-12s %s\n", st.Warn("warn"), what, detail) }

	mode, c, err := f.cadence()
	if err != nil {
		return err
	}
	if connString == "" {
		return usageErrf("no connection string (pass one or set $DATABASE_URL)")
	}
	line(true, "pace", fmt.Sprintf("%s: activity %s, throughput %s, statements %s, relations %s, inspect %s", mode,
		c.Activity, c.Throughput, c.Statements, c.Relations, c.Inspect))
	switch {
	case f.noHistory && !f.ndjson && f.push.Base == "":
		line(false, "output", "--no-history needs --ndjson or --push")
	case f.noHistory:
		line(true, "history", "off")
	default:
		path := f.history
		if path == "" {
			if path, err = history.DefaultPath(); err != nil {
				return err
			}
		}
		if err := writableDir(filepath.Dir(path)); err != nil {
			line(false, "history", err.Error())
		} else {
			line(true, "history", fmt.Sprintf("%s (detail %s, total %s, at most %d MB)", path, f.detailRetention, f.retention, f.maxDiskMB))
		}
	}
	if p, err := f.pusher(func(string, ...any) {}); err != nil {
		line(false, "push", err.Error())
	} else if p != nil {
		line(true, "push", "address and token look valid; nothing was sent to "+p.Status().Endpoint)
	}
	if f.listen != "" {
		line(sampler.IsLoopback(f.listen), "listen", f.listen+" (loopback only)")
	}

	t, err := conn.ConnectLimited(ctx, connString, collectorLimits())
	if err != nil {
		line(false, "connection", conn.RedactConnString(err.Error()))
	} else {
		defer t.Close()
		line(true, "connection", fmt.Sprintf("database %q, PostgreSQL %d, %s, target %s", t.Caps.Database, t.Caps.VersionNum/10000,
			t.Caps.Provider, targetFingerprint(t)))
		if t.Pooler.Detected {
			warn("pooler", t.Pooler.Note())
		}
		if t.Caps.Provider == conn.ProviderNeon {
			warn("provider", "regular polling keeps a serverless compute awake, which is billed")
		}
		if t.Caps.HasPgMonitor {
			line(true, "permissions", "pg_monitor")
		} else {
			line(false, "permissions", "the role lacks pg_monitor: other sessions are hidden, so load cannot be measured. As an admin: GRANT pg_monitor TO "+conn.QuoteIdent(t.Pool.Config().User))
		}
		if t.Caps.HasStatStatements {
			line(true, "statements", "pg_stat_statements")
		} else {
			warn("statements", "pg_stat_statements is not installed: calls and execution times are unavailable, load is still sampled")
		}
	}
	if (f.logs.file != "" || f.logs.server) && err == nil {
		lp := logPoller{f: f.logs}
		r, err := lp.poll(ctx, t)
		switch {
		case err != nil:
			line(false, "logs", conn.RedactConnString(err.Error()))
		case r.Status != telemetry.StatusOK:
			line(false, "logs", r.Reason)
			if f.logs.server && r.Status == telemetry.StatusDenied {
				fmt.Fprintf(w, "      As an admin, in database %q: %s\n", t.Caps.Database, pglog.ReadGrantSQL(t.Pool.Config().User))
			}
		default:
			line(true, "logs", "readable; new records are followed from now on")
		}
	}
	var identified atomic.Pointer[telemetry.Target]
	if t != nil {
		identified.Store(&telemetry.Target{Fingerprint: targetFingerprint(t)})
	}
	if read, err := f.hostSource(&identified); err != nil {
		line(false, "host", err.Error())
	} else if read != nil && t != nil {
		if _, err := read(ctx); err != nil {
			line(false, "host", err.Error())
		} else {
			line(true, "host", f.host+" for target "+f.hostTarget)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d check(s) failed", failed)
	}
	return nil
}

func writableDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".pgbot-check-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}
