package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Resolve builds the model to use from the environment. Keys come ONLY from the
// environment — never a flag, never a config file — so they can't leak into shell
// history or the process list. That invariant is enforced here, once, for every
// provider; Bedrock's AWS access keys are environment variables like any other.
//
// Precedence:
//
//	PGBOT_AI_PROVIDER          explicit: gemini | openai | anthropic | xai | bedrock
//	                           otherwise auto-detected from whichever key is set,
//	                           OpenAI first to preserve existing behavior
//	PGBOT_AI_MODEL             model id (else the provider's default)
//	PGBOT_AI_BASE_URL          endpoint (else the provider's default)
//	PGBOT_AI_API_KEY           key (else the provider's conventional variable)
//	PGBOT_AI_REASONING_EFFORT  none|low|medium|high|xhigh|max, for reasoning models
//
// Existing PGBOT_OPENAI_* and PGBOT_GEMINI_* settings remain provider-scoped
// aliases for the general model and URL overrides.
func Resolve() (LanguageModel, error) {
	name := strings.ToLower(envOr("PGBOT_AI_PROVIDER", ""))
	if name == "" {
		// A custom REMOTE endpoint with no provider named is ambiguous in the one
		// way that matters: auto-detection would pick a wire format and a key
		// from whatever vendor variable happens to be in the shell (an
		// ANTHROPIC_API_KEY left over from another tool) and send that key to
		// this host — silently, under --yes. A local endpoint keeps working
		// unnamed: nothing leaves the machine, and /chat/completions is what
		// every local server speaks.
		if base := envOr("PGBOT_AI_BASE_URL", ""); base != "" && !Local(base) {
			return nil, fmt.Errorf("PGBOT_AI_BASE_URL is set to %s but PGBOT_AI_PROVIDER is not — name the API that endpoint speaks (gemini, anthropic, openai, or xai) so the right key and request format go to it", Host(base))
		}
		var err error
		if name, err = detectProvider(); err != nil {
			return nil, err
		}
	}

	key := envOr("PGBOT_AI_API_KEY", "")
	base := envOr("PGBOT_AI_BASE_URL", "")
	model := envOr("PGBOT_AI_MODEL", "")
	// Generous because a local model on CPU can take minutes on a full report;
	// hosted providers answer in seconds and never come near this.
	httpc := &http.Client{Timeout: 3 * time.Minute}

	var p Provider
	switch name {
	case "gemini", "google":
		if key == "" {
			key = firstEnv("GEMINI_API_KEY", "GOOGLE_API_KEY")
		}
		if base == "" {
			base = envOr("PGBOT_GEMINI_URL", defaultGeminiURL)
		}
		if model == "" {
			model = envOr("PGBOT_GEMINI_MODEL", "")
		}
		p = &GeminiProvider{APIKey: key, BaseURL: trimURL(base), HTTP: httpc}

	case "anthropic", "claude":
		if key == "" {
			key = firstEnv("ANTHROPIC_API_KEY")
		}
		if base == "" {
			base = defaultAnthropicURL
		}
		p = &AnthropicProvider{APIKey: key, BaseURL: trimURL(base), HTTP: httpc}

	case "bedrock", "mantle":
		if key == "" {
			key = firstEnv("AWS_BEARER_TOKEN_BEDROCK")
		}
		return bedrockModel(model, base, key, httpc)

	case "xai", "grok", "responses":
		// The Responses API, which xAI documents as its primary interface. Same
		// endpoint shape at OpenAI, so PGBOT_AI_PROVIDER=responses + an OpenAI key
		// and base URL works too.
		label := "xai"
		if key == "" {
			key = firstEnv("XAI_API_KEY", "GROK_API_KEY")
		}
		// Only the endpoint-shaped alias `responses` falls back to the OpenAI key:
		// with no xAI key it means "the Responses API at OpenAI". An explicit
		// xai/grok never borrows it — with PGBOT_AI_BASE_URL also set that would
		// send a key to a vendor it was not issued for.
		if key == "" && name == "responses" && firstEnv("OPENAI_API_KEY") != "" {
			key, label = firstEnv("OPENAI_API_KEY"), "openai"
			if base == "" {
				base = envOr("PGBOT_OPENAI_URL", defaultOpenAIURL)
			}
			if model == "" {
				model = envOr("PGBOT_OPENAI_MODEL", defaultOpenAIModel)
			}
		}
		if base == "" {
			base = defaultXAIURL
		}
		p = &ResponsesProvider{
			APIKey:          key,
			BaseURL:         trimURL(base),
			HTTP:            httpc,
			Label:           label,
			ReasoningEffort: envOr("PGBOT_AI_REASONING_EFFORT", ""),
		}

	case "openai", "openrouter", "requesty", "opper", "aimlapi", "ollama", "openai-compatible":
		// One /chat/completions client serves them all; only the endpoint and the
		// conventional key variable differ.
		if key == "" {
			switch name {
			case "requesty":
				// Requesty only takes its own key, so an OpenAI or OpenRouter key
				// is never sent to it.
				key = firstEnv("REQUESTY_API_KEY")
			case "opper":
				// Same for Opper.
				key = firstEnv("OPPER_API_KEY")
			case "aimlapi":
				// Same for AI/ML API.
				key = firstEnv("AIMLAPI_API_KEY")
			default:
				key = firstEnv("OPENAI_API_KEY", "OPENROUTER_API_KEY")
			}
		}
		if base == "" {
			base = envOr("PGBOT_OPENAI_URL", "")
		}
		if base == "" {
			// The alias names the endpoint. Keying this off the raw key variables
			// alone sent an OpenRouter key handed over as PGBOT_AI_API_KEY to
			// api.openai.com, and pointed an explicit `ollama` at OpenAI.
			switch name {
			case "openrouter":
				base = defaultOpenRouterURL
			case "requesty":
				base = defaultRequestyURL
			case "opper":
				base = defaultOpperURL
			case "aimlapi":
				base = defaultAIMLAPIURL
			case "ollama":
				base = defaultOllamaURL
			case "openai-compatible":
				return nil, fmt.Errorf("PGBOT_AI_PROVIDER=openai-compatible needs PGBOT_AI_BASE_URL — a generic service has no default endpoint")
			default: // openai, or auto-detected from whichever key exists
				base = defaultOpenAIURL
				if os.Getenv("OPENAI_API_KEY") == "" && os.Getenv("OPENROUTER_API_KEY") != "" {
					base = defaultOpenRouterURL
				}
			}
		}
		if name == "aimlapi" && strings.TrimSuffix(base, "/") != defaultAIMLAPIURL {
			// The AI/ML API key only ever goes to AI/ML API: an endpoint override
			// from PGBOT_AI_BASE_URL or PGBOT_OPENAI_URL is refused before any
			// request is made.
			return nil, fmt.Errorf("PGBOT_AI_PROVIDER=aimlapi only sends requests to %s, but the endpoint is %s (from PGBOT_AI_BASE_URL or PGBOT_OPENAI_URL) — unset the override, or pick another PGBOT_AI_PROVIDER for that endpoint", defaultAIMLAPIURL, displayURL(base))
		}
		if model == "" {
			model = envOr("PGBOT_OPENAI_MODEL", "")
		}
		p = &OpenAIProvider{
			APIKey:          key,
			BaseURL:         trimURL(base),
			HTTP:            httpc,
			ReasoningEffort: envOr("PGBOT_AI_REASONING_EFFORT", ""),
		}

	default:
		return nil, fmt.Errorf("unknown PGBOT_AI_PROVIDER %q (want gemini, openai, anthropic, xai, responses, bedrock, or mantle)", name)
	}

	// A local endpoint (Ollama, vLLM, LM Studio) usually has no key at all, and
	// nothing leaves the machine — don't demand one there.
	if key == "" && !Local(base) {
		return nil, fmt.Errorf("no API key for provider %q — set PGBOT_AI_API_KEY (or %s). The key is never read from a flag", name, keyVarsFor(name))
	}
	return p.LanguageModel(context.Background(), model)
}

