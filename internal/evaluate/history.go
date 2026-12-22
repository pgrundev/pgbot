package evaluate

import "github.com/pgrundev/pgbot/internal/timeline"

func init() {
	register(Kind{Name: "history", Version: "1.0.0",
		Summary:  "a past period from a store's grouped rows: coverage and gaps, load, waits, queries, one statement, blocking, logs, plans, metrics, host",
		Defaults: timeline.Defaults,
		run: typed(func(q timeline.Request) (any, error) {
			r, err := timeline.Answer(q)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return r, nil
		})})
}
