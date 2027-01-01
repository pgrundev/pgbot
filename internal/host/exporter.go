package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// exporter reads the text format of Prometheus node_exporter from a URL or file.
type exporter struct {
	from   string
	paths  Paths
	client *http.Client
}

const maxExporterBytes = 8 << 20

func newExporter(from string, p Paths) *exporter {
	return &exporter{from: from, paths: p, client: &http.Client{Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (e *exporter) read(ctx context.Context) (*raw, error) {
	if !strings.HasPrefix(e.from, "http://") && !strings.HasPrefix(e.from, "https://") {
		f, err := os.Open(e.from)
		if err != nil {
			return nil, err
		}
		defer f.Close() //nolint:errcheck // read-only
		return e.parse(f)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.from, nil)
	if err != nil {
		return nil, errors.New("invalid node_exporter address")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, errors.New("node_exporter is not reachable") // the error would repeat the address
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("node_exporter answered HTTP %d", resp.StatusCode)
	}
	return e.parse(resp.Body)
}

var (
	reSample = regexp.MustCompile(`^(node_[a-z0-9_]+)(?:\{(.*)\})? (\S+)(?: -?\d+)?$`)
	reLabel  = regexp.MustCompile(`([a-zA-Z_]\w*)="((?:[^"\\]|\\.)*)"`)
)

func (e *exporter) parse(in io.Reader) (*raw, error) {
	r := &raw{at: time.Now(), scope: "host"}
	cpus := map[string]bool{}
	cpu := cpuTime{}
	disks := map[string]diskCount{}
	one := map[string]float64{}
	size, avail := map[string]float64{}, map[string]float64{}
	limited := &io.LimitedReader{R: in, N: maxExporterBytes}
	sc := bufio.NewScanner(limited)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		m := reSample.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		v, err := strconv.ParseFloat(m[3], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		label := map[string]string{}
		for _, l := range reLabel.FindAllStringSubmatch(m[2], -1) {
			label[l[1]] = l[2]
		}
		d := disks[label["device"]]
		switch m[1] {
		case "node_cpu_seconds_total":
			cpus[label["cpu"]] = true
			cpu.total += v
			switch label["mode"] {
			case "iowait":
				cpu.iowait += v
			case "idle", "steal":
			default:
				cpu.busy += v
			}
		case "node_disk_read_bytes_total":
			d.readBytes = v
		case "node_disk_written_bytes_total":
			d.writeBytes = v
		case "node_disk_reads_completed_total":
			d.reads = v
		case "node_disk_writes_completed_total":
			d.writes = v
		case "node_filesystem_size_bytes":
			size[label["mountpoint"]] = v
		case "node_filesystem_avail_bytes":
			avail[label["mountpoint"]] = v
		default:
			if m[2] == "" {
				one[m[1]] = v
			}
		}
		if strings.HasPrefix(m[1], "node_disk_") && label["device"] != "" {
			disks[label["device"]] = d
		}
	}
	if err := sc.Err(); err != nil {
		return nil, errors.New("node_exporter output is not readable")
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("node_exporter output is larger than %d MB", maxExporterBytes>>20)
	}
	if len(cpus) == 0 && len(one) == 0 {
		return nil, errors.New("no node_exporter metrics in the answer")
	}
	if len(cpus) > 0 {
		r.cpu, r.cpus = &cpu, ptr(float64(len(cpus)))
	}
	get := func(name string) *float64 {
		if v, ok := one[name]; ok {
			return &v
		}
		return nil
	}
	if t := get("node_time_seconds"); t != nil {
		// The reading's own time: a file may be old, and a cached page repeats.
		r.at = time.UnixMicro(int64(*t * 1e6))
	}
	if b := get("node_boot_time_seconds"); b != nil {
		r.boot = strconv.FormatFloat(math.Round(*b/10), 'f', 0, 64) // it wobbles with clock corrections
	}
	r.memTot, r.memFree = get("node_memory_MemTotal_bytes"), get("node_memory_MemAvailable_bytes")
	if t, f := get("node_memory_SwapTotal_bytes"), get("node_memory_SwapFree_bytes"); t != nil && f != nil {
		r.swap = ptr(*t - *f)
	}
	r.disks = wholeDisks(disks)
	for _, d := range []struct{ name, path string }{{"data", e.paths.Data}, {"wal", e.paths.WAL}} {
		if d.path == "" {
			continue
		}
		mount := path.Clean(d.path)
		for size[mount] == 0 && mount != "/" && mount != "." {
			mount = path.Dir(mount)
		}
		if size[mount] == 0 {
			r.missing = append(r.missing, "filesystem_"+d.name)
			continue
		}
		r.fs = append(r.fs, telemetry.HostFS{Name: d.name, TotalBytes: size[mount], AvailBytes: avail[mount]})
	}
	return r, nil
}
