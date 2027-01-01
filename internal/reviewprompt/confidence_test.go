package reviewprompt

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestAConfidenceNobodyGaveIsNotZero(t *testing.T) {
	for given, want := range map[float64]string{0: "confidence not known.", 0.8: "confidence 80%."} {
		b, err := Build(Input{Finding: &model.Finding{ID: "slow_query", Severity: "warn", Title: "Slow", Confidence: given}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.Text, want) || (b.Inferred.Confidence == nil) != (given == 0) {
			t.Errorf("%v: %v %s", given, b.Inferred.Confidence, b.Text)
		}
	}
}
