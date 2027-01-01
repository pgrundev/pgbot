package sampler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Status is a running collector's own health, written to a file after every
// batch and served by the opt-in listener.
type Status struct {
	CollectorID   string                      `json:"collector_id"`
	Version       string                      `json:"version"`
	PID           int                         `json:"pid"`
	Mode          string                      `json:"mode"`
	Target        *telemetry.Target           `json:"target,omitempty"`
	StartedAt     time.Time                   `json:"started_at"`
	UpdatedAt     time.Time                   `json:"updated_at"`
	StoppedAt     *time.Time                  `json:"stopped_at,omitempty"`
	LastSampleAt  *time.Time                  `json:"last_sample_at,omitempty"` // end of the last batch that observed activity
	Epoch         string                      `json:"epoch,omitempty"`
	Seq           int64                       `json:"seq"`
	Batches       int64                       `json:"batches"`
	SinkErrors    int64                       `json:"sink_errors"`
	LastSinkError string                      `json:"last_sink_error,omitempty"`
	MissedPolls   int64                       `json:"missed_polls"`
	FailedPolls   int64                       `json:"failed_polls"`
	DroppedItems  int64                       `json:"dropped_items"`
	Collectors    []telemetry.CollectorStatus `json:"collectors,omitempty"`
	Push          json.RawMessage             `json:"push,omitempty"` // push.Status
}

// StaleAfter is how long a live collector may go without finishing a batch.
const StaleAfter = 3 * FlushEvery

// Problem explains why the collector is not healthy at now, or returns "".
func (s Status) Problem(now time.Time) string {
	switch {
	case s.StoppedAt != nil:
		return "the collector was stopped at " + s.StoppedAt.UTC().Format(time.RFC3339)
	case now.Sub(s.UpdatedAt) > StaleAfter:
		return fmt.Sprintf("the collector has not reported for %s; it may have died", now.Sub(s.UpdatedAt).Round(time.Second))
	}
	for _, c := range s.Collectors {
		if c.Name == "activity" && c.Status != telemetry.StatusOK {
			return c.Status + ": " + c.Reason
		}
	}
	if s.LastSampleAt == nil {
		return "no successful sample yet"
	}
	return ""
}

// Tracker maintains a Status.
type Tracker struct {
	mu   sync.Mutex
	s    Status
	path string
	copy string // --status-file
	push func() any
}

// NewTracker keeps the status in memory; File makes it persistent.
func NewTracker(s Status) *Tracker {
	s.PID, s.StartedAt, s.UpdatedAt = os.Getpid(), time.Now().UTC(), time.Now().UTC()
	return &Tracker{s: s}
}

// Push adds the outbound queue's state to the status.
func (t *Tracker) Push(state func() any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.push = state
}

// File starts writing the status to path, once the target is known.
func (t *Tracker) File(path string, target telemetry.Target) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.path, t.s.Target = path, &target
	t.write()
}

// Copy also writes the status to path, from now on: before the target is known,
// this is the only place that tells why it cannot be reached.
func (t *Tracker) Copy(path string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.copy = path
	return t.save(path)
}

// Category records a change of one category's health between batches.
func (t *Tracker) Category(c telemetry.CollectorStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.s.UpdatedAt = time.Now().UTC()
	cs := append([]telemetry.CollectorStatus(nil), t.s.Collectors...) // the batch owns the old slice
	i := slices.IndexFunc(cs, func(x telemetry.CollectorStatus) bool { return x.Name == c.Name })
	if i < 0 {
		cs = append(cs, c)
	} else {
		cs[i] = c
	}
	t.s.Collectors = cs
	t.write()
}

// Batch records a finished batch.
func (t *Tracker) Batch(b *telemetry.Batch, sinkErr error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.s.UpdatedAt = time.Now().UTC()
	t.s.Epoch, t.s.Seq, t.s.Collectors = b.Epoch, b.Seq, b.Collectors
	target := b.Target
	t.s.Target = &target
	t.s.Batches++
	t.s.MissedPolls += int64(b.Coverage.MissedPolls)
	t.s.FailedPolls += int64(b.Coverage.FailedPolls)
	t.s.DroppedItems += b.Coverage.DroppedItems
	if b.Coverage.CoveredSeconds > 0 {
		end := b.End
		t.s.LastSampleAt = &end
	}
	if t.s.LastSinkError = ""; sinkErr != nil {
		t.s.SinkErrors++
		t.s.LastSinkError = sinkErr.Error()
	}
	t.write()
}

// Stop records a deliberate stop.
func (t *Tracker) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now().UTC()
	t.s.StoppedAt, t.s.UpdatedAt = &now, now
	t.write()
}

// Snapshot returns the current status.
func (t *Tracker) Snapshot() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.current()
}

func (t *Tracker) current() Status {
	s := t.s
	if t.push != nil {
		s.Push, _ = json.Marshal(t.push()) // a plain struct
	}
	return s
}

func (t *Tracker) write() {
	for _, p := range []string{t.path, t.copy} {
		if p != "" {
			_ = t.save(p) // the next batch tries again
		}
	}
}

func (t *Tracker) save(path string) error {
	b, err := json.MarshalIndent(t.current(), "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadStatuses loads every collector status file in dir.
func ReadStatuses(dir string) ([]Status, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "collector-*.json"))
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var s Status
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// Listen serves /livez, /readyz and /status on a loopback address. The status
// names a database, so it is never offered to other machines.
func (t *Tracker) Listen(addr string) (*http.Server, net.Addr, error) {
	if !IsLoopback(addr) {
		return nil, nil, fmt.Errorf("the health listener accepts only a loopback address, not %q", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if p := t.Snapshot().Problem(time.Now()); p != "" {
			http.Error(w, p, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(t.Snapshot())
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "pgbot: health listener: "+err.Error())
		}
	}()
	return srv, ln.Addr(), nil
}

// IsLoopback reports whether host:port names only this machine.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
