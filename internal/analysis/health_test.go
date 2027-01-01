package analysis

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

// The document answers with the score, the trends and the owner's suppressions,
// and does not believe a score that came with the snapshot.
func TestAnalyzeInput_healthAndOutlook(t *testing.T) {
	c := snap()
	c.Server.HasPgMonitor = true
	c.Health = &model.Health{Section: model.Section{Exactness: model.ExactnessSampled}}
	c.Tables.DBSizeBytes = 2000
	c.Limits = &model.Limits{Section: model.Section{Exactness: model.ExactnessScraped}, ConnectionsUsed: 99, ConnectionsMax: 100}
	wrong := 100
	c.HealthScore = &model.HealthScore{Score: &wrong, State: model.HealthHealthy}
	in := Input{SchemaVersion: SchemaVersion, Snapshot: c, History: &model.Past{}}
	for i := range 10 {
		in.History.DatabaseBytes = append(in.History.DatabaseBytes, model.Point{At: c.CollectedAt.Add(-time.Duration(10-i) * 24 * time.Hour), Value: 1000 + 100*float64(i)})
	}
	ask := func() *Report {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		got, ev, err := ReadInput(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		return AnalyzeInput(got, ev)
	}
	r := ask()
	if r.HealthScore == nil || r.HealthScore.Score == nil || *r.HealthScore.Score == 100 || r.HealthScore.State != model.HealthCritical {
		t.Fatalf("%+v", r.HealthScore)
	}
	if o := r.Outlook; o == nil || o.DatabaseSize == nil || o.DatabaseSize.BytesPerDay != 100 {
		t.Errorf("%+v", o)
	}
	before := *r.HealthScore.Score
	c.Findings = []model.Finding{{ID: "connection_saturation", Severity: model.SeverityCritical, Suppressed: true}}
	r = ask()
	if *r.HealthScore.Score != before+10 || r.HealthScore.State == model.HealthCritical {
		t.Errorf("suppressed by its owner: %+v, before %d", r.HealthScore, before)
	}
}
