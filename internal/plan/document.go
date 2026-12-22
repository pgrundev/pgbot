package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// DocumentVersion versions the sanitized plan document. Additive fields keep the
// major version; DecodeDocument refuses another major.
const DocumentVersion = "1.0.0"

// Import limits. A plan is untrusted input: it may come from a log, a colleague
// or a pull request.
const (
	MaxInputBytes = 1 << 20
	MaxDepth      = 200
	MaxNodes      = 5000
	maxExprBytes  = 2000
	maxNameBytes  = 256
	maxListItems  = 64
)

// Plan modes, sources and query linkage.
const (
	ModeEstimated = "estimated" // the planner's guesses only
	ModeExecuted  = "executed"  // the statement ran while this plan was recorded

	SourceImport      = "import"
	SourceAutoExplain = "auto_explain"
	SourceBranch      = "branch"

	LinkQueryID   = "query_id"
	LinkAmbiguous = "ambiguous"
	LinkNone      = "none"
)

// ErrTooLarge marks a plan refused for its size, depth or node count, so a
// caller can count it apart from a malformed one.
var ErrTooLarge = errors.New("plan exceeds the import limits")

// ImportOptions is what the caller knows about a captured plan that the plan
// itself does not say.
type ImportOptions struct {
	ObservedAt time.Time
	Source     string
	VersionNum int
	QueryID    string
}

// Document is one sanitized plan: no literals, parameter values, comments or
// output lists, only the fields listed here. It is what gets stored, compared,
// exported and sent — the original text is never kept.
type Document struct {
	SchemaVersion string    `json:"plan_schema_version"`
	PlanID        string    `json:"plan_id"`
	StructureHash string    `json:"structure_hash"`
	ObservedAt    time.Time `json:"observed_at"`
	Source        string    `json:"source"`
	Mode          string    `json:"mode"`
	VersionNum    int       `json:"version_num,omitempty"`
	QueryID       string    `json:"query_id,omitempty"`
	Linkage       string    `json:"linkage"`
	Query         string    `json:"query,omitempty"` // scrubbed
	// DurationMS is the statement's elapsed time when the capture says so (an
	// auto_explain log line, or "Execution Time"). Set it before Record.
	DurationMS     *float64          `json:"duration_ms,omitempty"`
	PlanningTimeMS *float64          `json:"planning_time_ms,omitempty"`
	HasTiming      bool              `json:"has_timing"`
	HasBuffers     bool              `json:"has_buffers"`
	Settings       map[string]string `json:"settings,omitempty"` // allowlisted planner settings
	JITTimeMS      *float64          `json:"jit_time_ms,omitempty"`
	TriggerTimeMS  *float64          `json:"trigger_time_ms,omitempty"`
	Nodes          int               `json:"nodes"`
	Removed        int               `json:"removed_fields,omitempty"` // fields dropped by the sanitizer
	Root           *DocNode          `json:"root"`
}

// DocNode is one sanitized plan node. Pointers separate zero from not recorded.
// Times and rows are per loop, as PostgreSQL reports them, and inclusive of the
// children: never add a node's time to its children's.
type DocNode struct {
	Type          string   `json:"type"`
	Operation     string   `json:"operation,omitempty"` // Insert | Update | Delete | Merge | ...
	Strategy      string   `json:"strategy,omitempty"`
	PartialMode   string   `json:"partial_mode,omitempty"`
	Parent        string   `json:"parent,omitempty"`
	JoinType      string   `json:"join_type,omitempty"`
	Schema        string   `json:"schema,omitempty"`
	Relation      string   `json:"relation,omitempty"`
	Alias         string   `json:"alias,omitempty"`
	Index         string   `json:"index,omitempty"`
	ScanDirection string   `json:"scan_direction,omitempty"`
	CTE           string   `json:"cte,omitempty"`
	Subplan       string   `json:"subplan,omitempty"`
	Function      string   `json:"function,omitempty"`
	ParallelAware bool     `json:"parallel_aware,omitempty"`
	Disabled      bool     `json:"disabled,omitempty"` // PG18+: chosen although an enable_* setting is off
	Filter        string   `json:"filter,omitempty"`
	IndexCond     string   `json:"index_cond,omitempty"`
	RecheckCond   string   `json:"recheck_cond,omitempty"`
	HashCond      string   `json:"hash_cond,omitempty"`
	MergeCond     string   `json:"merge_cond,omitempty"`
	JoinFilter    string   `json:"join_filter,omitempty"`
	OtherCond     string   `json:"other_cond,omitempty"`
	SortKey       []string `json:"sort_key,omitempty"`
	PresortedKey  []string `json:"presorted_key,omitempty"`
	GroupKey      []string `json:"group_key,omitempty"`

	StartupCost    *float64 `json:"startup_cost,omitempty"`
	TotalCost      *float64 `json:"total_cost,omitempty"`
	PlanRows       *float64 `json:"plan_rows,omitempty"`
	PlanWidth      *float64 `json:"plan_width,omitempty"`
	WorkersPlanned *float64 `json:"workers_planned,omitempty"`

	ActualRows        *float64 `json:"actual_rows,omitempty"`
	ActualLoops       *float64 `json:"actual_loops,omitempty"`
	ActualStartupMS   *float64 `json:"actual_startup_ms,omitempty"`
	ActualTotalMS     *float64 `json:"actual_total_ms,omitempty"`
	WorkersLaunched   *float64 `json:"workers_launched,omitempty"`
	RowsRemovedFilter *float64 `json:"rows_removed_by_filter,omitempty"`
	RowsRemovedJoin   *float64 `json:"rows_removed_by_join_filter,omitempty"`
	RowsRemovedCheck  *float64 `json:"rows_removed_by_recheck,omitempty"`
	HeapFetches       *float64 `json:"heap_fetches,omitempty"`
	IndexSearches     *float64 `json:"index_searches,omitempty"` // PG18+

	SharedHit   *float64 `json:"shared_hit_blocks,omitempty"`
	SharedRead  *float64 `json:"shared_read_blocks,omitempty"`
	SharedDirty *float64 `json:"shared_dirtied_blocks,omitempty"`
	TempRead    *float64 `json:"temp_read_blocks,omitempty"`
	TempWritten *float64 `json:"temp_written_blocks,omitempty"`
	IOReadMS    *float64 `json:"io_read_ms,omitempty"`

	SortMethod  string   `json:"sort_method,omitempty"`
	SpaceType   string   `json:"space_type,omitempty"` // Memory | Disk
	SpaceUsedKB *float64 `json:"space_used_kb,omitempty"`
	HashBatches *float64 `json:"hash_batches,omitempty"`
	DiskUsageKB *float64 `json:"disk_usage_kb,omitempty"`
	PeakMemKB   *float64 `json:"peak_memory_kb,omitempty"`

	Children []*DocNode `json:"children,omitempty"`
}

