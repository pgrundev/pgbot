package evaluate

import "github.com/pgrundev/pgbot/internal/analysis"

func init() {
	register(Kind{Name: "query_windows", Version: "1.0.0",
		Summary:  "the two periods of a store's history to compare statements over, then from their rows the query_windows of an analysis",
		Defaults: analysis.WindowDefaults,
		run: typed(func(q analysis.WindowRequest) (any, error) {
			r, err := analysis.KeptWindows(q)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return r, nil
		})})
}
