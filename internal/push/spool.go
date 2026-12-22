// Package push sends collector batches to an operator-configured endpoint. A
// batch is written to disk first and removed only when the receiver confirms it,
// so an outage, a restart or a slow network never blocks collection or local
// history. What the limits force out is counted, never lost silently.
package push

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// The spool is a directory of gzip files named by batch start, epoch and
// sequence, so that a sorted listing is the sending order. A batch that was not
// tried yet ends in .new.gz; the first attempt fixes its content for good.
const (
	extNew    = ".new.gz"
	extFrozen = ".json.gz"
)

var reSpoolName = regexp.MustCompile(`^(\d{15})-[0-9a-zA-Z]{1,40}-\d{12}(\.new|\.json)\.gz$`)

type spool struct {
	dir      string
	maxBytes int64
	maxAge   time.Duration
}

type entry struct {
	name  string
	start time.Time // source clock
	since time.Time // waiting here since then, this machine's clock
	size  int64
}

func (e entry) base() string { b, _, _ := strings.Cut(e.name, "."); return b }

func openSpool(dir string, maxBytes int64, maxAge time.Duration) (*spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &spool{dir: dir, maxBytes: maxBytes, maxAge: maxAge}, nil
}

func (s *spool) list() (out []entry, total int64, err error) {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, 0, err
	}
	for _, f := range files {
		m := reSpoolName.FindStringSubmatch(f.Name())
		if m == nil {
			continue
		}
		st, err := f.Info()
		if err != nil {
			continue // sent a moment ago
		}
		ms, _ := strconv.ParseInt(m[1], 10, 64)
		out = append(out, entry{name: f.Name(), start: time.UnixMilli(ms), since: st.ModTime(), size: st.Size()})
		total += st.Size()
	}
	// After a crash both forms can exist; ".json" sorts first and counts.
	slices.SortFunc(out, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	return slices.CompactFunc(out, func(a, b entry) bool { return a.base() == b.base() }), total, nil
}

// add stores a batch and enforces the limits. It returns how many old batches
// had to go.
func (s *spool) add(b *telemetry.Batch, now time.Time) (dropped int64, err error) {
	body, err := json.Marshal(b)
	if err != nil {
		return 0, err
	}
	name := fmt.Sprintf("%015d-%s-%012d%s", b.Start.UnixMilli(), b.Epoch, b.Seq, extNew)
	if !reSpoolName.MatchString(name) {
		return 0, errors.New("the batch cannot be named")
	}
	if err := s.write(name, body); err != nil {
		return 0, err
	}
	return s.enforce(now)
}

func (s *spool) enforce(now time.Time) (dropped int64, err error) {
	all, total, err := s.list()
	if err != nil {
		return 0, err
	}
	for _, e := range all {
		if total <= s.maxBytes && now.Sub(e.since) <= s.maxAge {
			break
		}
		s.remove(e)
		total -= e.size
		dropped++
	}
	return dropped, nil
}

// remove forgets a batch, in either form.
func (s *spool) remove(e entry) {
	_ = os.Remove(filepath.Join(s.dir, e.base()+extNew))
	_ = os.Remove(filepath.Join(s.dir, e.base()+extFrozen))
}

// freeze returns the exact body to send. The first time, stamp fills in what is
// only known then; from there on the content never changes, also not after a
// restart, so the receiver sees the same document under one batch id.
func (s *spool) freeze(e entry, stamp func(*telemetry.Batch)) (id string, body []byte, err error) {
	raw, err := s.read(e.name)
	if err != nil {
		return "", nil, err
	}
	var b telemetry.Batch
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", nil, errDamaged
	}
	if strings.HasSuffix(e.name, extFrozen) {
		return b.BatchID, raw, nil
	}
	stamp(&b)
	if raw, err = json.Marshal(&b); err != nil {
		return "", nil, errDamaged
	}
	if err := s.write(e.base()+extFrozen, raw); err != nil {
		return "", nil, err
	}
	_ = os.Chtimes(filepath.Join(s.dir, e.base()+extFrozen), e.since, e.since) // it has waited since then
	_ = os.Remove(filepath.Join(s.dir, e.base()+extNew))                       // left over, it is ignored
	return b.BatchID, raw, nil
}

// errDamaged means a spool file that can never be sent.
var errDamaged = errors.New("damaged spool file")

func (s *spool) read(name string) ([]byte, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, errDamaged
	}
	b, err := io.ReadAll(io.LimitReader(z, telemetry.MaxBatchBytes+1))
	if err != nil {
		return nil, errDamaged
	}
	return b, nil
}

// write makes the file appear complete or not at all, and durable.
func (s *spool) write(name string, body []byte) error {
	f, err := os.CreateTemp(s.dir, ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(compress(body))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// clean removes what a crash left half written.
func (s *spool) clean() {
	old, _ := filepath.Glob(filepath.Join(s.dir, ".tmp-*"))
	for _, f := range old {
		_ = os.Remove(f)
	}
}

func compress(b []byte) []byte {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	_, _ = z.Write(b) // a bytes.Buffer does not fail
	_ = z.Close()
	return out.Bytes()
}

func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) }
