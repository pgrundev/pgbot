package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The new tools look things up in the store only: an argument is never a path,
// a wrong type is an error, and nothing needs a connection except advise.
func TestAdvisorTools_storeOnly(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("DATABASE_URL", "")
	file := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(file, []byte(seqPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) (string, error) {
		raw, _ := json.Marshal(args)
		for _, tool := range pgbotTools() {
			if tool.Name == name {
				return tool.Handler(context.Background(), raw)
			}
		}
		t.Fatalf("no tool %q", name)
		return "", nil
	}
	for name, args := range map[string]map[string]any{
		"show_plan":    {"plan_id": file},
		"diff_plans":   {"before": file, "after": file},
		"workbook":     {"workbook_id": file},
		"review_brief": {"id": file},
		"advise":       {"kind": "everything"},
	} {
		if out, err := call(name, args); err == nil {
			t.Errorf("%s accepted %v: %s", name, args, out)
		}
	}
	if _, err := call("list_plans", map[string]any{"query_id": 7}); err == nil {
		t.Error("a wrong argument type was ignored")
	}
	for _, name := range []string{"list_advice", "list_plans", "workbook"} {
		if out, err := call(name, nil); err != nil || !strings.Contains(out, "[]") {
			t.Errorf("%s on an empty store: %v %s", name, err, out)
		}
	}
	var ids []string
	for _, js := range []string{seqPlan, idxPlan} {
		out, err := runCmd(t, newPlanCmd(), js, "import", "-", "--query-id", "42")
		ids = append(ids, strings.Fields(must(t, out, err))[2])
	}
	if out, err := call("diff_plans", map[string]any{"before": ids[0], "after": ids[1]}); err != nil || !strings.Contains(out, "structure_changed") {
		t.Errorf("diff_plans: %v %s", err, out)
	}
}
