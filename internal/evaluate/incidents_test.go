package evaluate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func ask(t *testing.T, kind, input string, result any) Response {
	t.Helper()
	r := Do(Request{SchemaVersion: SchemaVersion, Kind: kind, Input: json.RawMessage(input)}, "v")
	raw, err := json.Marshal(r.Result)
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		if err := json.Unmarshal(raw, result); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestIncidentsOverTheContract(t *testing.T) {
	const batch = `"now":"2026-01-01T00:01:01Z","batch":{"telemetry_schema_version":"1.9.0","start":"2026-01-01T00:00:00Z","end":"2026-01-01T00:01:00Z",
		"coverage":{"wall_seconds":60,"covered_seconds":60,"polls":6},"metrics":[{"name":"a_later_metric","kind":"gauge","unit":"x","at":"2026-01-01T00:00:59Z","value":1}],
		"blocking":[{"at":"2026-01-01T00:00:59Z","waiter_pid":2,"blocker_pid":1,"wait_seconds":40}]}`
	var out struct {
		Evaluated   bool
		Transitions []map[string]any
		State       json.RawMessage
	}
	if r := ask(t, "incidents", `{`+batch+`}`, &out); r.Error != nil || !out.Evaluated || len(out.Transitions) != 1 {
		t.Fatalf("%+v %+v", r.Error, out)
	}
	for _, field := range []string{"action", "kind", "key", "episode", "severity", "title", "unit", "observed", "peak", "expected", "at", "opened_at", "coverage", "evidence",
		"next_step", "observed_text", "expected_text", "quality"} {
		if _, ok := out.Transitions[0][field]; !ok {
			t.Errorf("a transition has no %s", field)
		}
	}
	for _, field := range []string{`"last_end"`, `"observed_seconds"`, `"signals":[`, `"incidents":[`, `"baselines":[`} {
		if !strings.Contains(string(out.State), field) {
			t.Errorf("the state has no %s: %s", field, out.State)
		}
	}
	for _, bad := range []string{`{}`, `{"now":"2026-01-01T00:00:00Z"}`, `{"now":"2026-01-01T00:00:00Z","batch":{"telemetry_schema_version":"2.0.0"}}`} {
		if r := ask(t, "incidents", bad, nil); r.Error == nil || r.Error.Code != CodeInvalid {
			t.Errorf("%s: %+v", bad, r.Error)
		}
	}
	var rules struct {
		Rules    []struct{ Kind string }
		Problems []struct{ Kind, Message string }
	}
	ask(t, "incident_rules", `{"rules":[{"kind":"deadlocks","threshold":-1}]}`, &rules)
	if len(rules.Rules) < 15 || len(rules.Problems) != 1 || rules.Problems[0].Message == "" {
		t.Errorf("%+v", rules)
	}
	if !slices.ContainsFunc(Kinds(), func(k Kind) bool { return k.Name == "incidents" && k.Defaults != nil }) {
		t.Error("--describe does not show the defaults")
	}
}
