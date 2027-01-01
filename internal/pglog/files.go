package pglog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pggo"
)

// LogFile is one file of a log directory.
type LogFile struct {
	Name string
	Size int64
	Mod  time.Time
}

// Files is where server log files are read from: this machine's file system, or
// the server itself over SQL.
type Files interface {
	// List returns the candidates of one format, oldest first.
	List(ctx context.Context) ([]LogFile, error)
	ReadAt(ctx context.Context, name string, off, length int64) ([]byte, error)
	// Source names the set of files; a cursor is only valid for the same one.
	Source() string
}

// ErrNoLogFiles means the source exists but holds no log file yet.
var ErrNoLogFiles = errors.New("no log file found")

// Cursor is where reading stopped. The file is recognised by a hash of its first
// bytes, not by name: rotation renames files, and copytruncate reuses one.
type Cursor struct {
	Source string `json:"source"` // which --log-file or server it belongs to
	Name   string `json:"name"`
	Head   string `json:"head"`
	HeadN  int64  `json:"head_n"`
	Offset int64  `json:"offset"`
}

const headBytes = 256

// Tail reads a growing, rotating set of log files from where it stopped.
type Tail struct {
	files   Files
	opt     Options
	cur     Cursor
	known   bool // cur names a file
	scan    *Scanner
	quiet   bool // the last read found nothing new
	counts  Counts
	lost    int64 // times the file was gone before it was read to its end
	started bool
	resync  bool // reading began at an arbitrary point, maybe inside a record
}

// NewTail resumes at cursor ("" = the current end of the newest file, or its
// beginning when fromStart is set).
func NewTail(f Files, o Options, cursor string, fromStart bool) (*Tail, error) {
	t := &Tail{files: f, opt: o, started: fromStart}
	if _, err := NewScanner(FormatStderr, o, 0, false); err != nil {
		return nil, err
	}
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &t.cur); err != nil {
			return nil, fmt.Errorf("log cursor: %w", err)
		}
		if t.cur.Source == f.Source() {
			t.known, t.started = true, true
		} else {
			t.cur = Cursor{}
		}
	}
	return t, nil
}

// Cursor is where a later process can resume: before any record that was not
// returned yet.
func (t *Tail) Cursor() string {
	if !t.known {
		return ""
	}
	c := t.cur
	c.Source = t.files.Source()
	if t.scan != nil {
		c.Offset = t.scan.Offset()
	}
	b, _ := json.Marshal(c)
	return string(b)
}

// Counts adds up everything read so far. Lost is how often a file disappeared or
// was truncated before its end was read.
func (t *Tail) Counts() (c Counts, lost int64) {
	c = t.counts
	if t.scan != nil {
		c.add(t.scan.Counts)
	}
	return c, t.lost
}

func (c *Counts) add(o Counts) {
	c.Records += o.Records
	c.Malformed += o.Malformed
	c.Oversized += o.Oversized
	c.BadTime += o.BadTime
	c.BadEncoding += o.BadEncoding
}

// Read returns the records completed since the last call, reading at most about
// limit bytes. more says that there is a backlog. An error after some records were
// read is left to the next call: the position is already behind them.
func (t *Tail) Read(ctx context.Context, limit int64) (out []Record, more bool, err error) {
	files, err := t.files.List(ctx)
	if err != nil {
		return nil, false, err
	}
	if len(files) == 0 {
		return nil, false, ErrNoLogFiles
	}
	i, err := t.locate(ctx, files)
	if err != nil {
		return nil, false, err
	}
	for grew := false; limit > 0; {
		f := files[i]
		if t.scan == nil {
			if t.scan, err = NewScanner(FormatForFile(f.Name), t.opt, t.cur.Offset, t.resync); err != nil {
				return out, false, err
			}
			t.resync = false
		}
		if err := t.identify(ctx, f); err != nil {
			if grew {
				return out, true, nil
			}
			return nil, false, err
		}
		if t.cur.Offset < f.Size {
			b, err := t.files.ReadAt(ctx, f.Name, t.cur.Offset, min(maxReadChunk, limit, f.Size-t.cur.Offset))
			if err != nil {
				if grew {
					return out, true, nil
				}
				return nil, false, err
			}
			if len(b) == 0 {
				return out, false, nil // truncated just now; the next read sees it
			}
			t.cur.Offset += int64(len(b))
			limit -= int64(len(b))
			out = append(out, t.scan.Feed(b)...)
			grew, t.quiet = true, false
			continue
		}
		if i+1 < len(files) && files[i+1].Size > 0 { // rotated, and this one is read
			out = append(out, t.scan.Flush(true)...)
			t.open(files[i+1].Name)
			i++
			continue
		}
		// PostgreSQL writes a record at once, so one that did not grow between two
		// reads is complete.
		if !grew {
			if t.quiet {
				out = append(out, t.scan.Flush(false)...)
			}
			t.quiet = true
		}
		return out, false, nil
	}
	return out, true, nil
}

