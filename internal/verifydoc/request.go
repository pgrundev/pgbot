package verifydoc

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
)

// RequestVersion is the schema of the exported request.
const RequestVersion = "1.0.0"

// Change kinds a runner may be asked to test.
const (
	KindCreateIndex = "create_index"
	KindRewrite     = "rewrite"
	KindMigration   = "migration"
)

const maxSQLBytes = 64 << 10

// Request asks an external runner to test one reviewed change. Exporting it
// starts nothing: it is a file somebody hands to a runner on purpose.
type Request struct {
	SchemaVersion string    `json:"verify_request_schema_version"`
	RequestID     string    `json:"request_id"`
	CreatedAt     time.Time `json:"created_at"`
	AdviceID      string    `json:"advice_id,omitempty"`
	// TargetAlias is the name the operator uses for the database. It is never a
	// host, address or connection string.
	TargetAlias string            `json:"target_alias"`
	VersionNum  int               `json:"version_num,omitempty"` // server_version_num the evidence came from
	Change      Change            `json:"change"`
	Affected    []AffectedQuery   `json:"affected_queries,omitempty"`
	Success     Success           `json:"success_criteria"`
	Evidence    []advice.Evidence `json:"evidence,omitempty"`
	Risks       []string          `json:"risks,omitempty"`
	Limitations []string          `json:"limitations,omitempty"`
	Provenance  Source            `json:"provenance"`
}

// Change is the reviewed text and who reviewed it.
type Change struct {
	Kind       string `json:"kind"`
	SQL        string `json:"sql"`
	SHA256     string `json:"sha256"` // of SQL, byte for byte
	Rollback   string `json:"rollback,omitempty"`
	ReviewedBy string `json:"reviewed_by"`
}

// AffectedQuery is a statement the change should help or must not hurt.
type AffectedQuery struct {
	QueryID string `json:"query_id"`
	Role    string `json:"role"`           // target | neighbor
	Text    string `json:"text,omitempty"` // normalized and scrubbed
	Calls   int64  `json:"calls,omitempty"`
}

// Success is what the requester will accept.
type Success struct {
	MinEffect          float64 `json:"min_effect"` // relative: 0.10 is 10%
	RequireImprovement bool    `json:"require_improvement"`
	AllowRegression    bool    `json:"allow_regression"` // of neighbouring queries
}

// Source identifies the tool that wrote the request.
type Source struct {
	Tool        string `json:"tool"`
	ToolVersion string `json:"tool_version"`
	Digest      string `json:"digest"`
	Signature   string `json:"signature,omitempty"`
}

// NewRequestID returns a random id.
func NewRequestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	return "vreq_" + hex.EncodeToString(b[:])
}

// FromAdvice fills in what a recommendation says. A request that already names a
// change keeps it and takes only the evidence.
func (r *Request) FromAdvice(a advice.Advice) error {
	if r.Change.Kind == "" {
		if a.Verify.Kind != KindCreateIndex || a.SQL == "" {
			return fmt.Errorf("%s is not an index to create", a.ID)
		}
		r.Change.Kind, r.Change.SQL, r.Change.Rollback = KindCreateIndex, a.SQL, a.Rollback
	}
	r.AdviceID, r.Evidence, r.Risks, r.Limitations = a.ID, a.Evidence, a.Risks, a.Limitations
	return nil
}

