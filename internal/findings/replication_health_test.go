package findings

import (
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestReplicaBehind(t *testing.T) {
	b := func(v int64) *int64 { return &v }
	for name, c := range map[string]struct {
		row  model.ReplicaRow
		want bool
	}{
		"idle and caught up": {model.ReplicaRow{State: "streaming", SendLagB: b(0), ReplyAgeSec: new(float64)}, false},
		"a little behind":    {model.ReplicaRow{State: "streaming", SendLagB: b(1 << 20), ReplayLagB: 1 << 24}, false},
		"not sent":           {model.ReplicaRow{State: "catchup", SendLagB: b(3 << 30)}, true},
		"not replayed":       {model.ReplicaRow{State: "streaming", SendLagB: b(0), ReplayLagB: 2 << 30}, true},
		"positions hidden":   {model.ReplicaRow{}, false},
	} {
		got := has(Compute(&model.Context{Replication: &model.Replication{Replicas: []model.ReplicaRow{c.row}}}), "replica_behind") != nil
		if got != c.want {
			t.Errorf("%s: fired = %v, want %v", name, got, c.want)
		}
	}
}

func TestDeadlocksAndSubscriptionErrors_onlyTheIncrease(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	snap := func(at time.Time, dead, apply int64) *model.Context {
		return &model.Context{CollectedAt: at, Health: &model.Health{DeadlocksTotal: n(dead)},
			Replication: &model.Replication{Subscriptions: []model.Subscription{{Name: "s", WorkerRunning: true, ApplyErrors: n(apply), SyncErrors: n(0)}}}}
	}
	run := func(old, now *model.Context) (d, s *model.Finding) {
		now.Baseline = old
		fs := Compute(now)
		return has(fs, "deadlocks"), has(fs, "subscription_errors")
	}
	if d, s := run(nil, snap(at, 900, 900)); d != nil || s != nil {
		t.Error("a total without a baseline says nothing about now")
	}
	if d, s := run(snap(at, 900, 9), snap(at.Add(time.Hour), 900, 9)); d != nil || s != nil {
		t.Error("nothing new, nothing to say")
	}
	if d, s := run(snap(at, 900, 9), snap(at.Add(time.Hour), 2, 0)); d != nil || s != nil {
		t.Error("a counter that fell was reset")
	}
	if d, s := run(snap(at, 1, 1), snap(at.Add(24*time.Hour), 2, 4)); d == nil || d.Severity != model.SeverityInfo || s == nil || s.Object != "sub:s" {
		t.Errorf("one deadlock a day is a note, three apply errors a warning: %+v %+v", d, s)
	}
	if d, _ := run(snap(at, 0, 0), snap(at.Add(time.Hour), 20, 0)); d == nil || d.Severity != model.SeverityWarn {
		t.Errorf("twenty an hour is a warning: %+v", d)
	}
}
