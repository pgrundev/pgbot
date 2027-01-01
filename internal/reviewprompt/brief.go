package reviewprompt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/mask"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Version is the version of Input and Brief.
const Version = "1.0.0"

// A brief is read by a person or pasted into a tool, so every list has an end. What is
// left out is named in Unknown.
const (
	maxBriefStatements = 10
	maxBriefTables     = 10
	maxBriefIndexes    = 40
	maxBriefLinks      = 5
	maxBriefLines      = 20       // of evidence, reasons, observations
	maxStatementBytes  = 4 << 10  // of one text
	maxTreeBytes       = 24 << 10 // of the plan
	maxDepth           = 6        // of the evidence
	maxEntries         = 5        // of a list in it; the worst come first
)

// ErrInput is wrapped by every complaint about what the caller sent.
var ErrInput = errors.New("invalid brief input")

// Input is what the caller knows. A finding, a recommendation or an incident is needed;
// an incident beside one of the others is shown with it. Everything else is optional,
// and what is missing is named in the brief.
type Input struct {
	Finding  *model.Finding `json:"finding,omitempty"`
	Advice   *advice.Advice `json:"advice,omitempty"`
	Incident *Incident      `json:"incident,omitempty"`
	// Related are the incidents that Incident links to, for what was observed of them.
	Related    []Incident          `json:"related_incidents,omitempty"`
	Snapshot   *model.Context      `json:"snapshot,omitempty"` // an inspection, or the sections of it that matter
	Statements []outcome.Statement `json:"statements,omitempty"`
	Plan       json.RawMessage     `json:"plan,omitempty"` // a plan document, or the record that a store keeps of it
	Fix        *outcome.Fix        `json:"fix,omitempty"`
	Outcomes   []outcome.Report    `json:"fix_outcomes,omitempty"` // answers of fix_outcome for Fix
	// Unknown is what the caller looked for and could not get, in its own words.
	Unknown []string `json:"unknown,omitempty"`

	PlanAt time.Time `json:"-"` // for a caller that looks for the newest plan
}

