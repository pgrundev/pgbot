package findings

import (
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestBlockingSeverityFollowsTheLongestWait(t *testing.T) {
	for wait, want := range map[float64]string{0: model.SeverityWarn, 0.2: model.SeverityInfo, 29.9: model.SeverityInfo,
		30: model.SeverityWarn, 299: model.SeverityWarn, 300: model.SeverityCritical} {
		c := &model.Context{Locks: &model.Locks{BlockedCount: 2, Chains: []model.BlockingRow{{BlockedPID: 1, WaitSeconds: wait / 2}, {BlockedPID: 2, WaitSeconds: wait}}}}
		if f := has(Compute(c), "blocking_chains"); f == nil || f.Severity != want {
			t.Errorf("longest wait %.1fs: %+v, want %s", wait, f, want)
		}
	}
}
