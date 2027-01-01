package model

import (
	"encoding/json"
	"testing"
	"time"
)

// v100Consumer models what a Context JSON consumer written against the v1.0.0
// contract reads: the top-level sections and the finding fields agents actually
// branch on. Go's json ignores unknown keys, so the 1.1.0 additions (events,
// wait_profile, finding confidence/caveats/remediation) fall away harmlessly.
type v100Consumer struct {
	SchemaVersion string `json:"schema_version"`
	Server        struct {
		Database   string `json:"database"`
		VersionNum int    `json:"version_num"`
	} `json:"server"`
	Findings []struct {
		ID       string   `json:"id"`
		Severity string   `json:"severity"`
		Title    string   `json:"title"`
		Detail   string   `json:"detail"`
		Evidence []string `json:"evidence"`
	} `json:"findings"`
}

// TestV100ConsumerParsesCurrent asserts a v1.0.0-shaped consumer still parses the
// current output: additive-only means the fields it depends on are intact and the
// newer keys (events, wait_profile, and the 1.2.0 IndexStat columns/method) are
// simply ignored.
func TestV100ConsumerParsesCurrent(t *testing.T) {
	// A realistic Context carrying every additive surface, including 1.2.0's.
	reset := time.Now().UTC()
	age := int64(4 * 3600)
	c := &Context{
		SchemaVersion: SchemaVersion,
		CollectedAt:   reset,
		Server:        ServerInfo{Database: "production", VersionNum: 170002},
		Window:        Window{WindowAgeSeconds: &age, StatsResetAt: &reset},
		Events:        []Event{{Kind: "config.changed", Object: "work_mem", Confidence: 0.5}},
		WaitProfile:   &WaitProfile{Available: true, Samples: 50, Buckets: []WaitBucket{{Type: "Lock", Share: 0.6}}},
		Indexes: &Indexes{Unused: []IndexStat{{
			Schema: "public", Table: "a", Name: "a_idx", Bytes: 1 << 20,
			Columns: []string{"customer_id"}, Method: "btree", Unique: false, Primary: false,
		}}},
		Findings: []Finding{{
			ID: "unused_indexes", Severity: SeverityWarn, Title: "3 unused indexes", Detail: "…",
			Evidence: []string{"public.a.idx"}, Remediation: "drop it",
			Impact:     Impact{Score: 80, Dimension: DimStorage, Estimate: "≈43 GB"},
			Confidence: 0.4, Caveats: []string{"replication active"},
		}},
	}

	blob, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var got v100Consumer
	if err := json.Unmarshal(blob, &got); err != nil {
		t.Fatalf("a v1.0.0 consumer must parse current output, got: %v", err)
	}
	if got.SchemaVersion != SchemaVersion {
		t.Errorf("schema_version = %q, want %q", got.SchemaVersion, SchemaVersion)
	}
	if got.Server.Database != "production" || got.Server.VersionNum != 170002 {
		t.Errorf("server fields did not survive: %+v", got.Server)
	}
	if len(got.Findings) != 1 || got.Findings[0].ID != "unused_indexes" ||
		got.Findings[0].Severity != SeverityWarn || got.Findings[0].Evidence[0] != "public.a.idx" {
		t.Errorf("finding core fields did not survive: %+v", got.Findings)
	}
}

// v160Consumer reads the 1.6.0 fields closest to what 1.7.0 added to.
type v160Consumer struct {
	Limits struct {
		Used int `json:"connections_used"`
		Max  int `json:"connections_max"`
	} `json:"limits"`
	Queries struct {
		Top []struct {
			QueryID int64   `json:"queryid"`
			MeanMS  float64 `json:"mean_ms"`
		} `json:"top"`
	} `json:"queries"`
	Tables struct {
		Top []struct {
			Table string `json:"table"`
			Dead  int64  `json:"dead_tuples"`
		} `json:"top"`
	} `json:"tables"`
}

// TestV160ConsumerParsesCurrent also pins that unknown values stay absent: a
// snapshot without the new evidence must not grow zeros that read as measured.
func TestV160ConsumerParsesCurrent(t *testing.T) {
	zero := int64(0)
	c := &Context{
		SchemaVersion: SchemaVersion,
		Limits:        &Limits{ConnectionsUsed: 7, ConnectionsMax: 100, ConnectionsUsable: 97},
		Queries: &Queries{Enabled: true, Top: []QueryStat{
			{QueryID: 1, MeanMS: 2.5, TempBlocks: &zero}, {QueryID: 2}}},
		Tables: &Tables{Top: []TableStat{{Name: "a", DeadTuples: 3}}, Watch: []TableStat{{Name: "b"}}},
	}
	blob, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var got v160Consumer
	if err := json.Unmarshal(blob, &got); err != nil {
		t.Fatal(err)
	}
	if got.Limits.Used != 7 || got.Limits.Max != 100 || got.Queries.Top[0].MeanMS != 2.5 ||
		len(got.Tables.Top) != 1 || got.Tables.Top[0].Dead != 3 {
		t.Errorf("1.6.0 fields changed: %+v", got)
	}
	var raw struct {
		Queries struct{ Top []map[string]any } `json:"queries"`
	}
	if err := json.Unmarshal(blob, &raw); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw.Queries.Top[0]["temp_blks"]; !ok || v != 0.0 {
		t.Errorf("a measured zero must be written, got %v", v)
	}
	if v, ok := raw.Queries.Top[1]["temp_blks"]; ok {
		t.Errorf("an unknown value must be absent, got %v", v)
	}
}
