package pglog

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type flakyFiles struct {
	data  string
	fails map[int64]bool // offsets whose next read fails
}

func (f *flakyFiles) Source() string { return "test" }
func (f *flakyFiles) List(context.Context) ([]LogFile, error) {
	return []LogFile{{Name: "a.log", Size: int64(len(f.data))}}, nil
}
func (f *flakyFiles) ReadAt(_ context.Context, _ string, off, n int64) ([]byte, error) {
	if f.fails[off] {
		delete(f.fails, off)
		return nil, errors.New("timeout")
	}
	return []byte(f.data[off:min(off+n, int64(len(f.data)))]), nil
}

// A read that fails in the middle of a backlog must not take the records with it
// that were read before: the position is already behind them.
func TestTail_keepsRecordsReadBeforeAnError(t *testing.T) {
	line := "2026-03-01 10:00:00.000 UTC [7] LOG:  " + strings.Repeat("x", 200) + "\n"
	const n = 8000 // more than one chunk
	f := &flakyFiles{data: strings.Repeat(line, n), fails: map[int64]bool{maxReadChunk: true}}
	tail, err := NewTail(f, Options{}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	got, failed := 0, 0
	for range 10 {
		recs, _, err := tail.Read(context.Background(), 8<<20)
		if err != nil { // what a poller does: report it and try again later
			failed++
			continue
		}
		got += len(recs)
	}
	if got += len(tail.Finish()); got != n || failed > 1 {
		t.Errorf("%d of %d records, %d errors", got, n, failed)
	}
}

func TestTail_repeatsALastingError(t *testing.T) {
	f := &flakyFiles{data: strings.Repeat("2026-03-01 10:00:00.000 UTC [7] LOG:  m\n", 3), fails: map[int64]bool{0: true}}
	tail, err := NewTail(f, Options{}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tail.Read(context.Background(), 1<<20); err == nil {
		t.Error("the error was hidden")
	}
}
