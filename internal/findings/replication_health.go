package findings

import (
	"fmt"
	"math"

	"github.com/pgrundev/pgbot/internal/model"
)

const (
	replicaBehindWarnBytes = 1 << 30
	deadlocksWarnCount     = 5
	deadlocksWarnPerHour   = 1.0
)

// replicaBehind reports a standby far behind in WAL. It is a distance between
// two positions, so an idle primary with a caught-up standby is at zero.
func replicaBehind(c *model.Context, add func(model.Finding), tun Tunables) {
	if c.Replication == nil {
		return
	}
	var ev []string
	var worst int64
	for _, r := range c.Replication.Replicas {
		if r.SendLagB == nil { // positions not readable: NotChecked says so
			continue
		}
		behind := *r.SendLagB + r.ReplayLagB
		if behind < tun.ReplicaBehindBytes {
			continue
		}
		worst = max(worst, behind)
		where := "not replayed on the standby"
		if *r.SendLagB > r.ReplayLagB {
			where = "not sent yet"
		}
		line := fmt.Sprintf("%s: %s behind, mostly %s", orText(r.AppName, r.ClientAddr), humanBytes(behind), where)
		if r.State != "" && r.State != "streaming" {
			line += " (state " + r.State + ")"
		}
		ev = append(ev, line)
	}
	if len(ev) == 0 {
		return
	}
	add(model.Finding{
		ID: "replica_behind", Severity: model.SeverityWarn,
		Title:       fmt.Sprintf("A standby is %s of WAL behind the primary", humanBytes(worst)),
		Detail:      "This much WAL would be lost if the primary failed now, or must be replayed before the standby can take over. Until then the primary may have to keep it on disk.",
		Evidence:    cap10(ev),
		Remediation: "If it is mostly not sent, look at the network and whether the standby is catching up; if mostly not replayed, look at the standby's disk and long queries there. Watch free space in pg_wal." + whichStandby(c),
		Impact:      impact(model.DimRisk, 55, humanBytes(worst)+" behind", "pg_stat_replication: current WAL position vs sent_lsn and replay_lsn"),
		Confidence:  0.85,
	})
}

// subscriptionErrors reports apply and copy errors that are new since the
// baseline. The totals alone say nothing about now.
func subscriptionErrors(c *model.Context, add func(model.Finding)) {
	b := c.Baseline
	if c.Replication == nil || b == nil || b.Replication == nil {
		return
	}
	before := map[string]model.Subscription{}
	for _, s := range b.Replication.Subscriptions {
		before[s.Name] = s
	}
	grown := func(now, old *int64) int64 {
		if now == nil || old == nil {
			return 0
		}
		return max(0, *now-*old) // a drop is a reset
	}
	for _, s := range c.Replication.Subscriptions {
		old := before[s.Name]
		apply, sync := grown(s.ApplyErrors, old.ApplyErrors), grown(s.SyncErrors, old.SyncErrors)
		if apply+sync == 0 {
			continue
		}
		add(model.Finding{
			ID: "subscription_errors", Object: "sub:" + s.Name, Severity: model.SeverityWarn,
			Title:       fmt.Sprintf("Logical subscription %q failed %d time(s) since the previous run", s.Name, apply+sync),
			Detail:      "The worker hits an error, restarts and tries the same change again. Nothing after it is applied meanwhile, so this subscriber falls behind and the publisher keeps the WAL.",
			Evidence:    []string{fmt.Sprintf("apply errors +%d, table copy errors +%d since %s", apply, sync, b.CollectedAt.UTC().Format("2006-01-02 15:04 UTC"))},
			Remediation: "Read the error in the subscriber's log; it names the relation. Remove the conflicting row or fix the schema or privilege, and the worker continues by itself.",
			Impact:      impact(model.DimRisk, 65, fmt.Sprintf("%d errors", apply+sync), "pg_stat_subscription_stats"),
			Confidence:  0.9,
		})
	}
}

// deadlocks reports the ones that happened since the baseline.
func deadlocks(c *model.Context, add func(model.Finding)) {
	b := c.Baseline
	if b == nil || c.Health == nil || b.Health == nil || c.Health.DeadlocksTotal == nil || b.Health.DeadlocksTotal == nil {
		return
	}
	n := *c.Health.DeadlocksTotal - *b.Health.DeadlocksTotal
	hours := c.CollectedAt.Sub(b.CollectedAt).Hours()
	if n <= 0 || hours <= 0 {
		return
	}
	sev, score := model.SeverityInfo, 25.0
	if perHour := float64(n) / hours; n >= deadlocksWarnCount && perHour >= deadlocksWarnPerHour {
		sev, score = model.SeverityWarn, math.Min(70, 45+perHour)
	}
	add(model.Finding{
		ID: "deadlocks", Object: "db:" + c.Server.Database, Severity: sev,
		Title:       fmt.Sprintf("%d deadlock(s) since the previous run", n),
		Detail:      "PostgreSQL broke each one by cancelling a transaction, so an application got an error (SQLSTATE 40P01) and lost that work. Two code paths lock the same rows in a different order.",
		Evidence:    []string{fmt.Sprintf("counter %d → %d since %s", *b.Health.DeadlocksTotal, *c.Health.DeadlocksTotal, b.CollectedAt.UTC().Format("2006-01-02 15:04 UTC"))},
		Remediation: "Find both statements in the server log under \"deadlock detected\". Lock rows in one order everywhere, and retry on 40P01.",
		Impact:      impact(model.DimRisk, score, fmt.Sprintf("%d cancelled transactions", n), "pg_stat_database.deadlocks, difference between two runs"),
		Confidence:  0.95,
	})
}
