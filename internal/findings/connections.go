package findings

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/pgrundev/pgbot/internal/model"
)

// connectionsGrowing reports connections that rose through a day and a night
// without falling back: the shape of a leak, not proof of one.
func connectionsGrowing(c *model.Context, add func(model.Finding)) {
	if c.Outlook == nil || c.Outlook.Connections == nil {
		return
	}
	g := c.Outlook.Connections
	add(model.Finding{
		ID: "connections_growing", Severity: model.SeverityInfo,
		Title:       fmt.Sprintf("Connections rose steadily from about %.0f to %.0f over %.0f hours", g.From, g.To, g.Hours),
		Detail:      "They did not fall back in between, not even overnight. If traffic did not grow in the same way, something may open connections and not close them.",
		Remediation: "Compare with the traffic. If it did not grow, look for the application whose sessions are the oldest and idle: SELECT application_name, usename, count(*), min(backend_start) FROM pg_stat_activity WHERE state = 'idle' GROUP BY 1, 2 ORDER BY 3 DESC.",
		Impact:      impact(model.DimRisk, 40, fmt.Sprintf("%.1f times as many", g.To/g.From), "average of the last quarter of the period against the first; every quarter above the one before"),
		Confidence:  0.4,
	})
}

// idleConnections reports applications that hold many slots without using them.
func idleConnections(c *model.Context, add func(model.Finding)) {
	if c.Activity == nil || c.Limits == nil || c.Limits.ConnectionsMax <= 0 {
		return
	}
	slots := cmp.Or(c.Limits.ConnectionsUsable, c.Limits.ConnectionsMax)
	idle := map[string]int{}
	for _, g := range c.Activity.Connections {
		if g.State == "idle" {
			idle[g.AppName] += g.Count
		}
	}
	var apps []string
	held := 0
	for app, n := range idle {
		if n >= idleConnectionsMin && float64(n) >= idleConnectionsShare*float64(slots) {
			apps = append(apps, app)
			held += n
		}
	}
	if len(apps) == 0 {
		return
	}
	slices.SortFunc(apps, func(a, b string) int { return cmp.Or(cmp.Compare(idle[b], idle[a]), cmp.Compare(a, b)) })
	ev := make([]string, len(apps))
	for i, a := range apps {
		ev[i] = fmt.Sprintf("%s: %d idle", orText(a, "(no application_name)"), idle[a])
	}
	share := float64(held) / float64(slots)
	add(model.Finding{
		ID: "idle_connections_high", Severity: model.SeverityInfo,
		Title:       fmt.Sprintf("%d idle connections hold %.0f%% of the slots", held, share*100),
		Detail:      "Either a pool is larger than its work needs, or connections are opened and never returned. They use memory and leave less room for a burst.",
		Evidence:    cap10(ev),
		Remediation: "Make the application's pool smaller, give it an idle timeout, or put a pooler (PgBouncer) in front.",
		Impact:      impact(model.DimCost, 25, fmt.Sprintf("%d of %d slots", held, slots), "sessions in state idle by application_name"),
		Confidence:  0.6,
	})
}
