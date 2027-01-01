// Package evaluate is PGBot's diagnostic contract: evidence in, verdict out.
// Every program that shows a PostgreSQL diagnosis asks it, through the command
// `pgbot evaluate` or by linking the packages it calls: the CLI, the MCP server,
// the desktop app, hosted services, CI and verification workers.
//
// An evaluation is a pure function of its request. It opens no connection or
// file, reads no configuration, and takes the time from the request, so the same
// request always gives the same answer. The caller keeps what must last between
// requests and hands it back.
package evaluate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// SchemaVersion versions the envelope. Each kind versions its own documents.
// Fields may be added within a major version; readers ignore unknown ones.
const SchemaVersion = "1.0.0"

// MaxRequest bounds one request.
const MaxRequest = 64 << 20

// Request is one question.
type Request struct {
	SchemaVersion string          `json:"evaluate_schema_version"`
	ID            string          `json:"id,omitempty"` // repeated in the answer
	Kind          string          `json:"kind"`
	Input         json.RawMessage `json:"input"`
}

// Response is its answer: a result or an error, never both.
type Response struct {
	SchemaVersion string `json:"evaluate_schema_version"`
	EngineVersion string `json:"engine_version"`
	ID            string `json:"id,omitempty"`
	Kind          string `json:"kind,omitempty"`
	KindVersion   string `json:"kind_version,omitempty"`
	Result        any    `json:"result,omitempty"`
	Error         *Error `json:"error,omitempty"`
}

// Error codes. A caller may try again after CodeInternal, not after the others.
const (
	CodeInvalid     = "invalid_input"
	CodeUnsupported = "unsupported" // a kind or major version this engine does not have
	CodeInternal    = "internal"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Invalid is an error the caller caused.
func Invalid(format string, a ...any) error {
	return &Error{Code: CodeInvalid, Message: fmt.Sprintf(format, a...)}
}

// Kind is one sort of evaluation.
type Kind struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Summary string `json:"summary"`
	// Defaults are the documented thresholds and policies, if the kind has any.
	Defaults any `json:"defaults,omitempty"`
	run      func(input json.RawMessage) (any, error)
}

var kinds []Kind

func register(k Kind) { kinds = append(kinds, k) }

// typed adapts a function over a document to a kind.
func typed[In any](f func(In) (any, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var in In
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, Invalid("the request has no input")
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, Invalid("input: %v", err)
		}
		return f(in)
	}
}

// Kinds lists what this engine evaluates, by name.
func Kinds() []Kind {
	out := slices.Clone(kinds)
	slices.SortFunc(out, func(a, b Kind) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Compatible reports whether a document's version has the major version have.
func Compatible(got, have string) bool {
	major := func(v string) string { m, _, _ := strings.Cut(v, "."); return m }
	return got != "" && major(got) == major(have)
}

// Do answers one request.
func Do(req Request, engineVersion string) (resp Response) {
	resp = Response{SchemaVersion: SchemaVersion, EngineVersion: engineVersion, ID: req.ID, Kind: req.Kind}
	fail := func(err error) {
		resp.Result = nil
		if !errors.As(err, &resp.Error) {
			resp.Error = &Error{Code: CodeInternal, Message: err.Error()}
		}
	}
	if !Compatible(req.SchemaVersion, SchemaVersion) {
		fail(&Error{Code: CodeUnsupported, Message: fmt.Sprintf("evaluate_schema_version %q is not supported; this engine speaks %s", req.SchemaVersion, SchemaVersion)})
		return resp
	}
	i := slices.IndexFunc(kinds, func(k Kind) bool { return k.Name == req.Kind })
	if i < 0 {
		fail(&Error{Code: CodeUnsupported, Message: fmt.Sprintf("unknown kind %q; run `pgbot evaluate --describe`", req.Kind)})
		return resp
	}
	resp.KindVersion = kinds[i].Version
	// One bad document must not take the answers to the others with it.
	defer func() {
		if r := recover(); r != nil {
			fail(errors.New("the evaluation failed on this input"))
		}
	}()
	result, err := kinds[i].run(req.Input)
	if err != nil {
		fail(err)
		return resp
	}
	resp.Result = result
	return resp
}

// ErrFailed is returned by Serve when an answer carries an error.
var ErrFailed = errors.New("an evaluation failed; its answer says why")

// Serve reads requests until the input ends and writes one answer a line, in
// order. A document it cannot read as JSON ends the session after its answer.
func Serve(r io.Reader, w io.Writer, engineVersion string) error {
	lim := &io.LimitedReader{R: r, N: MaxRequest}
	dec := json.NewDecoder(lim)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	failed, n := false, 0
	for ; ; n++ {
		var req Request
		lim.N = MaxRequest
		err := dec.Decode(&req)
		if errors.Is(err, io.EOF) && lim.N > 0 {
			break
		}
		var resp Response
		if err != nil {
			why := err.Error()
			if lim.N <= 0 {
				why = fmt.Sprintf("the request is larger than %d MB", MaxRequest>>20)
			}
			resp = Response{SchemaVersion: SchemaVersion, EngineVersion: engineVersion, Error: &Error{Code: CodeInvalid, Message: "cannot read the request: " + why}}
		} else {
			resp = Do(req, engineVersion)
		}
		failed = failed || resp.Error != nil
		if werr := enc.Encode(resp); werr != nil {
			return werr
		}
		if err != nil {
			break
		}
	}
	if n == 0 && !failed {
		return Invalid("no request on standard input")
	}
	if failed {
		return ErrFailed
	}
	return nil
}
