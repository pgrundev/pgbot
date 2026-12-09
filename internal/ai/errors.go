package ai

import (
	"errors"
	"fmt"
)

// ErrNoModel means no AI provider is configured — no key and no local endpoint.
// Commands whose AI part is optional (or the whole point, like `ask`) match it
// with errors.Is to show setup help instead of failing.
var ErrNoModel = errors.New("no AI model configured")

// SetupHelp is the how-to-add-a-key guide printed when ErrNoModel is hit.
const SetupHelp = `Set one API key in your environment, then run the command again:

  export OPENAI_API_KEY=sk-…        # OpenAI
  export ANTHROPIC_API_KEY=…        # Anthropic
  export GEMINI_API_KEY=…           # Google Gemini (AI Studio key)
  export XAI_API_KEY=…              # xAI
  export PGBOT_AI_BASE_URL=http://127.0.0.1:11434/v1   # or a local model (Ollama, LM Studio, vLLM)

To keep it, add the export line to ~/.zshrc or ~/.bashrc.
Keys are read only from the environment, never from a flag.
To use a different model, set PGBOT_AI_MODEL (export PGBOT_AI_MODEL=<model id>).`

// statusErr formats a provider HTTP error and, for auth failures, appends what
// to do about it: a 401 is a bad key, a 403 is almost always a key that may not
// use the default model (or is blocked in this region).
func statusErr(status int, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	switch status {
	case 401:
		msg += " — the API key was rejected; check it is correct and not revoked (set it in the provider's variable or PGBOT_AI_API_KEY)"
	case 403:
		msg += " — the key has no access to this model (or region); set PGBOT_AI_MODEL to a model your key can use"
	}
	return errors.New(msg)
}
