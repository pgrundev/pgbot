package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type jsonSchema struct {
	Ref        string                 `json:"$ref"`
	Defs       map[string]*jsonSchema `json:"$defs"`
	Type       string                 `json:"type"`
	Properties map[string]*jsonSchema `json:"properties"`
	Required   []string               `json:"required"`
	Items      *jsonSchema            `json:"items"`
	Extra      json.RawMessage        `json:"additionalProperties"`
}

// UnmarshalJSON accepts the schema "true", which allows anything.
func (s *jsonSchema) UnmarshalJSON(b []byte) error {
	if string(b) == "true" {
		return nil
	}
	type plain jsonSchema
	return json.Unmarshal(b, (*plain)(s))
}

func (s *jsonSchema) resolve(root *jsonSchema) *jsonSchema {
	for s != nil && s.Ref != "" {
		s = root.Defs[strings.TrimPrefix(s.Ref, "#/$defs/")]
	}
	return s
}

// values is the schema of a map's values, nil for a plain object.
func (s *jsonSchema) values() *jsonSchema {
	var v jsonSchema
	if len(s.Extra) == 0 || s.Extra[0] != '{' || json.Unmarshal(s.Extra, &v) != nil {
		return nil
	}
	return &v
}

func readSchema(t *testing.T, path string) *jsonSchema {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s jsonSchema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return &s
}

// olderSchemas are the published versions of one document, the newest last.
func olderSchemas(t *testing.T, document string) (older []string, newest string) {
	t.Helper()
	files, err := filepath.Glob("../../schema/pgbot-" + document + "-1.*.json") // sorted by name; minor versions are single digits
	if err != nil || len(files) < 2 {
		t.Fatalf("%s: %v %v", document, files, err)
	}
	return files[:len(files)-1], files[len(files)-1]
}

// stillReads lists where a consumer written for old cannot read doc: a required
// field that is gone or a value of another type. Fields it never heard of are
// ignored, as the contract asks of readers.
func stillReads(root, old *jsonSchema, doc any, path string) (bad []string) {
	old = old.resolve(root)
	if old == nil {
		return nil
	}
	got := map[bool]string{true: "null"}[doc == nil]
	switch v := doc.(type) {
	case map[string]any:
		got = "object"
		for _, r := range old.Required {
			if _, ok := v[r]; !ok {
				bad = append(bad, path+"."+r+" is missing")
			}
		}
		for k, x := range v {
			if p := old.Properties[k]; p != nil {
				bad = append(bad, stillReads(root, p, x, path+"."+k)...)
			} else if e := old.values(); e != nil {
				bad = append(bad, stillReads(root, e, x, path+"."+k)...)
			}
		}
	case []any:
		got = "array"
		for i, x := range v {
			bad = append(bad, stillReads(root, old.Items, x, fmt.Sprintf("%s[%d]", path, i))...)
		}
	case string:
		got = "string"
	case bool:
		got = "boolean"
	case json.Number:
		if got = "integer"; strings.ContainsAny(v.String(), ".eE") {
			got = "number"
		}
	}
	if old.Type != "" && got != old.Type && !(got == "integer" && old.Type == "number") {
		bad = append(bad, fmt.Sprintf("%s is %s, was %s", path, got, old.Type))
	}
	return bad
}

