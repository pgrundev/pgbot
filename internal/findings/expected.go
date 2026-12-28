package findings

import (
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

// expectedOn lists, per detected provider, the findings whose generic reading is
// wrong there: the state is how the platform is built, and the user can't and
// shouldn't change it. They move to Context.ProviderExpected with the reason, so
// they stay visible without costing health score or failing --fail-on.
var expectedOn = map[string]map[string]string{
	"neon": {
		"fsync_off":                   "Neon acknowledges a commit once a quorum of safekeepers has the WAL. The compute's local disk is a disposable cache, so fsync on it is not the durability path.",
		"full_page_writes_off":        "Neon's pageserver rebuilds pages from the WAL stream. The compute never crash-recovers from its own data files, so torn pages there can't corrupt anything.",
		"ignore_checksum_failure_on":  "This applies to pages on the compute, not to the durable copy, which Neon's storage layer protects itself.",
		"checksums_disabled":          "Postgres data checksums cover the compute's own files, not the durable copy, which Neon's storage layer protects itself.",
		"archiving_disabled":          "Neon keeps the WAL in its own storage and offers point-in-time restore from it, so archive_mode isn't used. How far back you can restore is the project's history window, set in the Neon console.",
		"connections_overprovisioned": "Neon sets max_connections from the compute size, so it can't be lowered on its own.",
		"sync_rep_degraded":           "synchronous_standby_names is Neon's own walproposer. Commits wait for safekeepers, which don't appear as standbys in pg_stat_replication.",
	},
}

// splitExpected separates the findings that are normal on the detected provider.
func splitExpected(c *model.Context, fs []model.Finding) (kept []model.Finding, expected []model.ExpectedFinding) {
	reasons := expectedOn[c.Server.Provider]
	if len(reasons) == 0 {
		return fs, nil
	}
	for _, f := range fs {
		why, ok := reasons[f.ID]
		// A standby list the user configured is theirs to keep healthy.
		if f.ID == "sync_rep_degraded" && !strings.EqualFold(strings.TrimSpace(settingParam(c, "synchronous_standby_names")), "walproposer") {
			ok = false
		}
		if !ok {
			kept = append(kept, f)
			continue
		}
		expected = append(expected, model.ExpectedFinding{ID: f.ID, Title: f.Title, Explanation: why})
	}
	return kept, expected
}
