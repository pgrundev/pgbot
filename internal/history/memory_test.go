package history

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func TestMemory(t *testing.T) {
	now := t0.Add(10 * 24 * time.Hour)
	s := open(t, filepath.Join(t.TempDir(), "h.db"), now, Limits{Detail: 30 * 24 * time.Hour})
	batch := func(ago time.Duration, active float64, mem *float64) *telemetry.Batch {
		b := minute(now.Add(-ago), 1, 60)
		b.Metrics = append(b.Metrics, telemetry.Metric{Name: "pg_sessions", Kind: "gauge", Unit: "sessions", At: b.Start.Add(time.Second), Value: active, Dims: map[string]string{"state": "active"}},
			telemetry.Metric{Name: "pg_sessions", Kind: "gauge", Unit: "sessions", At: b.Start.Add(time.Second), Value: 500, Dims: map[string]string{"state": "idle"}})
		if mem != nil {
			b.Host = &telemetry.HostSample{Source: "linux_proc", Scope: "vm", Mapping: "operator_asserted", At: b.Start, IntervalSeconds: 60, MemTotalBytes: mem}
		}
		return b
	}
	gb := func(n float64) *float64 { n *= 1 << 30; return &n }
	write(t, s, batch(8*24*time.Hour, 90, gb(4)), batch(48*time.Hour, 40, gb(8)), batch(24*time.Hour, 12, gb(16)), batch(time.Hour, 7, nil))
	peak, host, err := s.Memory("f1", now)
	if err != nil {
		t.Fatal(err)
	}
	if peak == nil || peak.Sessions != 40 || peak.ObservedSeconds != 180 || peak.Source != model.PeakFromHistory {
		t.Errorf("%+v", peak)
	}
	if host == nil || host.TotalBytes != 16<<30 || host.Scope != "vm" {
		t.Errorf("%+v", host)
	}
	if peak, host, err := s.Memory("another", now); peak != nil || host != nil || err != nil {
		t.Errorf("nothing was measured there: %+v %+v %v", peak, host, err)
	}
}
