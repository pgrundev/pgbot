package model

// Health states, best first. HealthUnknown is not a grade: too little was seen.
const (
	HealthHealthy        = "healthy"
	HealthGood           = "good"
	HealthNeedsAttention = "needs_attention"
	HealthCritical       = "critical"
	HealthUnknown        = "unknown"
)

// How much of the database a health score rests on.
const (
	HealthComplete    = "complete"
	HealthPartial     = "partial"     // something was not visible: Gaps says what
	HealthUnavailable = "unavailable" // too little for a score
)

// The categories of a health score, by what goes wrong. Every finding belongs to
// exactly one.
const (
	CategoryPerformance = "performance" // statements are slower than they need to be, or wait
	CategoryIndexing    = "indexing"    // indexes that are missing, broken or of no use
	CategoryReliability = "reliability" // data can get lost, or the database or a copy can stop
	CategoryCapacity    = "capacity"    // something with a limit is running out
	CategorySecurity    = "security"    // somebody can reach what they should not
)

// HealthScore grades one inspection. It depends on nothing but the inspection:
// equal evidence always has an equal score.
type HealthScore struct {
	// Score is 100 minus what the findings cost, at least 0; null when unavailable.
	Score *int `json:"score" jsonschema:"nullable"`
	// State is what to tell a person. An open critical finding makes it critical
	// whatever the number is, and a view with large gaps is never healthy or good.
	State        string   `json:"state" jsonschema:"enum=healthy,enum=good,enum=needs_attention,enum=critical,enum=unknown"`
	Completeness string   `json:"completeness" jsonschema:"enum=complete,enum=partial,enum=unavailable"`
	Gaps         []string `json:"gaps,omitempty"` // what was not visible, in words
	Coverage     float64  `json:"coverage"`       // 0..1, the observed share of the category weights
	// Categories always holds all of them, in a fixed order.
	Categories []CategoryScore `json:"categories"`
	// Other are ids of findings that cost points and that this version does not know:
	// a document from another version may carry them.
	Other []string `json:"other_findings,omitempty"`
}

// CategoryScore is one part of a HealthScore.
type CategoryScore struct {
	Category string `json:"category" jsonschema:"enum=performance,enum=indexing,enum=reliability,enum=capacity,enum=security"`
	// Score is 100 minus what this category's findings cost; null when it was not
	// observed, which is not the same as healthy.
	Score  *int     `json:"score" jsonschema:"nullable"`
	State  string   `json:"state" jsonschema:"enum=healthy,enum=good,enum=needs_attention,enum=critical,enum=unknown"`
	Weight float64  `json:"weight"`             // its share of coverage
	IDs    []string `json:"findings,omitempty"` // ids of the findings that cost points, the most expensive first
}
