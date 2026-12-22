package verifydoc

import "github.com/pgrundev/pgbot/internal/model"

// RequestSchema and ResultSchema are the committed JSON Schemas of both files.
func RequestSchema() []byte {
	return model.ReflectSchema(&Request{}, "https://pgbot.dev/schema/pgbot-verify-request-"+RequestVersion+".json",
		"What pgbot verify request exports for an external runner.")
}

func ResultSchema() []byte {
	return model.ReflectSchema(&Result{}, "https://pgbot.dev/schema/pgbot-verify-result-"+ResultVersion+".json",
		"What pgbot verify result reads from an external runner.")
}
