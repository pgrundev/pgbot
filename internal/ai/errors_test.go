package ai

import (
	"errors"
	"strings"
	"testing"
)

func TestStatusErrHints(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{401, "PGBOT_AI_API_KEY"},
		{403, "PGBOT_AI_MODEL"},
	}
	for _, c := range cases {
		err := statusErr(c.status, "api.example.com HTTP %d", c.status)
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("HTTP %d: want a hint naming %s, got %q", c.status, c.want, err)
		}
	}
	if got := statusErr(500, "x HTTP %d", 500).Error(); got != "x HTTP 500" {
		t.Errorf("non-auth status must not get a hint, got %q", got)
	}
}

func TestNoModelIsSentinel(t *testing.T) {
	clearAIEnv(t)
	_, err := Resolve()
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("want ErrNoModel, got %v", err)
	}
	if strings.Contains(err.Error(), "pgbot explain") {
		t.Errorf("shared error must not name one command: %q", err)
	}
}

func clearAIEnv(t *testing.T) {
	for _, k := range []string{"PGBOT_AI_PROVIDER", "PGBOT_AI_API_KEY", "PGBOT_AI_BASE_URL", "PGBOT_OPENAI_URL", "PGBOT_GEMINI_URL",
		"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY",
		"XAI_API_KEY", "GROK_API_KEY", "AWS_BEARER_TOKEN_BEDROCK"} {
		t.Setenv(k, "")
	}
}
