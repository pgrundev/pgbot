package push

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// batchesPath is appended to the configured base address.
const batchesPath = "/v1/collector/batches"

// lateAfter is how long a batch may wait before its first attempt without being
// marked as backfill. The wait counts, not the batch's age: the database's clock
// may differ from this machine's.
const lateAfter = 5 * time.Minute

// Config says where batches go.
type Config struct {
	Base      string // https://host[/prefix]; plain http only to this machine
	Token     string // bearer token, or
	TokenFile string // a file only its owner can read, read again for every attempt
	CAFile    string // extra certificate authority
	Dir       string // spool root
	MaxBytes  int64
	MaxAge    time.Duration
	Version   string
	Logf      func(format string, args ...any)
}

// Status is the state of the outbound queue. It never holds the token, and of
// the receiver's answers only the machine-readable error code.
type Status struct {
	Endpoint  string `json:"endpoint"` // host only
	State     string `json:"state"`    // starting | ok | retrying | unauthorized | not_allowed | lease_held | misconfigured
	LastError string `json:"last_error,omitempty"`
	// Waiting is what lies in the spool; Oldest is the start of its first batch.
	Waiting      int        `json:"waiting"`
	WaitingBytes int64      `json:"waiting_bytes"`
	Oldest       *time.Time `json:"oldest,omitempty"`
	Sent         int64      `json:"sent"`
	Duplicates   int64      `json:"duplicates"`
	Rejected     int64      `json:"rejected"` // refused for good by the receiver
	LastRejected string     `json:"last_rejected,omitempty"`
	Dropped      int64      `json:"dropped"` // discarded by the spool's size or age limit
	LastSentAt   *time.Time `json:"last_sent_at,omitempty"`
	NextAttempt  *time.Time `json:"next_attempt,omitempty"`
}

// Pusher is a sampler.Sink that queues batches and a loop that sends them.
type Pusher struct {
	cfg    Config
	url    string
	client *http.Client
	wake   chan struct{}
	stop   context.CancelFunc
	done   chan struct{}
	idle   chan struct{} // signalled when the spool is empty or sending has to wait
	base   time.Duration // first retry delay; shortened in tests

	mu     sync.Mutex
	spool  *spool
	st     Status
	unsaid int64 // drops the receiver was not told about
}

// New checks the configuration. Nothing is sent before Start.
func New(cfg Config) (*Pusher, error) {
	u, err := url.Parse(cfg.Base)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("not a valid address")
	}
	switch {
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return nil, errors.New("the address must not contain credentials or parameters")
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return nil, errors.New("only https is allowed; plain http is accepted for this machine alone")
	case u.Scheme != "https" && u.Scheme != "http":
		return nil, errors.New("the address must start with https://")
	}
	if (cfg.Token == "") == (cfg.TokenFile == "") {
		return nil, errors.New("set the token in either $PGBOT_PUSH_TOKEN or --push-token-file")
	}
	if cfg.MaxBytes <= 0 || cfg.MaxAge <= 0 {
		return nil, errors.New("the spool limits must be positive")
	}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("certificate authority: %w", err)
		}
		if tlsConf.RootCAs, err = x509.SystemCertPool(); err != nil {
			tlsConf.RootCAs = x509.NewCertPool()
		}
		if !tlsConf.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("certificate authority: no PEM certificate in the file")
		}
	}
	p := &Pusher{cfg: cfg, url: strings.TrimRight(u.String(), "/") + batchesPath, wake: make(chan struct{}, 1), idle: make(chan struct{}, 1),
		done: make(chan struct{}), base: time.Second, st: Status{Endpoint: u.Host, State: "starting"},
		client: &http.Client{Timeout: 30 * time.Second,
			// A redirect could carry the token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsConf, ForceAttemptHTTP2: true,
				TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: 1}}}
	if _, err := p.token(); err != nil {
		return nil, err
	}
	return p, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (p *Pusher) token() (string, error) {
	t := p.cfg.Token
	if p.cfg.TokenFile != "" {
		st, err := os.Stat(p.cfg.TokenFile)
		if err != nil {
			return "", errors.New("the token file cannot be read")
		}
		if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
			return "", errors.New("the token file is accessible to other users; chmod 600 it")
		}
		b, err := os.ReadFile(p.cfg.TokenFile)
		if err != nil {
			return "", errors.New("the token file cannot be read")
		}
		t = string(b)
	}
	t = strings.TrimSpace(t)
	if t == "" || strings.ContainsFunc(t, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("the token is empty or not one line of plain text")
	}
	return t, nil
}

