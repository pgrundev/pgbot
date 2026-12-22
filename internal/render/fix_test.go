package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestTerminal_showsTheFixWhole(t *testing.T) {
	long := "CREATE INDEX CONCURRENTLY orders_customer_id_idx ON public.orders (customer_id, " + strings.Repeat("x", 90) + ");"
	c := sampleContextForFormats()
	c.Findings[0].Fix = &model.Fix{SQL: long + "\nSELECT 2;", Risk: model.RiskLow, Notes: []string{"read this first"}}
	var buf bytes.Buffer
	if err := Terminal(&buf, c, Options{Full: true, Width: 80}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{long + "\n", "SELECT 2;", "low risk", "does not run it", "read this first"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("no %q in:\n%s", want, buf.String())
		}
	}
}