// Finish returns what is left when nothing more will be written.
func (t *Tail) Finish() []Record {
	if t.scan == nil {
		return nil
	}
	return t.scan.Flush(true)
}

func (t *Tail) open(name string) {
	if t.scan != nil {
		t.counts.add(t.scan.Counts)
	}
	t.scan, t.cur, t.known, t.quiet = nil, Cursor{Name: name}, true, false
}

// locate finds the current file in the list, following renames.
func (t *Tail) locate(ctx context.Context, files []LogFile) (int, error) {
	newest := len(files) - 1
	if !t.known {
		if t.started {
			t.open(files[0].Name)
			return 0, nil
		}
		t.started = true
		t.open(files[newest].Name)
		t.cur.Offset, t.resync = files[newest].Size, true
		return newest, nil
	}
	same := slices.IndexFunc(files, func(f LogFile) bool { return f.Name == t.cur.Name })
	order := make([]int, 0, len(files)+1)
	if same >= 0 {
		order = append(order, same)
	}
	for i := newest; i >= 0; i-- {
		if i != same {
			order = append(order, i)
		}
	}
	for _, i := range order {
		if files[i].Size < t.cur.HeadN || files[i].Size < t.cur.Offset {
			continue
		}
		h, n, err := t.head(ctx, files[i], t.cur.HeadN)
		if err != nil {
			return 0, err
		}
		if h == t.cur.Head && n == t.cur.HeadN && (n > 0 || i == same) {
			t.cur.Name = files[i].Name
			return i, nil
		}
	}
	// Deleted, or truncated in place: what was not read yet is gone.
	t.lost++
	next := same
	if next < 0 {
		next = newest
	}
	t.open(files[next].Name)
	return next, nil
}

// identify hashes the head of the current file, again while it is still short.
func (t *Tail) identify(ctx context.Context, f LogFile) (err error) {
	if t.cur.HeadN < headBytes && t.cur.HeadN < f.Size {
		t.cur.Head, t.cur.HeadN, err = t.head(ctx, f, headBytes)
	}
	return err
}

func (t *Tail) head(ctx context.Context, f LogFile, n int64) (string, int64, error) {
	if n = min(n, headBytes, f.Size); n == 0 {
		return "", 0, nil
	}
	b, err := t.files.ReadAt(ctx, f.Name, 0, n)
	if err != nil {
		return "", 0, err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:12]), int64(len(b)), nil
}

// Local reads log files of this machine: one file with its rotated siblings, a
// directory, or a glob pattern.
type Local struct{ Path string }

// Source is the path as configured.
func (l Local) Source() string { return l.Path }

// reRotated matches what rotation appends to a name: .1, -20260301, .2026-03-01.
// Compressed files are not followed; import them through a pipe.
var reRotated = regexp.MustCompile(`^[.-]\d[\d.-]*$`)

