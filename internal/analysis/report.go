package analysis

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/diff"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/mask"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outlook"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// SchemaVersion versions both the Input and the Report document.
//
// 1.1.0: additive only — history in the Input; health_score and outlook in the
// Report.
const SchemaVersion = "1.1.0"

// MaxInputBytes bounds one analyze request.
const MaxInputBytes = 32 << 20

// Input is the document `pgbot analyze --stdin` reads. Every part is already
// sanitized by the PGBot that collected it; analyze scrubs query text again.
type Input struct {
	SchemaVersion string         `json:"analyze_schema_version"`
	Kind          string         `json:"kind,omitempty"` // index | query | vacuum | plan | all (default)
	Snapshot      *model.Context `json:"snapshot"`       // `pgbot inspect --json`
	// PreviousSnapshot is an earlier inspection of the same target. It enables
	// the history findings and, without query_windows, the query comparison.
	PreviousSnapshot *model.Context         `json:"previous_snapshot,omitempty"`
	QueryWindows     *WindowPair            `json:"query_windows,omitempty"`
	Plans            []telemetry.PlanRecord `json:"plans,omitempty"`
	// History is what the caller measured earlier, for the outlook and the findings
	// that rest on it.
	History *model.Past `json:"history,omitempty"`
}

// Report is the answer of `advise --kind ...` and `analyze`.
type Report struct {
	SchemaVersion string          `json:"analysis_schema_version"`
	Kind          string          `json:"kind"`
	CollectedAt   time.Time       `json:"collected_at"`
	Target        Target          `json:"target"`
	Findings      []model.Finding `json:"findings"`
	// HealthScore grades the findings, without those the snapshot has as suppressed.
	HealthScore *model.HealthScore `json:"health_score,omitempty"`
	Outlook     *model.Outlook     `json:"outlook,omitempty"`
	Advice      []advice.Advice    `json:"advice"`
	Comparison  *QueryComparison   `json:"query_comparison,omitempty"`
	NotChecked  []model.Unchecked  `json:"not_checked,omitempty"`
	Notes       []string           `json:"notes,omitempty"` // why an advisor stayed quiet or was limited
	// States gives the lifecycle state per advice id when history is kept.
	States map[string]string `json:"states,omitempty"`
}

// Target names what was analyzed, without connection details.
type Target struct {
	Database    string `json:"database"`
	Fingerprint string `json:"fingerprint,omitempty"`
	VersionNum  int    `json:"version_num"`
}

// ErrInput marks a document that cannot be analyzed, as opposed to a failure.
var ErrInput = errors.New("cannot analyze this document")