// Start opens the target's spool, including what an earlier run left there, and
// begins sending. Call it once, while holding the target's lock.
func (p *Pusher) Start(target string) error {
	s, err := openSpool(filepath.Join(p.cfg.Dir, target), p.cfg.MaxBytes, p.cfg.MaxAge)
	if err != nil {
		return err
	}
	s.clean()
	p.mu.Lock()
	p.spool = s
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	go p.loop(ctx)
	return nil
}

// Write queues one batch. It touches the disk only, never the network.
func (p *Pusher) Write(_ context.Context, e sampler.Envelope) error {
	b := *e.Batch
	if raw, err := json.Marshal(&b); err == nil && len(raw) > telemetry.MaxBatchBytes-1024 {
		b.Snapshot = nil // the largest part, and a new one comes
		if raw, err = json.Marshal(&b); err == nil && len(raw) > telemetry.MaxBatchBytes-1024 {
			b.Coverage.DroppedItems += int64(len(b.Plans))
			b.Plans = nil // up to 1 MB each
		}
	}
	p.mu.Lock()
	s := p.spool
	p.mu.Unlock()
	if s == nil {
		return errors.New("push: not started")
	}
	n, err := s.add(&b, time.Now())
	if err != nil {
		p.dropped(1)
		return errors.New("push: the spool cannot be written")
	}
	p.dropped(n)
	poke(p.wake)
	return nil
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (p *Pusher) dropped(n int64) {
	if n == 0 {
		return
	}
	p.mu.Lock()
	p.st.Dropped += n
	p.unsaid += n
	p.mu.Unlock()
	p.cfg.Logf("push: %d batches dropped before they were sent; local history is not affected", n)
}

// Close sends what is left for at most grace, then stops. The rest stays in the
// spool for the next run.
func (p *Pusher) Close(grace time.Duration) {
	if p.stop == nil {
		return
	}
	p.mu.Lock()
	waiting := p.st.NextAttempt != nil
	p.mu.Unlock()
	if !waiting { // during a backoff nothing would be sent anyway
		select { // forget a signal from before the last batch
		case <-p.idle:
		default:
		}
		poke(p.wake)
		select {
		case <-p.idle:
		case <-time.After(grace):
		}
	}
	p.stop()
	<-p.done
}

// Status describes the queue now.
func (p *Pusher) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.st
	if p.spool != nil {
		if all, total, err := p.spool.list(); err == nil && len(all) > 0 {
			oldest := all[0].start.UTC()
			st.Waiting, st.WaitingBytes, st.Oldest = len(all), total, &oldest
		}
	}
	return st
}

// outcome is what one attempt means for the batch and for the next attempt.
type outcome struct {
	state     string // "" = the batch is done with
	code      string // for people: an error code or a fixed phrase
	drop      bool   // the batch will never be accepted
	duplicate bool
	slow      bool // only an operator can fix it
	wait      time.Duration
}

const (
	maxBackoff   = time.Minute
	slowRetry    = 5 * time.Minute
	maxRetryWait = time.Hour
	drainPause   = 300 * time.Millisecond // backlog pace: at most 200 batches a minute
)

func (p *Pusher) loop(ctx context.Context) {
	defer close(p.done)
	for failures := 0; ; {
		if n, err := p.spool.enforce(time.Now()); err == nil {
			p.dropped(n)
		}
		all, _, err := p.spool.list()
		if err != nil || len(all) == 0 {
			poke(p.idle)
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-time.After(time.Minute):
			}
			continue
		}
		o := p.attempt(ctx, all[0])
		if ctx.Err() != nil {
			return
		}
		if o.state == "" {
			if failures = 0; len(all) > 1 && !pause(ctx, drainPause) {
				return
			}
			continue
		}
		failures++
		wait := min(maxBackoff, p.base<<min(failures-1, 10))
		if o.slow {
			wait = slowRetry
		}
		// Spread by 25% either way, but never before the moment the server named.
		wait = max(time.Duration(float64(wait)*(0.75+rand.Float64()/2)), o.wait+rand.N(p.base))
		next := time.Now().Add(wait).UTC()
		p.mu.Lock()
		p.st.NextAttempt = &next
		p.mu.Unlock()
		poke(p.idle)
		if !pause(ctx, wait) { // new batches do not shorten the wait
			return
		}
	}
}

