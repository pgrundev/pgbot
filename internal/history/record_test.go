package history

import (
	"bufio"
	"os"
	"testing"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Another program's tests can compare their reports with ours over the same
// batches: with PGBOT_RECORD_BATCHES (one batch a line) and PGBOT_RECORD_HISTORY
// (a new history file) set, this stores them as the collector would.
func TestRecordBatches(t *testing.T) {
	in, out := os.Getenv("PGBOT_RECORD_BATCHES"), os.Getenv("PGBOT_RECORD_HISTORY")
	if in == "" || out == "" {
		t.Skip("PGBOT_RECORD_BATCHES and PGBOT_RECORD_HISTORY name no files")
	}
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := Open(out, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, telemetry.MaxBatchBytes)
	for lines.Scan() {
		b, err := telemetry.Decode(lines.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		write(t, s, b)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
}
