package evaluate

import (
	"encoding/json"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/verdict"
	"github.com/pgrundev/pgbot/internal/verifydoc"
)

func init() {
	register(Kind{Name: "verify", Version: verdict.Version, Summary: "verdict and performance outcome of one tested change, from a runner's recorded timings and checks",
		run: typed(func(e verdict.Evidence) (any, error) {
			v, err := verdict.Judge(e)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return v, nil
		})})
	register(Kind{Name: "verify_plan", Version: verdict.Version, Summary: "policy and sample sizes of a test, to be fixed before anything is measured", Defaults: verdict.DefaultPlan,
		run: typed(func(c verdict.Criteria) (any, error) {
			p, err := c.Resolve()
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return p, nil
		})})
	register(Kind{Name: "verify_request", Version: verifydoc.RequestVersion, Summary: "request document that asks a runner to test a recommendation, with its digest", run: typed(verifyRequest)})
}

// requestInput turns a recommendation somebody reviewed into a request.
type requestInput struct {
	RequestID   string            `json:"request_id"`
	CreatedAt   time.Time         `json:"created_at"`
	TargetAlias string            `json:"target_alias"`
	ReviewedBy  string            `json:"reviewed_by"`
	Advice      advice.Advice     `json:"advice"`
	Criteria    verdict.Criteria  `json:"criteria"`
	Tool        *verifydoc.Source `json:"tool,omitempty"` // tool and tool_version of the caller
}

func verifyRequest(in requestInput) (any, error) {
	if !in.Advice.Verify.Eligible {
		why := in.Advice.Verify.Reason
		if why == "" {
			why = "this recommendation cannot be tested on a copy"
		}
		return nil, Invalid("%s", why)
	}
	p, err := in.Criteria.Resolve()
	if err != nil {
		return nil, Invalid("%v", err)
	}
	r := verifydoc.Request{RequestID: in.RequestID, CreatedAt: in.CreatedAt, TargetAlias: in.TargetAlias, Change: verifydoc.Change{ReviewedBy: in.ReviewedBy},
		Success:    verifydoc.Success{MinEffect: p.Policy.MinEffect, RequireImprovement: p.Policy.RequireImprovement, AllowRegression: p.Policy.AllowRegression},
		Provenance: verifydoc.Source{Tool: "pgbot evaluate"}}
	if t := in.Tool; t != nil {
		r.Provenance.Tool, r.Provenance.ToolVersion = t.Tool, t.ToolVersion
	}
	if err := r.FromAdvice(in.Advice); err != nil {
		return nil, Invalid("%v", err)
	}
	if in.Advice.QueryID != "" {
		r.Affected = []verifydoc.AffectedQuery{{QueryID: in.Advice.QueryID, Role: "target"}}
	}
	raw, err := r.Encode()
	if err != nil {
		return nil, Invalid("%v", err)
	}
	return json.RawMessage(raw), nil
}
