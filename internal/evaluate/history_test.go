package evaluate

import (
	"encoding/json"
	"testing"

	"github.com/pgrundev/pgbot/internal/timeline"
)

func TestHistoryKind(t *testing.T) {
	ask := func(input string) Response {
		return Do(Request{SchemaVersion: "1.0.0", Kind: "history", Input: json.RawMessage(input)}, "v")
	}
	const frame = `"now":"2026-03-01T12:00:00Z","requested":{"from":"2026-03-01T11:58:00Z","to":"2026-03-01T12:00:00Z"},"kept":{"started_at":"2026-02-01T00:00:00Z","last_end":"2026-03-01T12:00:00Z"}`
	r := ask(`{` + frame + `,"observed":{"rows":[{"at":"2026-03-01T11:58:00Z","covered":60}]},"load":{"rows":[{"step":0,"wait_class":"IO","seconds":90}]}}`)
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	a := r.Result.(*timeline.Report)
	if *a.Load.AAS != 1.5 || a.Load.Buckets[1].AAS != nil || len(a.Period.Gaps) != 1 || a.Period.Previous.Code != timeline.PreviousUnobserved {
		t.Errorf("%+v %+v", a.Period, a.Load)
	}
	if r = ask(`{}`); r.Error == nil || r.Error.Code != CodeInvalid {
		t.Errorf("%+v", r)
	}
}
