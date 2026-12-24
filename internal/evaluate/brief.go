package evaluate

import "github.com/pgrundev/pgbot/internal/reviewprompt"

func init() {
	register(Kind{Name: "brief", Version: reviewprompt.Version,
		Summary: "the text to give to a colleague or a coding agent about a finding, a recommendation or an incident, the parts it was made of, and what was missing; no model is called",
		run: typed(func(in reviewprompt.Input) (any, error) {
			b, err := reviewprompt.Build(in)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return b, nil
		})})
}