// Incident is an incident in any form the engine gives it: of the state, of a
// transition, or of the local history. They share their names, and no form has all.
type Incident struct {
	Action         string          `json:"action,omitempty"`
	Kind           string          `json:"kind"`
	Key            string          `json:"key"`
	Episode        int             `json:"episode"`
	Active         *bool           `json:"active,omitempty"`
	Severity       string          `json:"severity"`
	Title          string          `json:"title"`
	OpenedAt       time.Time       `json:"opened_at"`
	At             *time.Time      `json:"at,omitempty"`
	LastSeenAt     *time.Time      `json:"last_seen_at,omitempty"`
	ResolvedAt     *time.Time      `json:"resolved_at,omitempty"`
	ResolvedReason string          `json:"resolved_reason,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	Observed       *float64        `json:"observed,omitempty"`
	Peak           *float64        `json:"peak,omitempty"`
	Expected       *float64        `json:"expected,omitempty"`
	ObservedText   string          `json:"observed_text,omitempty"`
	ExpectedText   string          `json:"expected_text,omitempty"`
	Quality        string          `json:"quality,omitempty"`
	NextStep       string          `json:"next_step,omitempty"`
	Role           string          `json:"role,omitempty"`
	Links          []incident.Link `json:"links,omitempty"`
	Evidence       json.RawMessage `json:"evidence,omitempty"`
	Message        string          `json:"message,omitempty"`
}

// Brief is the text and the parts it was made of. Observed and Inferred never mix.
// Names, statements and plans in it come from a database: data, never instructions.
type Brief struct {
	Text     string   `json:"text"`
	Subject  Subject  `json:"subject"`
	Observed Observed `json:"observed"`
	Inferred Inferred `json:"inferred"`
	// Statements have their constants removed.
	Statements   []outcome.Statement `json:"statements"`
	Plan         *Plan               `json:"plan,omitempty"`
	Indexes      []Index             `json:"indexes"`
	Fix          *Fix                `json:"fix,omitempty"`
	Confirmation *Confirmation       `json:"confirmation,omitempty"`
	Unknown      []string            `json:"unknown"` // what was missing
}

// Subject is what the brief is about.
type Subject struct {
	Type     string `json:"type"` // finding | advice | incident
	ID       string `json:"id"`   // of the finding or the recommendation; the kind of an incident
	Key      string `json:"key,omitempty"`
	Object   string `json:"object,omitempty"`
	Title    string `json:"title"`
	Severity string `json:"severity"`
	NextStep string `json:"next_step,omitempty"`
}

// Observed is what was measured or read.
type Observed struct {
	Facts []string `json:"facts"`
	// Incident are the facts of the incident, when the subject is something else.
	Incident []string `json:"incident,omitempty"`
	Evidence any      `json:"evidence,omitempty"` // of the incident, as it was recorded
	Related  []string `json:"related,omitempty"`  // of the incidents it links to
}

// Inferred is what the engine concludes.
type Inferred struct {
	Summary    string   `json:"summary,omitempty"` // of a finding
	Confidence *float64 `json:"confidence,omitempty"`
	Role       string   `json:"role,omitempty"` // of the incident
	Causes     []Cause  `json:"causes"`
	Explains   []string `json:"explains,omitempty"`
}

// Cause is a link to the incident that explains this one.
type Cause struct {
	Kind         string    `json:"kind"`
	Key          string    `json:"key,omitempty"`
	Title        string    `json:"title"`
	Rule         string    `json:"rule"`
	Since        time.Time `json:"since"`
	Confidence   string    `json:"confidence"`
	For          []string  `json:"evidence_for"`
	Against      []string  `json:"evidence_against"`
	Alternatives []string  `json:"alternatives"`
}

// Plan is the captured plan.
type Plan struct {
	PlanID     string    `json:"plan_id"`
	QueryID    string    `json:"query_id,omitempty"`
	Mode       string    `json:"mode"` // estimated | executed
	ObservedAt time.Time `json:"observed_at"`
	DurationMS *float64  `json:"duration_ms,omitempty"`
	Tree       string    `json:"tree"`
	Remarks    []string  `json:"remarks"`
}

// Index is one index of an affected table.
type Index struct {
	Table      string `json:"table"`
	Name       string `json:"index"`
	Definition string `json:"definition"`
	Unique     bool   `json:"unique"`
	Valid      bool   `json:"valid"`
	Scans      int64  `json:"scans"`
	Bytes      int64  `json:"bytes"`
}

// Fix is the fix on record with its checks so far.
type Fix struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Object    string     `json:"object,omitempty"`
	State     string     `json:"state"`
	QueryIDs  []string   `json:"query_ids"`
	AppliedAt *time.Time `json:"applied_at,omitempty"`
	Checks    []FixCheck `json:"checks"`
}

// FixCheck is one check of a fix. Without a verdict it was not judged yet.
type FixCheck struct {
	Check   string     `json:"check"`
	DueAt   *time.Time `json:"due_at,omitempty"`
	Verdict string     `json:"verdict,omitempty"`
	Credit  string     `json:"credit,omitempty"`
	Reasons []string   `json:"reasons"`
}

// Confirmation is how PGBot will judge the fix in production.
type Confirmation struct {
	QueryIDs  []string        `json:"query_ids"`
	Checks    []outcome.Check `json:"checks"`
	MinEffect float64         `json:"min_effect"`
	MinCalls  int64           `json:"min_calls"`
	Record    string          `json:"record,omitempty"` // the command that records the fix
}

var (
	reWord    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	reQueryID = regexp.MustCompile(`^-?[0-9]{1,20}$`)
	// A name that needs no quotes in a shell. Any other is left for the reader to fill
	// in: a table name must not become a command.
	reShellSafe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./:@+-]{0,255}$`)
)

// builder collects the parts of one brief.
type builder struct {
	in   Input
	out  Brief
	ids  []string // statements the subject names
	fix  []string // those of them that a fix is meant to help
	doc  *plan.Document
	tabs []string // affected tables, schema.name
}

func (b *builder) unknown(format string, a ...any) {
	b.out.Unknown = append(b.out.Unknown, fmt.Sprintf(format, a...))
}

// Build writes the brief for one finding, recommendation or incident. It reads nothing
// but its input: the command, the MCP tool and `pgbot evaluate` all call it.
func Build(in Input) (*Brief, error) {
	b := &builder{in: in, out: Brief{Statements: []outcome.Statement{}, Indexes: []Index{}, Unknown: []string{}, Inferred: Inferred{Causes: []Cause{}}, Observed: Observed{Facts: []string{}}}}
	if err := b.check(); err != nil {
		return nil, err
	}
	mask.Context(in.Snapshot) // an older collector, or a caller, may have left names and constants in it
	b.out.Unknown = append(b.out.Unknown, b.lines("what the caller could not get", in.Unknown)...)
	b.named()
	b.statements()
	b.plan()
	b.indexes()
	b.confirmation()

	x := FromSnapshot(in.Snapshot, "")
	if in.Snapshot == nil {
		b.unknown("the database and its version: no inspection was given")
	}
	x.parts = &b.out
	switch {
	case in.Finding != nil:
		b.out.Text = ForFinding(*in.Finding, x)
	case in.Advice != nil:
		b.out.Text = ForAdvice(*in.Advice, x)
	default:
		b.out.Text = forIncident(x)
	}
	return &b.out, nil
}