// Encode validates the request, fills in the change hash and the digest, and
// returns the file to export.
func (r *Request) Encode() ([]byte, error) {
	r.SchemaVersion = RequestVersion
	sum := sha256.Sum256([]byte(r.Change.SQL))
	r.Change.SHA256 = hex.EncodeToString(sum[:])
	r.Provenance.Digest, r.Provenance.Signature = "", ""
	if err := r.validate(); err != nil {
		return nil, fmt.Errorf("verify request: %w", err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	d, err := Digest(raw)
	if err != nil {
		return nil, err
	}
	r.Provenance.Digest = hex.EncodeToString(d[:])
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// ReadRequest decodes and checks an exported request.
func ReadRequest(raw []byte) (*Request, error) {
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("verify request is %d bytes, limit %d", len(raw), MaxBytes)
	}
	var r Request
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, errors.New("verify request: not valid JSON")
	}
	if err := checkMajor("verify request", r.SchemaVersion, RequestVersion); err != nil {
		return nil, err
	}
	if _, err := checkIntegrity(raw, r.Provenance.Digest, r.Provenance.Signature, nil); err != nil {
		return nil, fmt.Errorf("verify request: %w", err)
	}
	if sum := sha256.Sum256([]byte(r.Change.SQL)); !strings.EqualFold(r.Change.SHA256, hex.EncodeToString(sum[:])) {
		return nil, errors.New("verify request: the change does not match its hash")
	}
	if err := r.validate(); err != nil {
		return nil, fmt.Errorf("verify request: %w", err)
	}
	return &r, nil
}

var (
	reAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`) // no dot, colon or @: not a host or DSN
	reReqID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	// Anything that looks like a way to reach or log in to a server.
	reConnDetail   = regexp.MustCompile(`(?i)postgres(?:ql)?://|\b(?:password|passfile|sslkey|hostaddr)\s*=|\bpassword\s+'`)
	reCreateIndex  = regexp.MustCompile(`(?i)^\s*create\s+(?:unique\s+)?index\s`)
	rePlainSelect  = regexp.MustCompile(`(?i)^\s*select\s`)
	errConnDetails = errors.New("it contains a connection string or password")
)

func (r *Request) validate() error {
	c := r.Change
	switch {
	case !reReqID.MatchString(r.RequestID):
		return errors.New("request_id is missing or malformed")
	case r.CreatedAt.IsZero():
		return errors.New("created_at is missing")
	case !reAlias.MatchString(r.TargetAlias):
		return errors.New("target_alias must be a short name (letters, digits, - and _), not a host or connection string")
	case strings.TrimSpace(c.SQL) == "":
		return errors.New("there is no change to test")
	case len(c.SQL) > maxSQLBytes:
		return fmt.Errorf("the change is %d bytes, limit %d", len(c.SQL), maxSQLBytes)
	case strings.TrimSpace(c.ReviewedBy) == "":
		return errors.New("reviewed_by is required: a person has to have read the change")
	case r.Success.MinEffect < 0 || r.Success.MinEffect >= 1:
		return errors.New("min_effect is a fraction from 0 to below 1")
	}
	switch c.Kind {
	case KindCreateIndex:
		if !reCreateIndex.MatchString(c.SQL) || manyStatements(c.SQL) {
			return errors.New("a create_index change must be one CREATE INDEX statement")
		}
	case KindRewrite:
		if !rePlainSelect.MatchString(c.SQL) || manyStatements(c.SQL) {
			return errors.New("a rewrite must be one plain SELECT")
		}
	case KindMigration:
	default:
		return fmt.Errorf("unknown change kind %.40q", c.Kind)
	}
	for _, q := range r.Affected {
		if q.QueryID == "" || !in(q.Role, "target", "neighbor") {
			return errors.New("an affected query needs a query_id and the role target or neighbor")
		}
	}
	// No field may say how to reach a database, whoever filled it in.
	js, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if reConnDetail.Match(js) {
		return errConnDetails
	}
	return nil
}

// manyStatements reports a separator before the end. Literals and comments are
// blanked first, so a semicolon inside one does not count.
func manyStatements(sql string) bool {
	return strings.Contains(strings.TrimRight(strings.TrimSpace(conn.ScrubQueryText(sql)), ";"), ";")
}

// HasLiterals reports whether SQL carries constants or comments that would leave
// the machine with the request. The runner needs the exact text, so the request
// cannot scrub it; the caller must ask.
func HasLiterals(sql string) bool { return conn.ScrubQueryText(sql) != sql }