// detectProvider picks a provider from whichever key is present. OpenAI remains
// first because that was the established precedence before more providers were
// added. PGBOT_AI_PROVIDER removes any ambiguity when several keys are present.
func detectProvider() (string, error) {
	switch {
	case firstEnv("OPENAI_API_KEY", "OPENROUTER_API_KEY") != "":
		return "openai", nil
	case firstEnv("GEMINI_API_KEY", "GOOGLE_API_KEY") != "":
		return "gemini", nil
	case firstEnv("ANTHROPIC_API_KEY") != "":
		return "anthropic", nil
	case firstEnv("XAI_API_KEY", "GROK_API_KEY") != "":
		return "xai", nil
	case envOr("PGBOT_AI_API_KEY", "") != "" || Local(envOr("PGBOT_AI_BASE_URL", "")):
		// A generic key or a local endpoint with no provider named: /chat/completions
		// is the safe assumption — it's what every local server speaks.
		return "openai", nil
	}
	return "", fmt.Errorf("no model configured for `pgbot explain` — set one of GEMINI_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY, OPENROUTER_API_KEY, or XAI_API_KEY " +
		"(or PGBOT_AI_PROVIDER + PGBOT_AI_API_KEY, or PGBOT_AI_BASE_URL for a local model). Keys are never read from a flag")
}

func keyVarsFor(name string) string {
	switch name {
	case "gemini", "google":
		return "GEMINI_API_KEY / GOOGLE_API_KEY"
	case "anthropic", "claude":
		return "ANTHROPIC_API_KEY"
	case "xai", "grok", "responses":
		return "XAI_API_KEY / GROK_API_KEY"
	case "requesty":
		return "REQUESTY_API_KEY"
	case "opper":
		return "OPPER_API_KEY"
	case "aimlapi":
		return "AIMLAPI_API_KEY"
	default:
		return "OPENAI_API_KEY / OPENROUTER_API_KEY"
	}
}

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func trimURL(s string) string { return strings.TrimRight(s, "/") }

// displayURL shows scheme, host and path of an endpoint for an error message,
// dropping user info, query and fragment so nothing key-like is echoed back.
func displayURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return Host(s)
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}