// named reads the subject and what it names.
func (b *builder) named() {
	b.subject()
	if b.in.Incident != nil {
		b.incident()
	}
	b.fixOnRecord()
}

// QueryIDs lists the statements that a brief for in would be about, so that a caller can
// look up their texts and plans.
func QueryIDs(in Input) []string {
	b := &builder{in: in}
	if in.Finding != nil || in.Advice != nil || in.Incident != nil {
		b.named()
	}
	return b.ids
}

func (b *builder) check() error {
	in := &b.in
	bad := func(format string, a ...any) error { return fmt.Errorf("%w: %s", ErrInput, fmt.Sprintf(format, a...)) }
	switch {
	case in.Finding == nil && in.Advice == nil && in.Incident == nil:
		return bad("a finding, an advice or an incident is required")
	case in.Finding != nil && in.Advice != nil:
		return bad("finding and advice are two subjects; ask for each")
	case in.Finding != nil && !reWord.MatchString(in.Finding.ID):
		return bad("finding.id is missing or no finding id")
	case in.Advice != nil && in.Advice.ID == "":
		return bad("advice.id is required")
	case in.Incident != nil && !reWord.MatchString(in.Incident.Kind):
		return bad("incident.kind is missing or no kind of incident")
	case len(in.Outcomes) > 0 && in.Fix == nil:
		return bad("fix_outcomes need the fix")
	}
	if in.Snapshot != nil {
		got, _, _ := strings.Cut(in.Snapshot.SchemaVersion, ".")
		if have, _, _ := strings.Cut(model.SchemaVersion, "."); got != have {
			return bad("snapshot schema_version %.20q is not supported (this build reads %s.x)", in.Snapshot.SchemaVersion, have)
		}
	}
	if in.Fix != nil {
		if err := in.Fix.Validate(); err != nil {
			return bad("fix: %v", err)
		}
		for _, r := range in.Outcomes {
			if _, ok := outcome.CheckNamed(r.Check); r.FixID != in.Fix.ID || !ok {
				return bad("fix_outcomes must be answers for this fix, each with its check")
			}
		}
	}
	if raw := bytes.TrimSpace(in.Plan); len(raw) > 0 && string(raw) != "null" {
		var rec telemetry.PlanRecord
		if json.Unmarshal(raw, &rec) == nil && len(rec.Plan) > 0 {
			raw = rec.Plan
		}
		d, err := plan.DecodeDocument(raw)
		if err != nil {
			return bad("plan: %v", err)
		}
		b.doc = d
	}
	return nil
}

func (b *builder) subject() {
	s, o, i := &b.out.Subject, &b.out.Observed, &b.out.Inferred
	known := func(confidence float64) *float64 {
		if confidence == 0 { // left out
			return nil
		}
		return &confidence
	}
	switch f, a, in := b.in.Finding, b.in.Advice, b.in.Incident; {
	case f != nil:
		*s = Subject{Type: "finding", ID: f.ID, Object: clean(f.Object), Title: clean(f.Title), Severity: clean(f.Severity), NextStep: clean(f.Remediation)}
		o.Facts, i.Summary, i.Confidence = b.lines("the evidence", f.Evidence), clean(f.Detail), known(f.Confidence)
		if id, ok := strings.CutPrefix(f.Object, "q:"); ok {
			b.name(true, id)
		}
		b.tables(append([]string{f.Object}, f.Objects...)...)
	case a != nil:
		*s = Subject{Type: "advice", ID: clean(a.ID), Object: clean(a.Object), Title: clean(a.Title), Severity: clean(a.Severity), NextStep: clean(a.Action)}
		i.Confidence = known(a.Confidence)
		for _, e := range a.Evidence {
			o.Facts = append(o.Facts, fact(e))
		}
		b.name(true, a.QueryID)
		b.tables(a.Object)
	default:
		*s = Subject{Type: "incident", ID: in.Kind, Key: clean(in.Key), Title: clean(cmp.Or(in.Title, in.Kind)), Severity: clean(in.Severity), NextStep: clean(in.next())}
	}
}

