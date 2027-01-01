package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/workbook"
	"github.com/spf13/cobra"
)

// runCmd executes one command the way main does and returns its output.
func runCmd(t *testing.T, cmd *cobra.Command, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetArgs(append([]string{}, args...)) // nil would mean the arguments of the test itself
	err := cmd.Execute()
	return out.String(), err
}

func must(t *testing.T, out string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

const seqPlan = `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"orders","Filter":"(email = 'dana@example.com'::text)","Total Cost":900,"Plan Rows":3,"Actual Rows":3,"Actual Loops":1,"Actual Total Time":30.5,"Actual Startup Time":1},"Execution Time":30.9}]`
const idxPlan = `[{"Plan":{"Node Type":"Index Scan","Index Name":"orders_email","Relation Name":"orders","Index Cond":"(email = 'dana@example.com'::text)","Total Cost":9,"Plan Rows":3,"Actual Rows":3,"Actual Loops":1,"Actual Total Time":0.5,"Actual Startup Time":0.1},"Execution Time":0.6}]`

func TestPlanCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "s.db")
	ids := make([]string, 2)
	for i, js := range []string{seqPlan, idxPlan} {
		out, err := runCmd(t, newPlanCmd(), js, "import", "-", "--store", db, "--query-id", "42")
		ids[i] = strings.Fields(must(t, out, err))[2]
	}
	out, err := runCmd(t, newPlanCmd(), "", "list", "--store", db)
	if must(t, out, err); !strings.Contains(out, ids[0]) || !strings.Contains(out, ids[1]) {
		t.Errorf("list: %s", out)
	}
	out, err = runCmd(t, newPlanCmd(), "", "show", ids[0], "--store", db)
	if must(t, out, err); strings.Contains(out, "example.com") || !strings.Contains(out, "Seq Scan on orders") {
		t.Errorf("show: %s", out)
	}
	out, err = runCmd(t, newPlanCmd(), "", "diff", ids[0], ids[1], "--store", db)
	if must(t, out, err); !strings.Contains(out, "structure changed") || !strings.Contains(out, "Index Scan using orders_email") {
		t.Errorf("diff: %s", out)
	}
	if out, err := runCmd(t, newPlanCmd(), seqPlan, "import", "-", "--store", db, "--query-id", "orders by dana"); err == nil {
		t.Errorf("a query id that is none was accepted and would be lost on the next read: %s", out)
	}
	if out, err := runCmd(t, newPlanCmd(), `{"not":"a plan"}`, "import", "-", "--store", db); err == nil {
		t.Errorf("garbage accepted: %s", out)
	}
	// Nothing may be kept with --no-store, not even an empty database.
	other := filepath.Join(t.TempDir(), "none.db")
	out, err = runCmd(t, newPlanCmd(), seqPlan, "import", "-", "--store", other, "--no-store")
	must(t, out, err)
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Error("--no-store touched the store")
	}
}

func TestWorkbookCommands(t *testing.T) {
	dir := t.TempDir()
	file, db := filepath.Join(dir, "wb.json"), filepath.Join(dir, "s.db")
	run := func(args ...string) string {
		t.Helper()
		out, err := runCmd(t, newWorkbookCmd(), "", args...)
		return must(t, out, err)
	}
	run("create", file, "--title", "Order lookup", "--query-id", "42")
	if _, err := runCmd(t, newWorkbookCmd(), "", "create", file, "--title", "again"); err == nil {
		t.Error("create replaced an existing file")
	}
	run("add-variant", file, "baseline", "--median-ms", "30", "--stddev-ms", "2", "--runs", "20")
	run("add-variant", file, "wrong", "--median-ms", "1", "--runs", "20", "--correctness", "different", "--correctness-basis", "compared rows")
	run("add-variant", file, "unchecked", "--median-ms", "2", "--runs", "20")
	if out := run("compare", file); !strings.Contains(out, "winner: none") {
		t.Errorf("a wrong or unchecked variant won:\n%s", out)
	}
	run("add-variant", file, "index", "--median-ms", "3", "--runs", "20", "--correctness", "equivalent", "--correctness-basis", "same rows on 1000 samples")
	if out := run("compare", file); !strings.Contains(out, "winner: none — not decided: index: no standard deviation") {
		t.Errorf("a variant won without a known spread:\n%s", out)
	}
	run("add-variant", file, "index", "--median-ms", "3", "--stddev-ms", "0.2", "--runs", "20", "--correctness", "equivalent", "--correctness-basis", "same rows on 1000 samples")
	run("note", file, "built on a copy", "--link", "https://example.com/pr/1")
	var c workbook.Comparison
	if err := json.Unmarshal([]byte(run("compare", file, "--json")), &c); err != nil || c.Winner != "index" {
		t.Errorf("winner = %q, %v", c.Winner, err)
	}
	if out := run("show", file); !strings.Contains(out, "built on a copy") {
		t.Errorf("show: %s", out)
	}
	id := strings.TrimSuffix(strings.Fields(run("import", file, "--store", db))[1], ":")
	if out := run("list", "--store", db); !strings.Contains(out, id) {
		t.Errorf("list: %s", out)
	}
	if out := run("export", id, "--store", db, "--format", "json"); !strings.Contains(out, `"workbook_schema_version"`) {
		t.Errorf("export: %.200s", out)
	}
	// A link is neither read nor written through.
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(file, link); err != nil {
		t.Skip("no symlinks here")
	}
	if _, err := runCmd(t, newWorkbookCmd(), "", "show", link); err == nil {
		t.Error("read through a symlink")
	}
	if _, err := runCmd(t, newWorkbookCmd(), "", "export", file, "--out", link); err == nil {
		t.Error("wrote through a symlink")
	}
}

func TestVerifyRequestCommand(t *testing.T) {
	dir := t.TempDir()
	sql, db := filepath.Join(dir, "r.sql"), filepath.Join(dir, "s.db")
	write := func(s string) {
		if err := os.WriteFile(sql, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"request", "--rewrite", sql, "--query-id", "42", "--target-alias", "shop", "--reviewed-by", "dana", "--store", db}
	write("SELECT id FROM orders WHERE customer_id = $1")
	out, err := runCmd(t, newVerifyCmd(), "", args...)
	if must(t, out, err); !strings.Contains(out, `"verify_request_schema_version"`) || strings.Contains(out, "postgres://") {
		t.Errorf("request: %s", out)
	}
	write("SELECT id FROM orders WHERE email = 'dana@example.com'")
	if out, err := runCmd(t, newVerifyCmd(), "", args...); err == nil || strings.Contains(out, "example.com") {
		t.Errorf("a constant left without being asked for: %v %s", err, out)
	}
	undo := filepath.Join(dir, "undo.sql")
	if err := os.WriteFile(undo, []byte("UPDATE orders SET email = 'dana@example.com'"), 0o600); err != nil {
		t.Fatal(err)
	}
	write("SELECT id FROM orders WHERE customer_id = $1")
	if out, err := runCmd(t, newVerifyCmd(), "", append(args, "--rollback", undo)...); err == nil || strings.Contains(out, "example.com") {
		t.Errorf("a constant in the rollback left without being asked for: %v %s", err, out)
	}
	write("DELETE FROM orders")
	if _, err := runCmd(t, newVerifyCmd(), "", args...); err == nil {
		t.Error("a rewrite must be a SELECT")
	}
	if _, err := runCmd(t, newVerifyCmd(), "{}", "result", "-"); err == nil {
		t.Error("an empty result was accepted")
	}
}