// ReadInput decodes, checks and scrubs one Input.
func ReadInput(r io.Reader) (*Input, Evidence, error) {
	fail := func(format string, a ...any) (*Input, Evidence, error) {
		return nil, Evidence{}, fmt.Errorf("%w: %s", ErrInput, fmt.Sprintf(format, a...))
	}
	raw, err := io.ReadAll(io.LimitReader(r, MaxInputBytes+1))
	if err != nil {
		return nil, Evidence{}, err
	}
	if len(raw) > MaxInputBytes {
		return fail("larger than %d bytes", MaxInputBytes)
	}
	// Versions first: a future document may not even decode into these types.
	var v struct {
		Version  string `json:"analyze_schema_version"`
		Snapshot *struct {
			Version string `json:"schema_version"`
		} `json:"snapshot"`
		Previous *struct {
			Version string `json:"schema_version"`
		} `json:"previous_snapshot"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return fail("not valid JSON: %v", err)
	}
	if major(v.Version) != major(SchemaVersion) {
		return fail("analyze_schema_version %q is not supported (this build reads %s.x)", v.Version, major(SchemaVersion))
	}
	if v.Snapshot == nil {
		return fail("snapshot is required")
	}
	if major(v.Snapshot.Version) != major(model.SchemaVersion) {
		return fail("snapshot schema_version %q is not supported (this build reads %s.x)", v.Snapshot.Version, major(model.SchemaVersion))
	}
	if v.Previous != nil && major(v.Previous.Version) != major(model.SchemaVersion) {
		return fail("previous_snapshot schema_version %q is not supported", v.Previous.Version)
	}
	var in Input
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&in); err != nil {
		return fail("%v", err)
	}
	if in.Kind != "" && !slices.Contains(Kinds, in.Kind) {
		return fail("kind must be one of %s", strings.Join(Kinds, ", "))
	}
	if in.Snapshot.CollectedAt.IsZero() {
		return fail("snapshot.collected_at is missing")
	}
	if p := in.PreviousSnapshot; p != nil {
		switch {
		case !p.CollectedAt.Before(in.Snapshot.CollectedAt):
			return fail("previous_snapshot must be older than snapshot")
		case p.Fingerprint != in.Snapshot.Fingerprint:
			return fail("previous_snapshot belongs to another target")
		}
	}
	if in.QueryWindows != nil {
		if err := in.QueryWindows.validate(); err != nil {
			return fail("query_windows: %v", err)
		}
	}
	ev := Evidence{Snapshot: in.Snapshot, Previous: in.PreviousSnapshot, Windows: in.QueryWindows}
	for i, p := range in.Plans {
		d, err := plan.DecodeDocument(p.Plan)
		if err != nil {
			return fail("plans[%d]: %v", i, err)
		}
		ev.Plans = append(ev.Plans, d)
	}
	if in.QueryWindows != nil {
		for _, w := range []*QueryWindow{in.QueryWindows.Baseline, in.QueryWindows.Current} {
			for i := range w.queries() {
				w.Queries[i].Text = conn.ScrubStatement(w.Queries[i].Text)
			}
		}
	}
	// A collector older than internal/mask sent names and constants. Nothing of
	// them may reach the output.
	in.Snapshot.Baseline = in.PreviousSnapshot
	mask.Context(in.Snapshot)
	in.Snapshot.Baseline = nil
	return &in, ev, nil
}

func major(v string) string {
	m, _, _ := strings.Cut(v, ".")
	return m
}

// NotChecked lists what this snapshot could not see: the area, what is missing
// and the command that adds it. An area that was read and found empty is not
// listed — that is a result, not a gap.
func NotChecked(c *model.Context) []model.Unchecked {
	var out []model.Unchecked
	add := func(area, missing, next string) {
		out = append(out, model.Unchecked{Area: area, Missing: missing, Next: next})
	}
	const grant = "GRANT pg_monitor TO <your pgbot role>;"
	unavailable := func(s model.Section) bool { return s.Exactness == model.ExactnessUnavailable }
	schemaOnly := c.Profile == "schema"
	if q := c.Queries; q != nil && !schemaOnly {
		switch {
		case !q.Enabled:
			add("query workload", "pg_stat_statements is not enabled", "see pgbot explain-finding pg_stat_statements_missing")
		case unavailable(q.Section):
			add("query workload", q.Reason, grant)
		case q.PgssHidden > 0:
			add("query workload", fmt.Sprintf("%d of %d statements belong to other roles and are hidden from this one", q.PgssHidden, max(q.PgssCount, q.PgssHidden)), grant)
		}
	}
	if t := c.Tables; t != nil && unavailable(t.Section) {
		add("tables and vacuum", t.Reason, grant)
	}
	if i := c.Indexes; i != nil && unavailable(i.Section) {
		add("indexes", i.Reason, grant)
	}
	if n, share := unreadable(c); share >= 0.1 {
		add("missing indexes", fmt.Sprintf("%d statement(s) that read a lot (%.0f%% of all execution time) are too complex for the statistics check", n, 100*share),
			"pgbot advise (asks the planner; needs hypopg and SELECT on their tables)")
	}
	if l := c.Limits; l != nil && l.ConnectionsUnclassified > 0 {
		add("connections", fmt.Sprintf("the state of %d other sessions is hidden; they are only counted", l.ConnectionsUnclassified), grant)
	}
	if l := c.Locks; l != nil && unavailable(l.Section) {
		add("blocking", l.Reason, grant)
	}
	if r := c.Replication; r != nil {
		if unavailable(r.Section) {
			add("replication", r.Reason, grant)
		}
		for _, m := range r.Unavailable {
			add("replication", m, grant)
		}
	}
	if s := c.Security; s != nil && unavailable(s.Section) {
		add("security", s.Reason, "the role needs to read the catalogs pg_class, pg_policy and pg_proc, as every role can by default; after a timeout, run pgbot again")
	} else if s != nil && len(s.APIRoles) > 0 && !s.Checked("view_bypasses_rls") {
		add("views and row level security", "before PostgreSQL 15 every view reads with its owner's rights, and no option changes that", "review the views and materialized views that "+strings.Join(s.APIRoles, " and ")+" can read; see pgbot explain-finding view_bypasses_rls")
	}
	if m := findings.MemoryNotChecked(c); m != "" && !schemaOnly {
		add("memory for sorts and hashes", m, "compare it with the server's memory; pgbot monitor run --host measures that where it runs beside the database")
	}
	if w := c.WaitProfile; w != nil && !w.Available && w.Reason != "" && w.Reason != model.WaitSamplerDisabledReason {
		add("wait events", w.Reason, grant)
	}
	return out
}

// AnalyzeInput answers one document. Findings are computed here, not trusted:
// the snapshot's own list is used only for what a snapshot cannot carry.
func AnalyzeInput(in *Input, ev Evidence) *Report {
	c := *in.Snapshot
	c.Findings = nil
	if prev := in.PreviousSnapshot; prev != nil && c.Deltas == nil && c.DeltaSuppressedReason == "" {
		if c.DeltaSuppressedReason = diff.StatsResetBetween(prev, &c); c.DeltaSuppressedReason == "" {
			c.Deltas = diff.Compute(&c, &diff.Baseline{CollectedAt: prev.CollectedAt, Context: prev}, nil)
		}
	}
	if c.DeltaSuppressedReason == "" {
		c.Baseline = in.PreviousSnapshot
	}
	c.Past = in.History
	c.Outlook = outlook.Compute(&c)
	c.HealthScore = nil // of the snapshot's own findings
	c.Findings = findings.Compute(&c)
	// index_invalid is judged from catalogue state that never leaves the
	// collecting process, so the collector's own finding is kept.
	for _, f := range in.Snapshot.Findings {
		if f.ID == "index_invalid" {
			f.Category = findings.Category(f.ID)
			c.Findings = append(c.Findings, f)
		}
	}
	// So is what its owner's configuration set aside: only the collector reads it.
	for _, was := range in.Snapshot.Findings {
		for i := range c.Findings {
			if f := &c.Findings[i]; was.Suppressed && f.ID == was.ID && f.Object == was.Object {
				f.Suppressed, f.SuppressionReason, f.SuppressionRule = true, was.SuppressionReason, was.SuppressionRule
			}
		}
	}
	if c.Findings == nil {
		c.Findings = []model.Finding{}
	}
	ev.Snapshot = &c
	return Analyze(ev, in.Kind)
}

// InputSchema and ReportSchema are the committed JSON Schemas.
func InputSchema() []byte {
	return model.ReflectSchema(&Input{}, "https://pgbot.dev/schema/pgbot-analyze-input-"+SchemaVersion+".json",
		"Standard input of pgbot analyze --stdin.")
}

func ReportSchema() []byte {
	return model.ReflectSchema(&Report{}, "https://pgbot.dev/schema/pgbot-analysis-"+SchemaVersion+".json",
		"Output of pgbot analyze --stdin and pgbot advise --kind ... --json.")
}