// Import parses EXPLAIN (FORMAT JSON) output, or the JSON object auto_explain
// logs, and returns the sanitized document. It never contacts a database.
func Import(js []byte, opt ImportOptions) (*Document, error) {
	v, err := decodeBounded(js)
	if err != nil {
		return nil, err
	}
	arr, isArray := v.([]any)
	if isArray {
		if len(arr) != 1 {
			return nil, fmt.Errorf("plan JSON holds %d plans — import one at a time", len(arr))
		}
		v = arr[0]
	}
	top, _ := v.(map[string]any)
	rootObj, ok := top["Plan"].(map[string]any)
	if !ok {
		return nil, errors.New("not an EXPLAIN (FORMAT JSON) document: no Plan object")
	}

	d := &Document{SchemaVersion: DocumentVersion, ObservedAt: opt.ObservedAt.UTC(), Source: opt.Source, VersionNum: opt.VersionNum}
	if d.Source == "" {
		d.Source = SourceImport
		if _, logged := top["Query Text"]; logged && !isArray {
			d.Source = SourceAutoExplain
		}
	}
	p := parser{}
	if d.Root, err = p.node(rootObj, 1); err != nil {
		return nil, err
	}
	d.Removed = p.removed

	for k := range top {
		switch k {
		case "Plan", "Query Text", "Query Identifier", "Settings", "Planning", "Planning Time", "Execution Time", "JIT", "Triggers":
		default: // "Query Parameters" (bind values) lands here
			d.Removed++
		}
	}
	q, _ := top["Query Text"].(string)
	d.Query = cleanStatement(q)
	d.PlanningTimeMS = num(top, "Planning Time")
	d.DurationMS = num(top, "Execution Time")
	if jit, _ := top["JIT"].(map[string]any); jit != nil {
		timing, _ := jit["Timing"].(map[string]any)
		d.JITTimeMS = num(timing, "Total")
	}
	triggers, _ := top["Triggers"].([]any)
	for _, t := range triggers {
		m, _ := t.(map[string]any)
		d.TriggerTimeMS = plus(d.TriggerTimeMS, num(m, "Time"))
	}
	settings, _ := top["Settings"].(map[string]any)
	d.Settings = cleanSettings(settings, &d.Removed)
	d.link(opt.QueryID, queryIdentifier(top["Query Identifier"]))
	d.finish()
	return d, nil
}

// link records which statement the plan belongs to. Two different ids mean
// nobody knows, so the plan stays unlinked.
func (d *Document) link(given, found string) {
	d.QueryID, d.Linkage = "", LinkNone
	switch {
	case given != "" && found != "" && given != found:
		d.Linkage = LinkAmbiguous
	case given != "":
		d.QueryID, d.Linkage = given, LinkQueryID
	case found != "":
		d.QueryID, d.Linkage = found, LinkQueryID
	}
}

