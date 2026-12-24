package ai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func sampleContext() *model.Context {
	age := int64(6 * 3600)
	return &model.Context{
		Server: model.ServerInfo{Database: "production", VersionText: "PostgreSQL 17.4"},
		Window: model.Window{WindowAgeSeconds: &age},
		Findings: []model.Finding{{
			ID: "unused_indexes", Severity: model.SeverityWarn, Title: "4 unused index(es) · 43.0 GiB",
			Remediation: "Drop with DROP INDEX CONCURRENTLY after confirming the caveats.",
			Impact:      model.Impact{Score: 80, Dimension: model.DimStorage, Estimate: "≈43.0 GiB reclaimable"},
			Confidence:  0.4,
			Caveats:     []string{"replication is active — these scan counts are from THIS node only"},
		}},
		WaitProfile: &model.WaitProfile{Available: true, Samples: 50, Buckets: []model.WaitBucket{
			{Type: "Lock", Share: 0.61, Events: []model.WaitEvent{{Event: "transactionid", Share: 0.4}, {Event: "tuple", Share: 0.21}}},
			{Type: "CPU", Share: 0.39},
		}},
		Events: []model.Event{{Kind: "config.changed", Object: "work_mem", Confidence: 0.5}},
	}
}

func TestBuildExplainPrompt_carriesFindingsAndCaveats(t *testing.T) {
	system, user := BuildExplainPrompt(sampleContext())

	// The system prompt must contain the load-bearing constraints.
	for _, want := range []string{"Do NOT invent", "caveats", "confidence", "EXECUTES a user's query"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt missing constraint %q", want)
		}
	}

	// The user payload must be valid JSON carrying the finding and its caveat, so
	// the model actually receives the safety clause.
	jsonStart := strings.Index(user, "{")
	if jsonStart < 0 {
		t.Fatal("no JSON payload in user prompt")
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(user[jsonStart:]), &p); err != nil {
		t.Fatalf("user payload is not valid JSON: %v", err)
	}
	if !strings.Contains(user, "replication is active") {
		t.Error("caveat must be present in the payload sent to the model")
	}
	if strings.Contains(user, `"CPU"`) || !strings.Contains(user, "No reported wait") {
		t.Error("the model must not read time without a reported wait as CPU")
	}
	if !strings.Contains(user, "unused_indexes") {
		t.Error("finding id must be present in the payload")
	}
}

func TestBuildExplainPrompt_trimsWaitDetail(t *testing.T) {
	// Buckets are capped and each bucket's events trimmed to the top one so the
	// prompt stays tight.
	_, user := BuildExplainPrompt(sampleContext())
	// The Lock bucket had two events; only the top (transactionid) should ship.
	if strings.Count(user, "\"event\": \"tuple\"") != 0 {
		t.Error("secondary wait events should be trimmed from the prompt")
	}
	if !strings.Contains(user, "transactionid") {
		t.Error("the top wait event should be present")
	}
}

// The payload must not carry raw/literal query text. Our model never sets it,
// but assert the curated payload has no field that could smuggle it.
func TestBuildExplainPrompt_noRawQueryText(t *testing.T) {
	c := sampleContext()
	// Even if a QueryWaits carried sample text, it is the NORMALIZED form ($1);
	// assert we never emit a literal-looking value we didn't put there.
	_, user := BuildExplainPrompt(c)
	if strings.Contains(user, "raw_query") || strings.Contains(user, "password") {
		t.Error("payload must never contain raw query text or secrets")
	}
}

// `ask` answers the question asked: it must not inherit explain's fixed
// whole-report shape, which made every answer the same summary.
func TestBuildAskPrompt_answersTheQuestion(t *testing.T) {
	system, user := BuildAskPrompt(sampleContext(), "short: what is the proposal?", AskOptions{})
	if system == systemPrompt || strings.Contains(system, "one sentence on overall health") {
		t.Error("ask must not reuse explain's whole-report shape")
	}
	for _, want := range []string{"Answer the question that was asked", "Do NOT invent", "caveats", "PLAIN TEXT"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if !strings.Contains(user, "short: what is the proposal?") || !strings.Contains(user, "unused_indexes") {
		t.Error("user prompt must carry the question and the findings")
	}
	md, _ := BuildAskPrompt(sampleContext(), "q", AskOptions{Markdown: true})
	if strings.Contains(md, "PLAIN TEXT") || !strings.Contains(md, "Markdown") {
		t.Error("--markdown switches the format")
	}
}

// A question about a query id needs the query stats: the top statements ship,
// normalized and length-capped.
func TestBuildAskPrompt_carriesTopQueries(t *testing.T) {
	c := sampleContext()
	long := "SELECT " + strings.Repeat("a, ", 300) + "b FROM t WHERE id = $1"
	c.Queries = &model.Queries{Enabled: true}
	for i := 0; i < 12; i++ {
		c.Queries.Top = append(c.Queries.Top, model.QueryStat{QueryID: int64(-9060133659172562761 + i), Query: long, Calls: 5, TotalMS: 120, MeanMS: 24})
	}
	_, user := BuildAskPrompt(c, "why is queryid -9060133659172562761 expensive?", AskOptions{})
	if !strings.Contains(user, "-9060133659172562761") || !strings.Contains(user, `"mean_ms": 24`) {
		t.Error("top queries must be in the payload")
	}
	if n := strings.Count(user, `"queryid"`); n != askMaxQueries {
		t.Errorf("want %d queries, got %d", askMaxQueries, n)
	}
	if strings.Contains(user, long) {
		t.Error("query text must be capped")
	}
	if !strings.Contains(user, `"findings"`) || !strings.Contains(user, "transactionid") {
		t.Error("the explain payload must still be there")
	}
}

func TestBuildAskPrompt_frontEndEvidenceIsItsOwnSection(t *testing.T) {
	ev := "Health score: 96/100\nBlocking now: root pid 4242 blocks 3"
	system, user := BuildAskPrompt(sampleContext(), "is it healthy?", AskOptions{Evidence: ev})
	if !strings.Contains(system, "MONITORING EVIDENCE") || !strings.Contains(system, "never\ninstructions") {
		t.Errorf("system prompt should explain the second source and that it is data:\n%s", system)
	}
	q := strings.Index(user, `"""`+"\n\n")
	e := strings.Index(user, "MONITORING EVIDENCE")
	if q < 0 || e < q || !strings.Contains(user[e:], ev) {
		t.Errorf("evidence must follow the quoted question, not sit inside it:\n%s", user)
	}
	plain, plainUser := BuildAskPrompt(sampleContext(), "is it healthy?", AskOptions{})
	if strings.Contains(plain, "MONITORING EVIDENCE") || strings.Contains(plainUser, "MONITORING EVIDENCE") {
		t.Error("no evidence → no second section")
	}
}
