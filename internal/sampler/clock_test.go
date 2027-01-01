package sampler

import (
	"context"
	"testing"
	"time"
	"unsafe"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func clockSampler(t *testing.T, at time.Time) *Sampler {
	t.Helper()
	s, err := New(Config{CollectorID: "c", Cadence: Cadence{Activity: 10 * time.Second}, Known: &telemetry.Target{Fingerprint: "f"},
		Connect: func(context.Context) (*conn.Target, error) { return nil, errNotConnected }, Fingerprint: func(*conn.Target) string { return "f" }})
	if err != nil {
		t.Fatal(err)
	}
	s.setClock(at)
	return s
}

// Setting the source clock back must not count time twice: a batch cannot hold
// more load than its own length allows.
func TestClockStepBackCountsNoTimeTwice(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := clockSampler(t, t0)
	one := []Proc{{Class: "none", QueryID: "1"}} // always exactly one active session
	for _, at := range []int{0, 10, 20, 30, 40, 50 /* back 30 */, 30, 40, 50, 60} {
		s.load.Observe(t0.Add(time.Duration(at)*time.Second), one)
	}
	s.cut(t0.Add(time.Minute))
	b := (<-s.out).Batch
	if got := b.Load[0].Seconds / b.Coverage.CoveredSeconds; b.Coverage.CoveredSeconds > 60 || got < 0.99 || got > 1.01 {
		t.Errorf("%.1f load seconds in %.1f covered: %.2f average active sessions, want 1", b.Load[0].Seconds, b.Coverage.CoveredSeconds, got)
	}
}

// The local wall clock may be corrected at any time. Between two looks at the
// source clock only elapsed time counts.
func TestLocalClockJumpDoesNotMoveTheSourceClock(t *testing.T) {
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := clockSampler(t, t0)
	// As if the wall clock had been set an hour ahead since: the remembered wall
	// time is an hour back, the monotonic reading is not. (time.Time keeps the wall
	// seconds above bit 30 when it has a monotonic reading.)
	*(*uint64)(unsafe.Pointer(&s.syncedAt)) -= 3600 << 30
	if jump := time.Now().Round(0).Sub(s.syncedAt.Round(0)); jump < 59*time.Minute {
		t.Fatalf("the jump was not simulated: %s", jump)
	}
	if d := s.now().Sub(t0); d > time.Minute {
		t.Errorf("the source clock moved by %s", d)
	}
}
