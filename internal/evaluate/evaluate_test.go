package evaluate

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestServeAnswersEveryRequestInOrder(t *testing.T) {
	kinds = append(kinds, Kind{Name: "test-panic", Version: "1.0.0", run: func(json.RawMessage) (any, error) { panic("boom") }},
		Kind{Name: "test-echo", Version: "1.0.0", run: typed(func(in struct{ X int }) (any, error) { return in, nil })})
	defer func() { kinds = kinds[:len(kinds)-2] }()
	in := `{"evaluate_schema_version":"1.4.0","id":"a","kind":"test-echo","input":{"X":1,"new_field":2}}
{"evaluate_schema_version":"2.0.0","id":"b","kind":"test-echo","input":{}}
{"evaluate_schema_version":"1.0.0","id":"c","kind":"nope","input":{}}
{"evaluate_schema_version":"1.0.0","id":"d","kind":"test-panic","input":{}}
{"evaluate_schema_version":"1.0.0","id":"e","kind":"test-echo"}
{"evaluate_schema_version":"1.0.0","id":"f","kind":"test-echo","input":{"X":"text"}}
{"evaluate_schema_version":"1.0.0","id":"g","kind":"test-echo","input":{"X":7}}
{broken`
	var out bytes.Buffer
	if err := Serve(strings.NewReader(in), &out, "v"); !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
	want := []string{"a:", "b:unsupported", "c:unsupported", "d:internal", "e:invalid_input", "f:invalid_input", "g:", ":invalid_input"}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(want) {
		t.Fatalf("%d answers: %s", len(lines), out.String())
	}
	for i, l := range lines {
		var r Response
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		got := r.ID + ":"
		if r.Error != nil {
			got += r.Error.Code
		}
		if got != want[i] || (r.Error == nil) == (r.Result == nil) {
			t.Errorf("answer %d is %s, want %s", i, l, want[i])
		}
	}
	if err := Serve(strings.NewReader(""), &out, "v"); err == nil {
		t.Error("an empty input must be an error")
	}
}