// lost lists what the current schema took away from an older one, in every
// field, also those today's sample document does not contain.
func lost(oldRoot, old, newRoot, now *jsonSchema, path string, seen map[string]bool) (bad []string) {
	if old == nil || seen[old.Ref] {
		return nil
	}
	if old.Ref != "" {
		seen[old.Ref] = true
	}
	old, now = old.resolve(oldRoot), now.resolve(newRoot)
	if now == nil {
		return []string{path + " is gone"}
	}
	if old.Type != "" && old.Type != now.Type && !(old.Type == "number" && now.Type == "integer") {
		return []string{fmt.Sprintf("%s was %s, is %q", path, old.Type, now.Type)}
	}
	required := map[string]bool{}
	for _, r := range now.Required {
		required[r] = true
	}
	for _, r := range old.Required {
		if !required[r] {
			bad = append(bad, path+"."+r+" was always there and can now be missing")
		}
	}
	for k, p := range old.Properties {
		if now.Properties[k] == nil {
			bad = append(bad, path+"."+k+" is gone")
			continue
		}
		bad = append(bad, lost(oldRoot, p, newRoot, now.Properties[k], path+"."+k, seen)...)
	}
	if old.Items != nil {
		bad = append(bad, lost(oldRoot, old.Items, newRoot, now.Items, path+"[]", seen)...)
	}
	if e := old.values(); e != nil {
		bad = append(bad, lost(oldRoot, e, newRoot, now.values(), path+"{}", seen)...)
	}
	return bad
}

func TestSchemas_onlyGrowWithinOneMajorVersion(t *testing.T) {
	for _, document := range []string{"context", "advise"} {
		older, newest := olderSchemas(t, document)
		now := readSchema(t, newest)
		for _, f := range older {
			old := readSchema(t, f)
			for _, b := range lost(old, old, now, now, filepath.Base(f), map[string]bool{}) {
				t.Error(b)
			}
		}
	}
	// The checks themselves must be able to fail.
	old, now := &jsonSchema{}, &jsonSchema{}
	_ = json.Unmarshal([]byte(`{"type":"object","required":["a","b"],"properties":{"a":{"type":"string"},"b":{"type":"integer"},"c":{"type":"string"}}}`), old)
	_ = json.Unmarshal([]byte(`{"type":"object","required":["a"],"properties":{"a":{"type":"integer"},"b":{"type":"integer"}}}`), now)
	if bad := lost(old, old, now, now, "x", map[string]bool{}); len(bad) != 3 {
		t.Errorf("lost: %q", bad)
	}
	if bad := stillReads(old, old, map[string]any{"a": true, "new": 1}, "x"); len(bad) != 2 {
		t.Errorf("stillReads: %q", bad)
	}
}

// Today's real output, read by consumers of every earlier version.
func TestIntegration_olderConsumersReadTodaysOutput(t *testing.T) {
	dsn, db := fixtureDB(t, 160000, `CREATE EXTENSION pg_stat_statements`, `CREATE EXTENSION hypopg`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL, note text)`,
		`INSERT INTO orders (customer_id, note) SELECT g%20000, repeat('x', 200) FROM generate_series(1,100000) g`, `SELECT pg_stat_force_next_flush()`, `ANALYZE orders`)
	repeat(t, db, 40, `SELECT id FROM orders WHERE customer_id = $1`, func(i int) any { return i })
	bin, state := buildPGBot(t), t.TempDir()
	run := func(args ...string) map[string]any {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "DATABASE_URL="+dsn, "XDG_STATE_HOME="+state)
		out, err := cmd.Output()
		if ee, ok := err.(*exec.ExitError); err != nil && (!ok || ee.ExitCode() > 2) {
			t.Fatalf("%v: %v", args, err)
		}
		dec := json.NewDecoder(strings.NewReader(string(out)))
		dec.UseNumber()
		doc := map[string]any{}
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return doc
	}
	run("inspect", "--json") // so that the second one has a previous run
	for document, doc := range map[string]map[string]any{"context": run("inspect", "--json"), "advise": run("advise", "--json")} {
		if recs, ok := doc["recommendations"].([]any); document == "advise" && (!ok || len(recs) == 0) {
			t.Errorf("advise has nothing to read: %v", doc)
		}
		older, _ := olderSchemas(t, document)
		for _, f := range older {
			s := readSchema(t, f)
			for _, b := range stillReads(s, s, doc, filepath.Base(f)) {
				t.Error(b)
			}
		}
	}
}
