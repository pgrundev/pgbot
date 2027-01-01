package evaluate

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/pgrundev/pgbot/internal/analysis"
)

func init() {
	register(Kind{Name: "analysis", Version: analysis.SchemaVersion,
		Summary: "findings and advice from an inspection; the document of `pgbot analyze --stdin`",
		run: func(raw json.RawMessage) (any, error) {
			in, ev, err := analysis.ReadInput(bytes.NewReader(raw))
			if errors.Is(err, analysis.ErrInput) {
				return nil, Invalid("%v", err)
			}
			if err != nil {
				return nil, err
			}
			return analysis.AnalyzeInput(in, ev), nil
		}})
}
