package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClassifyAIError(t *testing.T) {
	cases := map[string]string{
		"api.openai.com error (HTTP 401): Incorrect API key provided: sk-abc***xyz":            "auth",
		"anthropic error (authentication_error): invalid x-api-key":                            "auth",
		"gemini error (400 INVALID_ARGUMENT): API key not valid. Please pass a valid API key.": "auth",
		"anthropic error (not_found_error): model: claude-nope":                                "model",
		"api.openai.com error (HTTP 404): The model `gpt-nope` does not exist":                 "model",
		"api.openai.com error (HTTP 429): You exceeded your current quota":                     "quota",
		"gemini error (429 RESOURCE_EXHAUSTED): Resource has been exhausted":                   "quota",
		"calling api.openai.com: dial tcp: lookup api.openai.com: no such host":                "network",
		"api.openai.com hit the output cap before writing an answer":                           "",
		"anthropic returned an empty explanation (finish: max_tokens)":                         "",
		"api.example.com error (HTTP 500): boom":                                               "provider",
	}
	for msg, want := range cases {
		if got := classifyAIError(msg); got != want {
			t.Errorf("classifyAIError(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestScrubAIError(t *testing.T) {
	t.Setenv("PGBOT_AI_API_KEY", "custom-secret-123456")
	got := scrubAIError("bad key custom-secret-123456 and sk-proj-abcdef123 and AIzaSyABCDEFG")
	for _, leak := range []string{"custom-secret-123456", "sk-proj-abcdef123", "AIzaSyABCDEFG"} {
		if strings.Contains(got, leak) {
			t.Fatalf("leaked %q in %q", leak, got)
		}
	}
}

// fakeChat serves /chat/completions like an OpenAI-compatible endpoint.
func fakeChat(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key-123456" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"Incorrect API key provided"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setAIEnv(t *testing.T, base, key string) {
	t.Helper()
	t.Setenv("PGBOT_AI_PROVIDER", "openai-compatible")
	t.Setenv("PGBOT_AI_BASE_URL", base+"/v1")
	t.Setenv("PGBOT_AI_MODEL", "test-model")
	t.Setenv("PGBOT_AI_API_KEY", key)
	for _, v := range []string{"OPENAI_API_KEY", "OPENROUTER_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "XAI_API_KEY"} {
		t.Setenv(v, "")
	}
}

func TestRunAICheck(t *testing.T) {
	ok := `{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`

	t.Run("ok", func(t *testing.T) {
		srv := fakeChat(t, 200, ok)
		setAIEnv(t, srv.URL, "test-key-123456")
		out := runAICheck(context.Background(), 5*time.Second)
		if !out.OK || out.Error != nil || out.Model != "test-model" || !out.Local {
			t.Fatalf("got %+v", out)
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		srv := fakeChat(t, 200, ok)
		setAIEnv(t, srv.URL, "wrong-key-999999")
		out := runAICheck(context.Background(), 5*time.Second)
		if out.OK || out.Error == nil || out.Error.Kind != "auth" {
			t.Fatalf("got %+v", out)
		}
		if strings.Contains(out.Error.Message, "wrong-key-999999") {
			t.Fatalf("key leaked: %s", out.Error.Message)
		}
	})
	t.Run("unknown model", func(t *testing.T) {
		srv := fakeChat(t, 404, `{"error":{"message":"The model test-model does not exist"}}`)
		setAIEnv(t, srv.URL, "test-key-123456")
		out := runAICheck(context.Background(), 5*time.Second)
		if out.OK || out.Error == nil || out.Error.Kind != "model" {
			t.Fatalf("got %+v", out)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		}))
		t.Cleanup(srv.Close)
		setAIEnv(t, srv.URL, "test-key-123456")
		out := runAICheck(context.Background(), 200*time.Millisecond)
		if out.OK || out.Error == nil || out.Error.Kind != "network" {
			t.Fatalf("got %+v", out)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		setAIEnv(t, "https://api.example.com", "")
		out := runAICheck(context.Background(), time.Second)
		if out.OK || out.Error == nil || out.Error.Kind != "config" {
			t.Fatalf("got %+v", out)
		}
	})
}

func TestAICheckJSONContract(t *testing.T) {
	var b strings.Builder
	out := aiCheckOutput{SchemaVersion: aiCheckSchemaVersion, OK: true, Provider: "openai", Model: "m", Host: "h", LatencyMS: 12}
	if err := emitAICheck(&b, &b, true, out); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(b.String()), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ai_check_schema_version", "ok", "provider", "model", "host", "local", "latency_ms"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q in %s", k, b.String())
		}
	}
	if _, ok := m["error"]; ok {
		t.Errorf("error present on success: %s", b.String())
	}
}