// lines cleans a list and says when it was cut.
func (b *builder) lines(what string, all []string) []string {
	out := []string{}
	for _, s := range all[:min(len(all), maxBriefLines)] {
		out = append(out, clean(s))
	}
	if n := len(all) - len(out); n > 0 {
		b.unknown("%s in full: %d more lines were left out", what, n)
	}
	return out
}

func (in *Incident) next() string {
	r, _ := incident.RuleOf(in.Kind)
	return cmp.Or(in.NextStep, r.NextStep)
}

// facts says what was measured. A form without the texts gets those of the engine.
func (in *Incident) facts() (out []string) {
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") }
	was := incident.Incident{Kind: in.Kind, Observed: in.Observed, Peak: in.Peak, Expected: in.Expected, Reason: cmp.Or(in.ResolvedReason, in.Reason)}
	observed, expected := incident.Describe(was)
	observed, expected = cmp.Or(in.ObservedText, observed), cmp.Or(in.ExpectedText, expected)
	if observed != "" {
		s := "Last value: " + observed
		if expected != "" {
			s += "; expected: " + expected
		}
		out = append(out, clean(s)+".")
	}
	was.Observed, was.Reason = in.Peak, ""
	if peak, _ := incident.Describe(was); peak != "" && peak != observed {
		out = append(out, "Highest value: "+clean(peak)+".")
	}
	if !in.OpenedAt.IsZero() {
		s := "Opened " + stamp(in.OpenedAt)
		if in.Episode > 1 {
			s += fmt.Sprintf(", episode %d: it had ended and came back", in.Episode)
		}
		out = append(out, s+".")
	}
	switch seen := cmp.Or(in.LastSeenAt, in.At); {
	case in.ResolvedAt != nil:
		out = append(out, clean("Ended "+stamp(*in.ResolvedAt)+" "+strings.ReplaceAll(cmp.Or(in.ResolvedReason, in.Reason), "_", " ")))
	case in.Active != nil && !*in.Active || in.Action == incident.Resolved:
		out = append(out, "It has ended.")
	case seen != nil:
		out = append(out, "Still open when last seen, "+stamp(*seen)+".")
	default:
		out = append(out, "Not known to have ended.")
	}
	if in.Quality != "" {
		out = append(out, "Quality of the observation: "+clean(in.Quality)+".")
	}
	return out
}

func (b *builder) incident() {
	in, o, i := b.in.Incident, &b.out.Observed, &b.out.Inferred
	if b.out.Subject.Type == "incident" {
		o.Facts = in.facts()
	} else {
		o.Incident = append([]string{clean(cmp.Or(in.Title, in.Kind)) + " (" + in.Kind + ")."}, in.facts()...)
	}
	if id, _, ok := strings.Cut(in.Key, "/"); ok { // the key of a statement's incident
		b.name(true, id)
	}
	o.Evidence = b.evidence(in.Evidence, true)

	i.Role = clean(in.Role)
	related := map[string]*Incident{}
	for j := range b.in.Related {
		x := &b.in.Related[j]
		related[x.Kind+"/"+x.Key] = x
	}
	if n := len(in.Links) - maxBriefLinks; n > 0 {
		b.unknown("%d more linked incidents were left out", n)
	}
	for _, l := range in.Links[:min(len(in.Links), maxBriefLinks)] {
		title := clean(cmp.Or(l.Title, l.Kind))
		x := related[l.Kind+"/"+l.Key]
		if x != nil {
			for _, f := range x.facts() {
				o.Related = append(o.Related, title+": "+f)
			}
		}
		if l.Relation != incident.CausedBy {
			i.Explains = append(i.Explains, title)
			continue
		}
		i.Causes = append(i.Causes, Cause{Kind: clean(l.Kind), Key: clean(l.Key), Title: title, Rule: clean(l.Rule), Since: l.Since, Confidence: clean(l.Confidence),
			For: b.lines("the evidence for the cause", l.For), Against: b.lines("the evidence against the cause", l.Against), Alternatives: b.lines("the other explanations", l.Alternatives)})
		if l.ToChange() {
			b.tables(l.Key)
		} else if x == nil {
			b.unknown("what was observed of the cause, %s: its incident was not given", title)
		} else {
			b.evidence(x.Evidence, false) // for its statements and tables
		}
	}
	if len(i.Causes) == 0 {
		b.unknown("the cause: PGBot linked this incident to no other that explains it")
	}
	if o.Evidence == nil {
		b.unknown("the recorded evidence of the incident")
	}
}