func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// attempt sends one batch and records the result.
func (p *Pusher) attempt(ctx context.Context, e entry) outcome {
	p.mu.Lock()
	unsaid := p.unsaid
	p.mu.Unlock()
	stamped := false
	id, body, err := p.spool.freeze(e, func(b *telemetry.Batch) {
		stamped = true
		b.SentAt = time.Now().UTC()
		b.Backfill = b.Backfill || time.Since(e.since) > lateAfter
		b.Coverage.DroppedBatches += unsaid
	})
	switch {
	case gone(err): // the limits just removed it
		return outcome{}
	case errors.Is(err, errDamaged):
		p.spool.remove(e)
		p.dropped(1)
		return outcome{}
	case err != nil:
		return p.record(outcome{state: "retrying", code: "the spool cannot be written"})
	}
	if stamped {
		p.mu.Lock()
		p.unsaid -= unsaid
		p.mu.Unlock()
	}
	o := p.send(ctx, id, body)
	if o.state != "" && ctx.Err() != nil {
		return o // stopped in the middle; the next run sends the same bytes again
	}
	if o.state == "" {
		p.spool.remove(e)
	}
	return p.record(o)
}

func (p *Pusher) record(o outcome) outcome {
	p.mu.Lock()
	old := p.st.State
	p.st.NextAttempt = nil
	switch {
	case o.drop:
		p.st.Rejected++
		p.st.LastRejected = o.code
	case o.state == "":
		now := time.Now().UTC()
		p.st.State, p.st.LastError, p.st.LastSentAt = "ok", "", &now
		p.st.Sent++
		if o.duplicate {
			p.st.Duplicates++
		}
	default:
		p.st.State, p.st.LastError = o.state, o.code
	}
	cur := p.st.State
	p.mu.Unlock()
	switch {
	case o.drop:
		p.cfg.Logf("push: a batch was refused for good (%s) and dropped; local history has it", o.code)
	case cur != old && (cur != "ok" || old != "starting"):
		p.cfg.Logf("push: %s %s", cur, o.code)
	}
	return o
}

var reCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func (p *Pusher) send(ctx context.Context, id string, body []byte) outcome {
	token, err := p.token()
	if err != nil {
		return outcome{state: "misconfigured", code: err.Error(), slow: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(compress(body)))
	if err != nil {
		return outcome{state: "misconfigured", code: "invalid address", slow: true}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("User-Agent", "pgbot/"+p.cfg.Version)
	resp, err := p.client.Do(req)
	if err != nil {
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) {
			return outcome{state: "misconfigured", code: "the server's certificate is not trusted", slow: true}
		}
		return outcome{state: "retrying", code: "no answer"} // err names the address
	}
	defer resp.Body.Close() //nolint:errcheck // read below
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var answer struct {
		Status  string `json:"status"`
		BatchID string `json:"batch_id"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(raw, &answer) // a proxy's page leaves it empty
	code := fmt.Sprintf("HTTP %d", resp.StatusCode)
	if reCode.MatchString(answer.Error) {
		code += " " + answer.Error
	}
	wait := retryAfter(resp)
	switch c := resp.StatusCode; {
	case c == http.StatusAccepted && answer.BatchID == id && (answer.Status == "stored" || answer.Status == "duplicate"):
		return outcome{duplicate: answer.Status == "duplicate"}
	case c >= 200 && c < 300: // someone answered, but nobody confirmed this batch
		return outcome{state: "retrying", code: code + " without a confirmation"}
	case c >= 300 && c < 400:
		return outcome{state: "misconfigured", code: code + ": redirects are refused", slow: true}
	case c == http.StatusBadRequest, c == http.StatusRequestEntityTooLarge, c == http.StatusUnprocessableEntity:
		return outcome{code: code, drop: true}
	case c == http.StatusUnauthorized:
		return outcome{state: "unauthorized", code: code, slow: true, wait: wait}
	case c == http.StatusForbidden, c == http.StatusPaymentRequired:
		return outcome{state: "not_allowed", code: code, slow: true, wait: wait}
	case c == http.StatusConflict:
		return outcome{state: "lease_held", code: code, wait: wait}
	case c == http.StatusTooManyRequests, c == http.StatusRequestTimeout, c >= 500:
		return outcome{state: "retrying", code: code, wait: wait}
	default: // 404 and the like: the address is wrong, the batch is not
		return outcome{state: "misconfigured", code: code, slow: true}
	}
}

// retryAfter reads both forms of the header, within reason.
func retryAfter(r *http.Response) time.Duration {
	v := r.Header.Get("Retry-After")
	d := time.Duration(0)
	if sec, err := strconv.ParseInt(v, 10, 32); err == nil {
		d = time.Duration(sec) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		d = time.Until(at)
	}
	return min(max(d, 0), maxRetryWait)
}
