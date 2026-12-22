package pglog

import (
	"context"
	"testing"
	"time"
)

// Plain text logs without session ids: records that look alike at one instant are
// told apart by counting them. The count must survive what lies between them.
func TestEqualRecordsAtOneInstantAreAllKept(t *testing.T) {
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	rec := Record{Time: at, Severity: "ERROR", SQLState: "22012", Message: "division by zero", PID: 7, Database: "app"}
	other := rec
	other.Time, other.PID = at.Add(time.Millisecond), 8
	id := func(g *Ingest, r Record) string {
		ev, _, ok := g.Add(r)
		if !ok {
			t.Fatal("not kept")
		}
		return ev.EventID
	}
	g := &Ingest{Database: "app"}
	first := id(g, rec)
	id(g, other) // written in between by another process
	second := id(g, rec)
	if second == first {
		t.Error("a record of another process in between made two events one")
	}
	tail, err := NewTail(&flakyFiles{data: "x\n"}, Options{}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tail.Read(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	cursor := g.Save(tail.Cursor())
	if _, err := NewTail(&flakyFiles{}, Options{}, cursor, false); err != nil {
		t.Fatal(err)
	}
	after := &Ingest{Database: "app"} // the collector was restarted here
	after.Resume(cursor)
	if again := id(after, rec); again == first || again == second {
		t.Error("after a restart the next record repeats an id that is already stored")
	}
}
