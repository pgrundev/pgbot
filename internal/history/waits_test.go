package history

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

func TestWaits(t *testing.T) {
	now := t0.Add(time.Hour)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{})
	b := minute(t0, 1, 60)
	b.Load = []telemetry.LoadSample{{WaitClass: "Lock", WaitEvent: "tuple", QueryID: "7", Seconds: 50, Samples: 5}, {WaitClass: "none", Seconds: 1, Samples: 1}}
	b.Sessions = []telemetry.SessionSample{{PID: 2, BackendStart: t0, At: t0, State: "active", QueryID: "7"}, {PID: 1, BackendStart: t0, At: t0, State: "idle in transaction"}}
	b.Blocking = []telemetry.BlockEdge{{At: t0, WaiterPID: 2, WaiterBackendStart: t0, BlockerPID: 1, BlockerBackendStart: t0, WaitSeconds: 3}}
	write(t, s, b)

	w, err := s.Waits("f1", now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if !w.Has(7) || w.Has(8) || len(w.Load) != 1 || w.Load[0].Samples != 5 {
		t.Errorf("load %+v", w.Load)
	}
	if len(w.Blocking) != 1 || w.Blocking[0].Root.PID != 1 || w.Blocking[0].Root.Waiters[0].QueryID != "7" {
		t.Errorf("blocking %+v", w.Blocking)
	}
	if w, err := s.Waits("f1", now.Add(-time.Minute), now); err != nil || w.Has(7) {
		t.Errorf("outside the period: %+v %v", w, err)
	}
	if _, err := s.Waits("other", t0, now); !errors.Is(err, ErrNoHistory) {
		t.Errorf("another database: %v", err)
	}
}
