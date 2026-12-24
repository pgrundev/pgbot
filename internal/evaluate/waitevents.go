package evaluate

import "github.com/pgrundev/pgbot/internal/waitevent"

func init() {
	register(Kind{Name: "wait_events", Version: waitevent.Version,
		Summary: "what sessions wait for and what to look at next, for the wait events of pg_stat_activity",
		run: typed(func(q waitevent.Request) (any, error) {
			if len(q.Events) > waitevent.MaxEvents {
				return nil, Invalid("more than %d events", waitevent.MaxEvents)
			}
			return waitevent.Evaluate(q), nil
		})})
}
