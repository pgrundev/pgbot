package plan

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func importFixture(t *testing.T, name string) *Document {
	t.Helper()
	d, err := Import(fixture(t, name), ImportOptions{})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return d
}

// Every fixture came from a real server. The captured statements carry canaries
// in a literal, a comment and a bind value; none may survive.
func TestImport_realPlansLoseEveryConstant(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	if len(files) < 7 {
		t.Fatalf("only %d fixtures", len(files))
	}
	for _, f := range files {
		d := importFixture(t, filepath.Base(f))
		js, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"CANARY", "4242", "777123"} {
			if strings.Contains(string(js), leak) {
				t.Errorf("%s: %q survived in %s", f, leak, js)
			}
		}
		back, err := DecodeDocument(js)
		if err != nil {
			t.Fatalf("%s: decode: %v", f, err)
		}
		if js2, _ := json.Marshal(back); string(js) != string(js2) {
			t.Errorf("%s changed in a round trip:\n%s\n%s", f, js, js2)
		}
	}
}

func TestImport_modeAndEvidence(t *testing.T) {
	for _, c := range []struct {
		file            string
		mode, source    string
		timing, buffers bool
	}{
		{"pg16_estimated.json", ModeEstimated, SourceImport, false, false},
		{"pg16_timing_off.json", ModeExecuted, SourceImport, false, true},
		{"pg16_before.json", ModeExecuted, SourceImport, true, true},
		{"pg18_before.json", ModeExecuted, SourceImport, true, true},
		{"pg16_auto_explain.json", ModeExecuted, SourceAutoExplain, true, true},
	} {
		d := importFixture(t, c.file)
		if d.Mode != c.mode || d.Source != c.source || d.HasTiming != c.timing || d.HasBuffers != c.buffers {
			t.Errorf("%s: mode=%s source=%s timing=%v buffers=%v", c.file, d.Mode, d.Source, d.HasTiming, d.HasBuffers)
		}
	}
}

func TestImport_autoExplainRecord(t *testing.T) {
	at := time.Date(2026, 12, 22, 4, 32, 55, 0, time.UTC)
	d, err := Import(fixture(t, "pg16_auto_explain.json"), ImportOptions{ObservedAt: at, Source: SourceAutoExplain, VersionNum: 160016})
	if err != nil {
		t.Fatal(err)
	}
	if want := "SELECT id FROM orders WHERE customer_id = $1 AND note <> '?' LIMIT ?"; strings.TrimSpace(d.Query) != want {
		t.Errorf("query %q", d.Query)
	}
	ms := 34.929
	d.DurationMS = &ms
	r, err := d.Record()
	if err != nil {
		t.Fatal(err)
	}
	if r.PlanID != d.PlanID || r.Mode != ModeExecuted || !r.HasTiming || !r.HasBuffers || !r.ObservedAt.Equal(at) || *r.DurationMS != ms {
		t.Errorf("record %+v", r)
	}
	if _, err := DecodeDocument(r.Plan); err != nil {
		t.Errorf("the record's plan must decode: %v", err)
	}
	// The same log record delivered twice is one plan; another moment is another.
	again, _ := Import(fixture(t, "pg16_auto_explain.json"), ImportOptions{ObservedAt: at, Source: SourceAutoExplain, VersionNum: 160016})
	later, _ := Import(fixture(t, "pg16_auto_explain.json"), ImportOptions{ObservedAt: at.Add(time.Second), Source: SourceAutoExplain})
	if again.PlanID != d.PlanID || later.PlanID == d.PlanID {
		t.Errorf("ids: %s %s %s", d.PlanID, again.PlanID, later.PlanID)
	}
}

func TestStructureHash_ignoresNumbersAndVerbosity(t *testing.T) {
	est, off, before, after := importFixture(t, "pg16_estimated.json"), importFixture(t, "pg16_timing_off.json"),
		importFixture(t, "pg16_before.json"), importFixture(t, "pg16_after.json")
	if est.StructureHash != off.StructureHash || est.StructureHash != before.StructureHash {
		t.Errorf("same shape, different hashes: %s %s %s", est.StructureHash, off.StructureHash, before.StructureHash)
	}
	if after.StructureHash == before.StructureHash {
		t.Error("a new index changed the scan but not the hash")
	}
}

func TestImport_spill(t *testing.T) {
	disk := false
	importFixture(t, "pg16_spill.json").Root.Walk(func(n *DocNode, _ int) {
		disk = disk || n.SpaceType == "Disk" || n.DiskUsageKB != nil && *n.DiskUsageKB > 0
	})
	if !disk {
		t.Error("the fixture spills to disk; the document does not say so")
	}
}

func TestImport_queryLinkage(t *testing.T) {
	js := func(id string) []byte {
		return []byte(`{"Plan":{"Node Type":"Result"},"Query Identifier":` + id + `}`)
	}
	for _, c := range []struct{ inPlan, given, id, linkage string }{
		{"-7673539459992577289", "", "-7673539459992577289", LinkQueryID}, // exact beyond float64
		{"5", "5", "5", LinkQueryID},
		{"5", "6", "", LinkAmbiguous},
		{"0", "", "", LinkNone},
	} {
		d, err := Import(js(c.inPlan), ImportOptions{QueryID: c.given})
		if err != nil || d.QueryID != c.id || d.Linkage != c.linkage {
			t.Errorf("%+v: got %q %q %v", c, d.QueryID, d.Linkage, err)
		}
	}
}

