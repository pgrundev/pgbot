package evaluate

import (
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func init() {
	register(Kind{Name: "incidents", Version: incident.SchemaVersion,
		Summary:  "one step of following a database: a telemetry batch, or the news that none came, and the state of the step before",
		Defaults: incident.Defaults(),
		run: typed(func(in incident.Input) (any, error) {
			if in.Batch != nil && !Compatible(in.Batch.SchemaVersion, telemetry.SchemaVersion) {
				return nil, Invalid("telemetry_schema_version %q is not supported; this engine reads %s", in.Batch.SchemaVersion, telemetry.SchemaVersion)
			}
			out, err := incident.Evaluate(in)
			if err != nil {
				return nil, Invalid("%v", err)
			}
			return out, nil
		})})
	register(Kind{Name: "incident_rules", Version: incident.SchemaVersion,
		Summary:  "the incident rules in effect after overrides, and which overrides cannot be used",
		Defaults: incident.Defaults(),
		run: typed(func(in struct {
			Rules []incident.Override `json:"rules"`
		}) (any, error) {
			rules, problems := incident.Effective(in.Rules)
			return map[string]any{"rules": rules, "problems": problems}, nil
		})})
}