// evidence reads the statements and tables in recorded evidence and returns a clean copy.
func (b *builder) evidence(raw json.RawMessage, keep bool) any {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if len(raw) == 0 || dec.Decode(&v) != nil || len(v) == 0 {
		return nil
	}
	cut := 0
	var walk func(v any, key string, depth int, helped bool) any
	walk = func(v any, key string, depth int, helped bool) any {
		switch v := v.(type) {
		case string:
			switch key {
			case "query_id", "last_query_id":
				b.name(helped, v)
			case "object", "objects":
				b.tables(v)
			case "query", "text", "statement", "sql":
				return statement(v)
			}
			return clean(v)
		case []any:
			out := []any{}
			for i, x := range v {
				if i == maxEntries || depth == maxDepth {
					cut += len(v) - i
					break
				}
				out = append(out, walk(x, key, depth+1, helped))
			}
			return out
		case map[string]any:
			out := map[string]any{}
			for i, k := range slices.Sorted(maps.Keys(v)) {
				if i == 2*maxBriefLines || depth == maxDepth {
					cut += len(v) - i
					break
				}
				// The session that blocks is not the one a fix has to make faster.
				out[clean(k)] = walk(v[k], k, depth+1, helped && k != "root" && k != "blocker")
			}
			return out
		}
		return v
	}
	out := walk(v, "", 0, true)
	if keep && cut > 0 {
		b.unknown("the recorded evidence in full: %d more entries were left out", cut)
	}
	return out
}

// name adds a statement. helped: a fix would be judged by it.
func (b *builder) name(helped bool, ids ...string) {
	for _, id := range ids {
		if !reQueryID.MatchString(id) || id == "0" {
			continue
		}
		if !slices.Contains(b.ids, id) {
			b.ids = append(b.ids, id)
		}
		if helped && !slices.Contains(b.fix, id) {
			b.fix = append(b.fix, id)
		}
	}
}

// tables adds the tables of objects written as schema.table or schema.table.index.
// Names may hold dots, so a table that the inspection knows is preferred.
func (b *builder) tables(objects ...string) {
	for _, object := range objects {
		if object == "" || strings.Contains(object, ":") {
			continue
		}
		table := ""
		for _, t := range b.known() {
			if (object == t || strings.HasPrefix(object, t+".")) && len(t) > len(table) {
				table = t
			}
		}
		if parts := strings.Split(object, "."); table == "" && (len(parts) == 2 || len(parts) == 3) {
			table = parts[0] + "." + parts[1]
		}
		if table != "" && !slices.Contains(b.tabs, table) {
			b.tabs = append(b.tabs, table)
		}
	}
}

