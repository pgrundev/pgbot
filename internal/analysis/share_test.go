package analysis

import (
	"testing"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

func TestCompareQueries_shareAndTopWait(t *testing.T) {
	p := pair([]telemetry.QueryDelta{q("7", 1000, 1000), q("8", 1000, 3000)}, []telemetry.QueryDelta{q("7", 1000, 9000), q("8", 1000, 1000)})
	p.Source = SourceHistory
	p.Current.Load = []telemetry.LoadSample{{WaitClass: "none", QueryID: "7", Seconds: 10, Samples: 5}, {WaitClass: "IO", WaitEvent: "IO:DataFileRead", QueryID: "7", Seconds: 30, Samples: 15}}
	c := CompareQueries(p, nil)
	ch := change(t, c, "7")
	if c.Source != SourceHistory || ch.Baseline.Share != 0.25 || ch.Current.Share != 0.9 || ch.Current.TopWait != "IO:DataFileRead" || ch.Baseline.TopWait != "" {
		t.Errorf("%s %+v %+v", c.Source, ch.Baseline, ch.Current)
	}
}
