package evaluate

import "github.com/pgrundev/pgbot/internal/outcome"

func init() {
	register(Kind{Name: "fix_outcome", Version: outcome.Version,
		Summary:  "whether an applied fix helped in production: first the periods and statements to read, then from their rows the verdict, the reasons and what else changed",
		Defaults: outcome.Defaults,
		run: typed(func(q outcome.Request) (any, error) {
			r, err := outcome.Evaluate(q)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return r, nil
		})})
}
