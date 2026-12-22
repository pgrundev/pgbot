package render

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

// The fields that the SARIF 2.1.0 schema and GitHub's code scanning require. The
// schema file itself has no licence that lets us ship it, so they are listed here.
func TestSARIF_requiredFields(t *testing.T) {
	ctx := sampleContextForFormats()
	ctx.Findings = append(ctx.Findings, model.Finding{ID: "x", Severity: "info", Title: "no object"})
	for file, uri := range map[string]string{"": ".pgbot.toml", "db/my schema.sql": "db/my%20schema.sql", `db\schema.sql`: "db/schema.sql", "./a/../b.sql": "b.sql"} {
		var buf bytes.Buffer
		if err := SARIF(&buf, ctx, file); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(buf.Bytes(), []byte(": null")) {
			t.Errorf("SARIF allows no null: %s", buf.String())
		}
		var doc struct {
			Version string
			Schema  string `json:"$schema"`
			Runs    []struct {
				Tool struct {
					Driver struct {
						Name  string
						Rules []struct{ ID string }
					}
				}
				Results []struct {
					RuleID              string
					Level               string
					Message             struct{ Text string }
					PartialFingerprints map[string]string
					Locations           []struct {
						PhysicalLocation struct {
							ArtifactLocation struct{ URI string }
							Region           struct{ StartLine, StartColumn, EndLine, EndColumn int }
						}
						LogicalLocations []struct{ FullyQualifiedName string }
					}
				}
			}
		}
		if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Version != "2.1.0" || doc.Schema == "" || len(doc.Runs) != 1 || doc.Runs[0].Tool.Driver.Name == "" || len(doc.Runs[0].Results) != 5 {
			t.Fatalf("envelope: %s", buf.String())
		}
		rules := map[string]bool{}
		for _, r := range doc.Runs[0].Tool.Driver.Rules {
			rules[r.ID] = true
		}
		for _, r := range doc.Runs[0].Results {
			if !rules[r.RuleID] || r.Message.Text == "" || r.PartialFingerprints["primaryLocationLineHash"] == "" ||
				(r.Level != "error" && r.Level != "warning" && r.Level != "note") {
				t.Errorf("%+v", r)
			}
			if len(r.Locations) != 1 {
				t.Fatalf("%s: %d locations", r.RuleID, len(r.Locations))
			}
			l := r.Locations[0]
			g := l.PhysicalLocation.Region
			if l.PhysicalLocation.ArtifactLocation.URI != uri || g.StartLine != 1 || g.StartColumn != 1 || g.EndLine != 1 || g.EndColumn != 2 {
				t.Errorf("%s with file %q: %+v", r.RuleID, file, l.PhysicalLocation)
			}
			if len(l.LogicalLocations) == 0 || l.LogicalLocations[0].FullyQualifiedName == "" {
				t.Errorf("%s names no object", r.RuleID)
			}
		}
	}
	for _, bad := range []string{"/etc/passwd", "../x.sql", "a/../../x", ".", "https://example.com/x", `C:\x.sql`} {
		if err := SARIF(&bytes.Buffer{}, ctx, bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