func TestImport_refuses(t *testing.T) {
	deep := strings.Repeat(`{"Node Type":"Append","Plans":[`, MaxDepth+2) + `{"Node Type":"Result"}` + strings.Repeat(`]}`, MaxDepth+2)
	wide := `{"Node Type":"Append","Plans":[` + strings.Repeat(`{"Node Type":"Result"},`, MaxNodes) + `{"Node Type":"Result"}]}`
	for name, c := range map[string]struct {
		js    string
		large bool
	}{
		"oversized":     {strings.Repeat(" ", MaxInputBytes+1), true},
		"too deep":      {`{"Plan":` + deep + `}`, true},
		"nested arrays": {strings.Repeat("[", 100000), true},
		"too many":      {`{"Plan":` + wide + `}`, true},
		"truncated":     {`[{"Plan":{"Node Type":"Seq Scan","Filter":"(a = 'CANARY`, false},
		"text format":   {"Seq Scan on orders  (cost=0.00..1.00 rows=1 width=4)", false},
		"no plan":       {`{"Query Text":"SELECT 'CANARY'"}`, false},
		"no node type":  {`{"Plan":{"Filter":"x"}}`, false},
		"bad child":     {`{"Plan":{"Node Type":"Append","Plans":["CANARY"]}}`, false},
		"two plans":     {`[{"Plan":{"Node Type":"Result"}},{"Plan":{"Node Type":"Result"}}]`, false},
		"trailing":      {`{"Plan":{"Node Type":"Result"}} {"CANARY":1}`, false},
		"empty":         {``, false},
	} {
		d, err := Import([]byte(c.js), ImportOptions{})
		if err == nil {
			t.Errorf("%s: accepted %+v", name, d)
			continue
		}
		if errors.Is(err, ErrTooLarge) != c.large {
			t.Errorf("%s: wrong error class: %v", name, err)
		}
		if strings.Contains(err.Error(), "CANARY") {
			t.Errorf("%s: the error quotes the input: %v", name, err)
		}
	}
}

func TestImport_dropsPrivateFields(t *testing.T) {
	d, err := Import([]byte(`{"Query Text":"SELECT 1","Query Parameters":"$1 = 'CANARY'","Settings":{"work_mem":"4MB","search_path":"CANARY","enable_seqscan":"off"},
		"Plan":{"Node Type":"Function Scan","Alias":"f\u001b[2J","Output":["'CANARY'"],"Function Call":"f('CANARY')","Remote SQL":"SELECT 'CANARY'","CANARY":1}}`), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(d)
	if strings.Contains(string(js), "CANARY") || d.Removed != 6 {
		t.Errorf("removed %d: %s", d.Removed, js)
	}
	if len(d.Settings) != 2 || d.Settings["work_mem"] != "4MB" {
		t.Errorf("settings %v", d.Settings)
	}
	if d.Root.Alias != "f[2J" {
		t.Errorf("control characters kept: %q", d.Root.Alias)
	}
}

func TestCleanExpr(t *testing.T) {
	for in, want := range map[string]string{
		`((orders.customer_id = 42) AND ((status)::text = 'paid'::text))`: `((orders.customer_id = ?) AND ((status)::text = '?'::text))`,
		`(x > 1e5) OR (y = 0x1F) OR (z < 1_000)`:                          `(x > ?) OR (y = ?) OR (z < ?)`,
		`(x = -1.5e+10)`:                                                  `(x = -?.?+?)`,
		`(col_2 = $1)`:                                                    `(col_2 = $1)`,
		`("2fa code" = 7)`:                                                `("2fa code" = ?)`,
		`(é1 = $2)`:                                                       `(é? = $2)`, // ASCII word boundaries: over-redacts, never under
		`SELECT $q$secret$q$`:                                             `SELECT $REDACTED$`,
		`a -- secret`:                                                     `a -- ?`,
	} {
		if got := CleanExpr(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	if long := CleanExpr(strings.Repeat("é", maxExprBytes)); len(long) > maxExprBytes || CleanExpr(long) != long {
		t.Errorf("clip: %d bytes", len(long))
	}
}

func TestDecodeDocument_refusesEdits(t *testing.T) {
	js, _ := json.Marshal(importFixture(t, "pg16_before.json"))
	edited := strings.Replace(string(js), `"actual_loops":1`, `"actual_loops":2`, 1)
	if _, err := DecodeDocument([]byte(edited)); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("edited document: %v", err)
	}
	if _, err := DecodeDocument([]byte(strings.Replace(string(js), `"plan_schema_version":"1.0.0"`, `"plan_schema_version":"2.0.0"`, 1))); err == nil {
		t.Error("another major version must be refused")
	}
	if _, err := DecodeDocument([]byte(`{"plan_schema_version":"1.0.0","root":{"type":"Append","children":[null]}}`)); err == nil {
		t.Error("null child accepted")
	}
}
