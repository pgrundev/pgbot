package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/incident"
)

func TestIncidentRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".pgbot.toml")
	if err := os.WriteFile(path, []byte(`
[incidents.connection_saturation]
threshold = 0.9
for_seconds = 300
tresholt = 1
[incidents.deadlocks]
enabled = false
[incidents.sustained_blocking]
threshold = -1
[incidents.slow_query]
min_calls = "many"
[incidents.nonsense]
enabled = true
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Incidents) != 2 || *cfg.Incidents[0].Threshold != 0.9 || *cfg.Incidents[0].ForSeconds != 300 || *cfg.Incidents[1].Enabled {
		t.Errorf("%+v", cfg.Incidents)
	}
	all := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{"incidents.connection_saturation.tresholt", "[incidents.sustained_blocking] The threshold must be above zero", "[incidents.slow_query]", "[incidents.nonsense]"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning about %s in\n%s", want, all)
		}
	}
	if len(cfg.Warnings) != 4 {
		t.Errorf("%d warnings:\n%s", len(cfg.Warnings), all)
	}
}

func TestEveryRuleIsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range incident.Defaults() {
		if !strings.Contains(string(doc), "| `"+r.Kind+"` |") {
			t.Errorf("docs/configuration.md does not list %s", r.Kind)
		}
	}
}
