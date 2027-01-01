package plan

import "github.com/pgrundev/pgbot/internal/model"

// Schema is the committed JSON Schema of the sanitized plan document.
func Schema() []byte {
	return model.ReflectSchema(&Document{}, "https://pgbot.dev/schema/pgbot-plan-"+DocumentVersion+".json",
		"A sanitized query plan: pgbot plan import --json.")
}
