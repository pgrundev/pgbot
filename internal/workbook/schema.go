package workbook

import "github.com/pgrundev/pgbot/internal/model"

// Schema is the committed JSON Schema of the workbook file.
func Schema() []byte {
	return model.ReflectSchema(&Workbook{}, "https://pgbot.dev/schema/pgbot-workbook-"+SchemaVersion+".json",
		"A pgbot workbook file.")
}