func (l Local) List(context.Context) ([]LogFile, error) {
	var names []string
	single := false
	st, err := os.Stat(l.Path)
	switch {
	case err == nil && st.IsDir():
		if names, err = filepath.Glob(filepath.Join(globEscape(l.Path), "*")); err != nil {
			return nil, err
		}
	case strings.ContainsAny(l.Path, "*?["):
		if names, err = filepath.Glob(l.Path); err != nil {
			return nil, err
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, err
	default:
		single = true
		all, err := filepath.Glob(globEscape(l.Path) + "*")
		if err != nil {
			return nil, err
		}
		for _, n := range all {
			if n == l.Path || reRotated.MatchString(strings.TrimPrefix(n, l.Path)) {
				names = append(names, n)
			}
		}
	}
	var out []LogFile
	for _, n := range names {
		if st, err := os.Stat(n); err == nil && st.Mode().IsRegular() {
			out = append(out, LogFile{Name: n, Size: st.Size(), Mod: st.ModTime()})
		}
	}
	if !single {
		out = oneFormat(out)
	}
	slices.SortStableFunc(out, func(a, b LogFile) int {
		if single && (a.Name == l.Path) != (b.Name == l.Path) { // the live file is the newest
			if a.Name == l.Path {
				return 1
			}
			return -1
		}
		if c := a.Mod.Compare(b.Mod); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func globEscape(s string) string {
	return regexp.MustCompile(`[*?\[\\]`).ReplaceAllString(s, `\$0`)
}

func (Local) ReadAt(_ context.Context, name string, off, length int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	b := make([]byte, length)
	n, err := f.ReadAt(b, off)
	if n > 0 || errors.Is(err, io.EOF) {
		return b[:n], nil
	}
	return nil, err
}

// oneFormat keeps one of the formats a server writes side by side (.json, .csv,
// .log): the most structured one still being written.
func oneFormat(in []LogFile) []LogFile {
	newest := map[Format]time.Time{}
	var last time.Time
	by := map[Format][]LogFile{}
	for _, f := range in {
		switch filepath.Ext(f.Name) {
		case ".json", ".csv", ".log":
		default:
			if !strings.Contains(filepath.Base(f.Name), ".log") && !strings.HasPrefix(filepath.Base(f.Name), "postgresql") ||
				slices.Contains([]string{".gz", ".xz", ".zst", ".bz2", ".lz4"}, filepath.Ext(f.Name)) {
				continue
			}
		}
		k := FormatForFile(f.Name)
		by[k] = append(by[k], f)
		if f.Mod.After(newest[k]) {
			newest[k] = f.Mod
		}
		if f.Mod.After(last) {
			last = f.Mod
		}
	}
	for _, k := range []Format{FormatJSON, FormatCSV, FormatStderr} {
		if len(by[k]) > 0 && last.Sub(newest[k]) < time.Hour {
			return by[k]
		}
	}
	return nil
}

// Server reads the log files through the monitored connection. It needs EXECUTE
// on pg_read_binary_file (see ReadGrantSQL) on top of pg_monitor.
type Server struct{ Target *conn.Target }

// Source is the same for every server: the cursor is kept per target.
func (Server) Source() string { return "server" }

func (s Server) List(ctx context.Context) ([]LogFile, error) {
	type row struct {
		On   bool      `db:"collecting"`
		Dir  string    `db:"dir"`
		Name string    `db:"name"`
		Size int64     `db:"size"`
		Mod  time.Time `db:"modification"`
	}
	var rows []row
	err := s.Target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		// Not pg_current_logfile(): before PostgreSQL 17 pg_monitor may not call it.
		r, err := tx.Query(ctx, conn.Tag(`SELECT current_setting('logging_collector')::bool AS collecting, current_setting('log_directory') AS dir,
			coalesce(name, '') AS name, coalesce(size, 0) AS size, coalesce(modification, 'epoch') AS modification FROM (SELECT 1) one LEFT JOIN pg_ls_logdir() ON true`))
		if err != nil {
			return err
		}
		rows, err = pggo.CollectStructs[row](r)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []LogFile
	for _, r := range rows {
		if !r.On {
			return nil, ErrNoCollector
		}
		if r.Name != "" {
			out = append(out, LogFile{Name: path.Join(r.Dir, r.Name), Size: r.Size, Mod: r.Mod})
		}
	}
	out = oneFormat(out)
	slices.SortFunc(out, func(a, b LogFile) int {
		if c := a.Mod.Compare(b.Mod); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (s Server) ReadAt(ctx context.Context, name string, off, length int64) (b []byte, err error) {
	err = s.Target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		return tx.QueryRow(ctx, conn.Tag(`SELECT pg_read_binary_file($1, $2, $3, true)`), name, off, length).Scan(&b)
	})
	return b, err
}
