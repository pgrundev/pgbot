package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func titleInput(pairs ...string) aiTitleInput {
	var in aiTitleInput
	for i := 0; i+1 < len(pairs); i += 2 {
		in.Statements = append(in.Statements, struct {
			ID  string `json:"id"`
			SQL string `json:"sql"`
		}{pairs[i], pairs[i+1]})
	}
	return in
}

func TestRunAITitleSendsScrubbedSQLAndKeepsAskedIDs(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		reply := "```json\n" + `{"titles":[{"id":"a","title":"\"find orders by customer email.\""},` +
			`{"id":"zz","title":"Injected"},{"id":"b","title":"one two three four five six seven eight nine ten"},{"id":"a","title":"Duplicate"}]}` + "\n```"
		content, _ := json.Marshal(reply)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}]}`, content)
	}))
	t.Cleanup(srv.Close)
	setAIEnv(t, srv.URL, "test-key-123456")

	in := titleInput(
		"a", "SELECT * FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.email = 'ann@example.com' AND o.total > 4242",
		"b", "SELECT 1 FROM t WHERE id = $1",
		"", "SELECT 2",
	)
	out, err := runAITitle(context.Background(), in, 5*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"ann@example.com", "4242"} {
		if strings.Contains(sent, leak) {
			t.Fatalf("literal %q reached the provider: %s", leak, sent)
		}
	}
	if !strings.Contains(sent, "customers") || !strings.Contains(sent, "untrusted") {
		t.Fatalf("the statement shape and the untrusted note should be sent: %s", sent)
	}
	want := []aiTitleItem{{"a", "Find orders by customer email"}, {"b", "One two three four five six seven eight"}}
	if fmt.Sprint(out.Titles) != fmt.Sprint(want) {
		t.Fatalf("titles = %v, want %v", out.Titles, want)
	}
	if out.SchemaVersion != aiTitleSchemaVersion || out.Model != "test-model" {
		t.Fatalf("got %+v", out)
	}
}

func TestRunAITitleEmptyInputSendsNothing(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	t.Cleanup(srv.Close)
	setAIEnv(t, srv.URL, "test-key-123456")
	out, err := runAITitle(context.Background(), titleInput("x", "   "), time.Second, false)
	if err != nil || called || len(out.Titles) != 0 {
		t.Fatalf("out=%+v err=%v called=%v", out, err, called)
	}
}

func TestRunAITitleCapsTheBatch(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n = strings.Count(string(b), `\"sql\"`)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"titles\":[]}"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	setAIEnv(t, srv.URL, "test-key-123456")
	var pairs []string
	for i := 0; i < 50; i++ {
		pairs = append(pairs, fmt.Sprint(i), "SELECT * FROM t")
	}
	if _, err := runAITitle(context.Background(), titleInput(pairs...), 5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	if n != aiTitleMaxStatements {
		t.Fatalf("sent %d statements, want %d", n, aiTitleMaxStatements)
	}
}

func TestParseTitlesRejectsProseAndEmpty(t *testing.T) {
	asked := map[string]bool{"a": true}
	if got := parseTitles("I can't help with that.", asked); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got := parseTitles(`{"titles":[{"id":"a","title":"  ...  "}]}`, asked); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestRunAITitleNeedsConsentForARemoteProvider(t *testing.T) {
	t.Setenv("PGBOT_AI_PROVIDER", "openai-compatible")
	t.Setenv("PGBOT_AI_BASE_URL", "https://api.example.invalid/v1")
	t.Setenv("PGBOT_AI_MODEL", "test-model")
	t.Setenv("PGBOT_AI_API_KEY", "test-key-123456")
	_, err := runAITitle(context.Background(), titleInput("a", "SELECT * FROM t"), time.Second, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want a consent error, got %v", err)
	}
}

func TestAITitleUsesTheSmallModelAndFallsBackWhenItIsRefused(t *testing.T) {
	var models []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		models = append(models, req.Model)
		if req.Model == "tiny-model" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":{"message":"The model tiny-model does not exist"}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"titles\":[{\"id\":\"a\",\"title\":\"List t\"}]}"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	setAIEnv(t, srv.URL, "test-key-123456")
	t.Setenv("PGBOT_AI_PROVIDER", "openai")
	t.Setenv("PGBOT_AI_REASONING_EFFORT", "xhigh")
	host := strings.TrimPrefix(srv.URL, "http://")
	aiTitleSmallModels["openai|"+host] = "tiny-model"
	t.Cleanup(func() { delete(aiTitleSmallModels, "openai|"+host) })

	out, err := runAITitle(context.Background(), titleInput("a", "SELECT * FROM t"), 5*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(models) != "[tiny-model test-model]" || out.Model != "test-model" || len(out.Titles) != 1 {
		t.Fatalf("models tried %v, out %+v", models, out)
	}
	if os.Getenv("PGBOT_AI_REASONING_EFFORT") != "xhigh" || os.Getenv("PGBOT_AI_MODEL") != "test-model" {
		t.Fatal("the ask settings must be restored")
	}

	// PGBOT_AI_TITLE_MODEL wins over the table.
	models = nil
	t.Setenv("PGBOT_AI_TITLE_MODEL", "chosen-model")
	if _, err := runAITitle(context.Background(), titleInput("a", "SELECT * FROM t"), 5*time.Second, true); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(models) != "[chosen-model]" {
		t.Fatalf("models tried %v", models)
	}
}

func TestAITitleSmallModelTable(t *testing.T) {
	for key, want := range map[string]string{
		"anthropic|api.anthropic.com":              "claude-haiku-5-5",
		"openai|api.openai.com":                    "gpt-5-mini",
		"gemini|generativelanguage.googleapis.com": "gemini-flash-latest",
		"openai|openrouter.ai":                     "",
		"openai|localhost:11434":                   "",
	} {
		if got := aiTitleSmallModels[key]; got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