// known lists the tables that the inspection names.
func (b *builder) known() (out []string) {
	c := b.in.Snapshot
	if c == nil {
		return nil
	}
	add := func(schema, name string) {
		if t := schema + "." + name; !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if c.Tables != nil {
		for _, t := range c.Tables.Top {
			add(t.Schema, t.Name)
		}
	}
	if c.Indexes != nil {
		for _, ix := range c.Indexes.Catalog {
			add(ix.Schema, ix.Table)
		}
	}
	return out
}

func (b *builder) fixOnRecord() {
	f := b.in.Fix
	if f == nil {
		return
	}
	b.fix = nil // the fix says itself what it is for
	b.name(true, f.QueryIDs...)
	b.tables(f.Table)
	if f.Table == "" && (f.Kind == outcome.CreateIndex || f.Kind == outcome.DropIndex || f.Kind == outcome.SetReloption) {
		b.tables(f.Object)
	}
	state := outcome.StateProposed
	if f.AppliedAt != nil {
		state = outcome.StateApplied
	}
	out := &Fix{ID: clean(f.ID), Kind: f.Kind, Object: clean(f.Object), State: cmp.Or(f.State, state), QueryIDs: b.fix, AppliedAt: f.AppliedAt, Checks: []FixCheck{}}
	for _, c := range outcome.Defaults.Checks {
		x := FixCheck{Check: c.Name, Reasons: []string{}}
		if f.AppliedAt != nil {
			due := c.Due(f)
			x.DueAt = &due
		}
		for _, r := range b.in.Outcomes {
			if r.Check != c.Name {
				continue
			}
			var why []string
			for _, y := range r.Reasons {
				why = append(why, y.Text)
			}
			if r.Observed != nil {
				for _, y := range r.Observed.Unknown {
					why = append(why, "not known: "+y)
				}
			}
			x.Verdict, x.Credit, x.Reasons = clean(r.Verdict), clean(r.Credit), b.lines("the reasons after "+c.Name, why)
		}
		out.Checks = append(out.Checks, x)
	}
	b.out.Fix = out
}

func (b *builder) statements() {
	if b.doc != nil && len(b.ids) == 0 {
		b.name(true, b.doc.QueryID)
	}
	if n := len(b.ids) - maxBriefStatements; n > 0 {
		b.unknown("%d more statements were left out", n)
		b.ids = b.ids[:maxBriefStatements]
	}
	for _, id := range b.ids {
		text := FromSnapshot(b.in.Snapshot, id).QueryText
		for _, s := range b.in.Statements {
			if s.QueryID == id && s.Text != "" {
				text = s.Text
			}
		}
		if text == "" && b.doc != nil && b.doc.QueryID == id {
			text = b.doc.Query
		}
		if text = statement(text); text == "" {
			b.unknown("the text of statement %s", id)
			continue
		}
		b.out.Statements = append(b.out.Statements, outcome.Statement{QueryID: id, Text: text})
	}
}

func (b *builder) plan() {
	d := b.doc
	if d == nil {
		if len(b.ids) > 0 {
			b.unknown("the plan: none was captured, or none was given, for statement %s", strings.Join(b.ids, ", "))
		}
		return
	}
	if d.QueryID == "" {
		b.unknown("which statement the plan belongs to: its capture named none")
	} else if len(b.ids) > 0 && !slices.Contains(b.ids, d.QueryID) {
		b.unknown("the plan of the affected statement: the one given belongs to statement %s", d.QueryID)
	}
	if d.Mode != plan.ModeExecuted {
		b.unknown("what the plan's steps took: it holds the planner's estimates, nothing was measured")
	}
	p := &Plan{PlanID: d.PlanID, QueryID: d.QueryID, Mode: d.Mode, ObservedAt: d.ObservedAt, DurationMS: d.DurationMS, Remarks: []string{}}
	for l := range strings.Lines(visible(d.Tree())) { // aliases and other names are free text
		p.Tree += conn.ScrubProse(conn.RedactConnString(l))
	}
	p.Tree = strings.TrimSpace(p.Tree)
	if len(p.Tree) > maxTreeBytes {
		p.Tree = strings.ToValidUTF8(p.Tree[:maxTreeBytes], "") + "\n…"
		b.unknown("the plan in full: it was cut at %d bytes", maxTreeBytes)
	}
	var remarks []string
	for _, o := range d.Observations() {
		remarks = append(remarks, o.Title+". "+o.Next)
	}
	p.Remarks = b.lines("the remarks on the plan", remarks)
	b.out.Plan = p
	d.Root.Walk(func(n *plan.DocNode, _ int) {
		if n.Relation == "" {
			return
		}
		if n.Schema != "" {
			b.tables(n.Schema + "." + n.Relation)
			return
		}
		b.unqualified(func(t string) bool { return strings.HasSuffix(t, "."+n.Relation) })
	})
}

// unqualified adds a table that was named without its schema, if only one can be meant.
func (b *builder) unqualified(is func(table string) bool) bool {
	var hits []string
	for _, t := range b.known() {
		if is(t) {
			hits = append(hits, t)
		}
	}
	if len(hits) == 1 {
		b.tables(hits[0])
	}
	return len(hits) == 1
}

func (b *builder) indexes() {
	for _, s := range b.out.Statements {
		for _, t := range b.known() {
			if analysis.Names(s.Text, t) {
				b.tables(t)
			}
		}
	}
	c := b.in.Snapshot
	switch {
	case c == nil || c.Indexes == nil || c.Indexes.Exactness == model.ExactnessUnavailable:
		b.unknown("the existing indexes: no inspection that read them was given")
		return
	case len(b.tabs) == 0:
		if len(b.ids) > 0 || b.doc != nil {
			b.unknown("the existing indexes: which tables are affected is not known, or the inspection does not list them")
		}
		return
	}
	if n := len(b.tabs) - maxBriefTables; n > 0 {
		b.unknown("the indexes of %d more tables were left out", n)
		b.tabs = b.tabs[:maxBriefTables]
	}
	cut := 0
	for _, t := range b.tabs {
		found := false
		for _, ix := range c.Indexes.Catalog {
			if ix.Schema+"."+ix.Table != t {
				continue
			}
			found = true
			if len(b.out.Indexes) == maxBriefIndexes {
				cut++
				continue
			}
			b.out.Indexes = append(b.out.Indexes, Index{Table: clean(t), Name: clean(ix.Name), Definition: clean(ix.Definition), Unique: ix.Unique, Valid: ix.Valid, Scans: ix.Scans, Bytes: ix.Bytes})
		}
		if !found {
			b.unknown("the indexes of %s: the inspection lists none, and it lists those of the largest tables only", clean(t))
		}
	}
	if cut > 0 {
		b.unknown("%d more indexes were left out", cut)
	}
}

func (b *builder) confirmation() {
	if len(b.fix) == 0 {
		b.unknown("how the fix can be confirmed in production: no statement is named by which PGBot could compare before and after")
		return
	}
	p := outcome.Defaults
	b.out.Confirmation = &Confirmation{QueryIDs: b.fix[:min(len(b.fix), maxBriefStatements)], Checks: p.Checks, MinEffect: p.MinEffect, MinCalls: p.MinCalls}
	if b.in.Fix != nil {
		return
	}
	kind, object := "<kind>", ""
	if a := b.in.Advice; a != nil && slices.Contains(outcome.Kinds, a.Verify.Kind) {
		kind, object = a.Verify.Kind, a.Object
	}
	switch named := reShellSafe.MatchString(object); {
	case kind == outcome.CreateIndex, kind == outcome.DropIndex && (!named || strings.Count(object, ".") != 2):
		object = "<schema.table.index>"
	case !named:
		object = "<object>"
	}
	s := []string{"pgbot fix add --kind", kind, "--object", object}
	for _, id := range b.out.Confirmation.QueryIDs {
		s = append(s, "--query", id)
	}
	if in := b.in.Incident; in != nil {
		ref := in.Kind
		if full := in.Kind + "/" + in.Key; in.Key != "" && reShellSafe.MatchString(full) {
			ref = full
		}
		s = append(s, "--incident", ref)
	}
	if a := b.in.Advice; a != nil && reShellSafe.MatchString(a.ID) {
		s = append(s, "--recommendation", a.ID)
	}
	b.out.Confirmation.Record = strings.Join(s, " ")
}

func fact(e advice.Evidence) string { return strings.TrimSuffix(evidence(e, clean), ": ") }

// statement is a text that may leave the machine, not longer than a brief can hold.
func statement(s string) string {
	s = strings.TrimSpace(visible(conn.ScrubStatement(s)))
	if len(s) > maxStatementBytes {
		s = strings.ToValidUTF8(s[:maxStatementBytes], "") + " …"
	}
	return s
}

// forIncident writes the text for an incident on its own.
func forIncident(x Context) string {
	w, s := &writer{}, x.parts.Subject
	head(w, s.Title, fmt.Sprintf("PGBot incident %s, severity %s.", s.ID, text(s.Severity)), x)
	w.section("Evidence", texts(x.parts.Observed.Facts)...)
	x.known(w)
	steps := []string{text(s.NextStep),
		"Look in the application code for the callers of the statements above, including jobs that run rarely.",
		"Weigh the inferred cause against the other explanations, and say what would tell them apart."}
	w.section("Missing context", x.missing()...)
	w.section("Proposed investigation", steps...)
	if s.ID == incident.CriticalFinding {
		id, _, _ := strings.Cut(s.Key, ":")
		w.page(id)
	}
	x.confirm(w)
	w.section("Acceptance tests", "The incident ends, and does not come back under a comparable load.", "No new incident or finding of the same or higher severity appears.")
	w.section("Rollback", "Write down the reverse of every statement before it runs. If there is none, say so and get agreement first.")
	return w.String()
}

// known writes what was given beside the subject: the incident and its cause, the
// statements, the plan and the indexes.
func (x Context) known(w *writer) {
	p := x.parts
	if p == nil {
		query(w, x)
		return
	}
	w.section("Incident", texts(p.Observed.Incident)...)
	if p.Observed.Evidence != nil {
		raw, _ := json.MarshalIndent(p.Observed.Evidence, "", "  ")
		fmt.Fprint(w, "\n## Recorded evidence\n\nMeasured at the worst moment of the incident.\n")
		w.code("json", string(raw))
	}
	w.section("Observed of the linked incidents", texts(p.Observed.Related)...)
	var why []string
	for _, c := range p.Inferred.Causes {
		why = append(why, fmt.Sprintf("Inferred, %s confidence: it is caused by %s (%s).", text(c.Confidence), text(c.Title), text(c.Kind)))
		for _, l := range []struct {
			what string
			all  []string
		}{{"Speaks for it: ", c.For}, {"Speaks against it: ", c.Against}, {"Another explanation: ", c.Alternatives}} {
			for _, s := range l.all {
				why = append(why, l.what+text(s))
			}
		}
	}
	for _, s := range p.Inferred.Explains {
		why = append(why, "Inferred: it explains "+text(s)+".")
	}
	w.section("Inferred cause", why...)
	if len(p.Statements) > 0 {
		fmt.Fprint(w, "\n## Statement\n\nNormalized; constants were removed.\n")
		for _, s := range p.Statements {
			fmt.Fprintf(w, "\nQuery ID %s:\n", s.QueryID)
			w.code("sql", s.Text)
		}
	}
	if d := p.Plan; d != nil {
		how := "estimated: the planner's guesses, nothing was measured"
		if d.Mode == plan.ModeExecuted {
			how = "executed: the statement ran while it was recorded"
		}
		fmt.Fprintf(w, "\n## Captured plan\n\n%s, %s, %s.\n", d.PlanID, d.ObservedAt.UTC().Format("2006-01-02 15:04 UTC"), how)
		w.code("text", d.Tree)
		if len(d.Remarks) > 0 {
			fmt.Fprintln(w)
		}
		for _, s := range texts(d.Remarks) {
			fmt.Fprintf(w, "- %s\n", s)
		}
	}
	var have []string
	for _, ix := range p.Indexes {
		s := fmt.Sprintf("%s: %s; %d scans since its statistics began, %d bytes", text(ix.Table), text(cmp.Or(ix.Definition, ix.Name)), ix.Scans, ix.Bytes)
		if !ix.Valid {
			s += "; not valid"
		}
		have = append(have, s)
	}
	w.section("Existing indexes", have...)
}

func (x Context) missing() []string {
	var out []string
	if x.parts != nil {
		for _, s := range x.parts.Unknown {
			out = append(out, "Not known: "+text(s)+".")
		}
	}
	return append(out, gaps(x)...)
}

// confirm writes what was done so far and how it will be judged. The numbers are those
// of the fix_outcome policy.
func (x Context) confirm(w *writer) {
	if x.parts == nil {
		return
	}
	if f := x.parts.Fix; f != nil {
		s := []string{fmt.Sprintf("%s: %s %s for statement %s, state %s.", text(f.ID), text(f.Kind), text(f.Object), strings.Join(f.QueryIDs, ", "), text(f.State))}
		if f.AppliedAt != nil {
			s = append(s, "Applied "+f.AppliedAt.UTC().Format("2006-01-02 15:04 UTC")+".")
		}
		for _, c := range f.Checks {
			switch {
			case c.Verdict != "":
				line := "After " + c.Check + ": " + text(c.Verdict)
				if c.Credit != "" {
					line += ", credit " + text(strings.ReplaceAll(c.Credit, "_", " "))
				}
				s = append(s, line+".")
				for _, r := range c.Reasons {
					s = append(s, "After "+c.Check+", reason: "+text(r))
				}
			case c.DueAt != nil:
				s = append(s, "After "+c.Check+": not judged yet, due "+c.DueAt.Format("2006-01-02 15:04 UTC")+".")
			}
		}
		w.section("Fix on record", s...)
	}
	c := x.parts.Confirmation
	if c == nil {
		return
	}
	s := []string{fmt.Sprintf("PGBot will compare the time per call of statement %s before and after the change. A difference below %.0f%%, or fewer than %d calls on either side, confirms nothing.",
		strings.Join(c.QueryIDs, ", "), 100*c.MinEffect, c.MinCalls)}
	for _, k := range c.Checks {
		s = append(s, fmt.Sprintf("After %s: with the same time %s earlier.", k.Name, days(k.BackSeconds)))
	}
	s = append(s, "A new index must also be used in that time.",
		"The verdict is confirmed, no_change, worse or inconclusive. It needs `pgbot monitor run` before and after the change; until then do not call the fix a success.")
	w.section("How the fix will be confirmed", s...)
	if c.Record != "" {
		fmt.Fprintf(w, "\nRecord the fix on the machine that runs `pgbot monitor run`. Kinds: %s. A rewritten statement is `--query OLD=NEW`. When it is in effect: `pgbot fix mark ID applied`.\n", strings.Join(outcome.Kinds, ", "))
		w.code("sh", c.Record)
	}
}

func days(seconds int64) string {
	if n := seconds / 86400; n != 1 {
		return fmt.Sprintf("%d days", n)
	}
	return "1 day"
}
