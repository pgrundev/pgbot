package waitevent

import (
	"strings"
	"testing"
)

func TestExplain(t *testing.T) {
	for _, c := range []struct {
		typ, event, matched, class, says string
	}{
		{"IO", "DataFileRead", ByEvent, "IO", "shared_buffers"},
		{"IO", "WALSync", ByEvent, "IO", "WAL is safely on storage"}, // to 16
		{"IO", "WalSync", ByEvent, "IO", "WAL is safely on storage"}, // from 17
		{"IPC", "BufferIO", ByEvent, "IO", "another session is reading"},
		{"LWLock", "buffer_io", ByEvent, "IO", "another session is reading"},
		{"IO", "SlruRead", ByType, "IO", "waits for storage"},
		{"", "", ByType, "", "reported no wait"},
		{"CPU", "", ByType, "", "reported no wait"},
		{"Quantum", "Foam", Unknown, "Quantum", "does not know"},
	} {
		x := Explain(Event{c.typ, c.event})
		if x.Matched != c.matched || x.Class != c.class || !strings.Contains(x.Meaning, c.says) {
			t.Errorf("%s:%s: %+v", c.typ, c.event, x)
		}
	}
	if !Explain(Event{"Activity", "AutovacuumMain"}).Idle || Explain(Event{"Client", "ClientRead"}).Idle {
		t.Error("idle")
	}
}

func TestTextsAreComplete(t *testing.T) {
	all := All()
	if len(all) != len(events)+len(types) {
		t.Errorf("%d", len(all))
	}
	for _, x := range all {
		if x.Meaning == "" || x.NextStep == "" && x.Type != "Activity" && !strings.Contains("walsenderwaitforwal checkpointwritedelay", x.Event.Event) {
			t.Errorf("%+v", x)
		}
		for _, s := range []string{x.Meaning, x.NextStep} {
			if s != "" && !strings.HasSuffix(s, ".") || strings.Contains(s, "  ") {
				t.Errorf("%s:%s %q", x.Type, x.Event.Event, s)
			}
		}
	}
}