// finish derives mode, evidence flags and ids from the tree.
func (d *Document) finish() {
	d.Mode, d.HasTiming, d.HasBuffers, d.Nodes = ModeEstimated, false, false, 0
	d.Root.Walk(func(n *DocNode, _ int) {
		d.Nodes++
		if n.ActualLoops != nil {
			d.Mode = ModeExecuted
		}
		if n.ActualTotalMS != nil {
			d.HasTiming = true
		}
		if n.SharedHit != nil || n.SharedRead != nil || n.TempRead != nil || n.TempWritten != nil {
			d.HasBuffers = true
		}
	})
	h := sha256.New()
	fmt.Fprint(h, "pgbot-plan-structure-v1\n")
	d.Root.hashStructure(h)
	d.StructureHash = hex.EncodeToString(h.Sum(nil)[:8])

	// A log can be delivered twice and a file imported twice: the same capture
	// always gets the same id. When a file was imported is not part of its identity.
	at := d.ObservedAt
	if d.Source == SourceImport {
		at = time.Time{}
	}
	body, _ := json.Marshal(d.Root)
	h = sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n%s\n", d.Source, at.UTC().Format(time.RFC3339Nano), d.QueryID, d.Query)
	h.Write(body)
	d.PlanID = "plan_" + hex.EncodeToString(h.Sum(nil)[:8])
}

// Record is the plan as the collector batch carries it.
func (d *Document) Record() (telemetry.PlanRecord, error) {
	if d == nil || d.Root == nil {
		return telemetry.PlanRecord{}, errors.New("empty plan document")
	}
	body, err := json.Marshal(d)
	if err != nil {
		return telemetry.PlanRecord{}, err
	}
	return telemetry.PlanRecord{
		PlanID: d.PlanID, ObservedAt: d.ObservedAt, Source: d.Source, Mode: d.Mode,
		QueryID: d.QueryID, Linkage: d.Linkage, StructureHash: d.StructureHash,
		VersionNum: d.VersionNum, Settings: d.Settings, DurationMS: d.DurationMS,
		HasTiming: d.HasTiming, HasBuffers: d.HasBuffers, Plan: body,
	}, nil
}

// DecodeDocument reads a stored or exchanged document. It does not trust it: the
// id must match the content, every string goes through the sanitizer again, and
// the derived fields are recomputed.
func DecodeDocument(js []byte) (*Document, error) {
	if _, err := decodeBounded(js); err != nil {
		return nil, err
	}
	var d Document
	if err := json.Unmarshal(js, &d); err != nil {
		return nil, errors.New("not a pgbot plan document")
	}
	if major, _, _ := strings.Cut(d.SchemaVersion, "."); major != "1" {
		return nil, fmt.Errorf("unsupported plan document version %q (this build reads 1.x)", cleanName(d.SchemaVersion))
	}
	if d.Root == nil {
		return nil, errors.New("plan document has no root node")
	}
	id := d.PlanID
	d.finish()
	if id != d.PlanID {
		return nil, fmt.Errorf("plan document %q does not match its content — it was edited or damaged", cleanName(id))
	}
	nodes := 0
	if err := d.Root.clean(1, &nodes); err != nil {
		return nil, err
	}
	d.ObservedAt = d.ObservedAt.UTC()
	d.Query = cleanStatement(d.Query)
	if d.Source != SourceAutoExplain && d.Source != SourceBranch {
		d.Source = SourceImport
	}
	in := make(map[string]any, len(d.Settings))
	for k, v := range d.Settings {
		in[k] = v
	}
	d.Settings = cleanSettings(in, &d.Removed)
	if d.Linkage == LinkAmbiguous {
		d.QueryID = ""
	} else {
		given := d.QueryID
		if !reQueryID.MatchString(given) {
			given = ""
		}
		d.link(given, "")
	}
	d.finish()
	d.PlanID = id
	return &d, nil
}

// Walk visits the tree in display order with each node's depth.
func (n *DocNode) Walk(fn func(n *DocNode, depth int)) { n.walk(fn, 0) }

func (n *DocNode) walk(fn func(*DocNode, int), depth int) {
	if n == nil {
		return
	}
	fn(n, depth)
	for _, c := range n.Children {
		c.walk(fn, depth+1)
	}
}

// hashStructure covers what makes two plans the same shape: operators, join
// types, relations and indexes. Costs, rows, conditions, aliases and the
// schema (which only a VERBOSE plan prints) do not change the shape.
func (n *DocNode) hashStructure(w io.Writer) {
	if n == nil {
		return
	}
	fmt.Fprintf(w, "(%q", n.identity())
	for _, c := range n.Children {
		c.hashStructure(w)
	}
	fmt.Fprint(w, ")")
}

func (n *DocNode) identity() []string {
	parent := ""
	if n.Parent == "InitPlan" || n.Parent == "SubPlan" {
		parent = n.Parent
	}
	dir := ""
	if n.ScanDirection == "Backward" {
		dir = n.ScanDirection
	}
	return []string{n.Type, n.Operation, n.Strategy, n.PartialMode, parent, n.JoinType, n.Relation, n.Index, dir}
}
