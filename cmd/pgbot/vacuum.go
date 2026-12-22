package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/spf13/cobra"
)

// newVacuumCmd — `pgbot vacuum`. Autovacuum health per table: dead tuples, when
// autovacuum last ran, and whether Postgres would now expect it to fire. Rising
// dead tuples with expect=yes and no recent run means autovacuum is behind.
func newVacuumCmd() *cobra.Command {
	var f inspectFlags
	cmd := &cobra.Command{
		Use:   "vacuum <connection-string>",
		Short: "Autovacuum health per table — dead tuples, last run, and whether it's due",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runVacuum(cmd, args, f)
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&f.noColor, "no-color", false, "disable ANSI color")
	fl.DurationVar(&f.timeout, "timeout", 30*time.Second, "total wall-clock budget for the run (raise it for slow or remote databases)")
	return cmd
}

func runVacuum(cmd *cobra.Command, args []string, f inspectFlags) error {
	connString := firstNonEmpty(argAt(args, 0), os.Getenv("DATABASE_URL"), os.Getenv("PGBOT_DATABASE_URL"), pgServiceFallback())
	if connString == "" {
		return fmt.Errorf("no connection string (pass one or set $DATABASE_URL)")
	}
	f.ashHz = 0
	f.noStore = true
	f.interval = time.Second

	ctx, cancel := context.WithTimeout(cmd.Context(), f.timeout)
	defer cancel()

	c, host, err := gather(ctx, connString, f)
	if err != nil {
		return err
	}
	if host == "" {
		host = c.Server.Database
	}
	st := render.NewStyler(useColor(f.noColor))

	if c.Tables == nil || len(c.Tables.Top) == 0 {
		fmt.Println(st.Dim("no user tables visible (need SELECT on pg_stat_user_tables)"))
		return nil
	}

	tbls := append([]model.TableStat(nil), c.Tables.Top...)
	sort.SliceStable(tbls, func(i, j int) bool { return tbls[i].DeadTuples > tbls[j].DeadTuples })

	behind := 0
	for _, t := range tbls {
		if autovacuumDue(c, t) {
			behind++
		}
	}

	summary := st.Good("autovacuum keeping up")
	if behind > 0 {
		summary = st.Warn(fmt.Sprintf("%d table(s) past the autovacuum threshold", behind))
	}
	fmt.Printf("%s · %s · %s\n\n", st.Head(host), pgVersionShort(c.Server.VersionNum), summary)

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  table\tlive\tdead\tdead%\tlast autovacuum\tdue?")
	for _, t := range tbls {
		due := st.Dim("no")
		if autovacuumDue(c, t) {
			due = st.Warn("yes")
		}
		name := t.Schema + "." + t.Name
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%.1f%%\t%s\t%s\n",
			truncStr(name, 40), humanCount(t.LiveTuples), humanCount(t.DeadTuples),
			t.DeadRatio*100, agoStr(t.LastAutovac), due)
	}
	tw.Flush()
	fmt.Println()
	fmt.Println(st.Dim("due? = dead or newly inserted rows past the autovacuum trigger, with this server's settings and per-table overrides."))
	fmt.Println(st.Dim("tables ranked by dead tuples, from the 30 largest by size."))
	return nil
}

// autovacuumDue reports whether PostgreSQL's own rule would now vacuum the table.
// One with autovacuum turned off is never due: that is the
// autovacuum_disabled_on_table finding's job, not this column's.
func autovacuumDue(c *model.Context, t model.TableStat) bool {
	tr := analysis.TriggerFor(c, t)
	return !tr.Disabled && tr.VacuumDue()
}

// agoStr renders how long ago a timestamp was, or "never" if unset.
func agoStr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "never"
	}
	d := time.Since(*t)
	switch {
	case d < 0:
		return "just now"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours())/24)
	}
}
