package host

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// linux reads /proc of this machine, or one cgroup of it.
type linux struct {
	root   string // "/" except in tests
	cgroup string // directory of a cgroup v2 group; "" = the whole machine
	paths  Paths
}

const (
	ticksPerSecond = 100 // USER_HZ: fixed in the kernel's ABI on every Linux platform
	sectorBytes    = 512 // likewise for /proc/diskstats
)

func (l linux) read(context.Context) (*raw, error) {
	if l.cgroup != "" {
		return l.readCgroup()
	}
	r := &raw{at: time.Now(), scope: "host", boot: l.boot()}
	stat, err := l.lines("proc/stat")
	if err != nil {
		return nil, err
	}
	cpus := 0.0
	for _, f := range stat {
		switch {
		case f[0] == "cpu" && len(f) >= 9:
			v := make([]float64, 8) // user nice system idle iowait irq softirq steal; guest is part of user
			for i := range v {
				v[i] = number(f[i+1]) / ticksPerSecond
			}
			r.cpu = &cpuTime{total: v[0] + v[1] + v[2] + v[3] + v[4] + v[5] + v[6] + v[7], busy: v[0] + v[1] + v[2] + v[5] + v[6], iowait: v[4]}
		case strings.HasPrefix(f[0], "cpu"):
			cpus++
		}
	}
	if cpus > 0 {
		r.cpus = &cpus
	}
	if info, err := os.ReadFile(filepath.Join(l.root, "proc/cpuinfo")); err == nil && strings.Contains(string(info), " hypervisor") {
		r.scope = "vm"
	}
	if mem, err := l.lines("proc/meminfo"); err == nil {
		kb := map[string]float64{}
		for _, f := range mem {
			if len(f) >= 2 {
				kb[strings.TrimSuffix(f[0], ":")] = number(f[1]) * 1024
			}
		}
		if v, ok := kb["MemTotal"]; ok {
			r.memTot = &v
		}
		if v, ok := kb["MemAvailable"]; ok {
			r.memFree = &v
		}
		if v, ok := kb["SwapTotal"]; ok {
			r.swap = ptr(v - kb["SwapFree"])
		}
	}
	if ds, err := l.lines("proc/diskstats"); err == nil {
		all := map[string]diskCount{}
		for _, f := range ds {
			if len(f) >= 10 {
				all[f[2]] = diskCount{reads: number(f[3]), readBytes: number(f[5]) * sectorBytes, writes: number(f[7]), writeBytes: number(f[9]) * sectorBytes}
			}
		}
		r.disks = wholeDisks(all)
	}
	l.filesystems(r)
	return r, nil
}

// readCgroup measures one container: its use against its own limits.
func (l linux) readCgroup() (*raw, error) {
	r := &raw{at: time.Now(), scope: "container", boot: l.boot()}
	dir := l.cgroup
	stat, err := readLines(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(dir); err == nil { // a new container under the same path starts new counters
		r.boot += "|" + st.ModTime().Format(time.RFC3339Nano)
	}
	cpus := 0.0
	if q, err := readLines(filepath.Join(dir, "cpu.max")); err == nil && len(q) > 0 && len(q[0]) == 2 && q[0][0] != "max" && number(q[0][1]) > 0 {
		cpus = number(q[0][0]) / number(q[0][1])
	} else if all, err := l.lines("proc/stat"); err == nil {
		for _, f := range all {
			if strings.HasPrefix(f[0], "cpu") && f[0] != "cpu" {
				cpus++
			}
		}
	}
	up, uerr := l.lines("proc/uptime")
	for _, f := range stat {
		if f[0] == "usage_usec" && len(f) == 2 && cpus > 0 && uerr == nil && len(up) > 0 {
			r.cpus = &cpus
			r.cpu = &cpuTime{total: number(up[0][0]) * cpus, busy: number(f[1]) / 1e6, iowait: -1} // cgroups do not account iowait
		}
	}
	if cur, err := readLines(filepath.Join(dir, "memory.current")); err == nil && len(cur) > 0 {
		used := number(cur[0][0])
		if ms, err := readLines(filepath.Join(dir, "memory.stat")); err == nil {
			for _, f := range ms {
				if f[0] == "inactive_file" && len(f) == 2 { // cache the kernel takes back first
					used -= number(f[1])
				}
			}
		}
		if lim, err := readLines(filepath.Join(dir, "memory.max")); err == nil && len(lim) > 0 && lim[0][0] != "max" {
			limit := number(lim[0][0])
			r.memTot, r.memFree = &limit, ptr(max(0, limit-used))
		}
	}
	if sw, err := readLines(filepath.Join(dir, "memory.swap.current")); err == nil && len(sw) > 0 {
		r.swap = ptr(number(sw[0][0]))
	}
	if io, err := readLines(filepath.Join(dir, "io.stat")); err == nil {
		r.disks = map[string]diskCount{}
		for _, f := range io {
			var c diskCount
			for _, kv := range f[1:] {
				k, v, _ := strings.Cut(kv, "=")
				switch k {
				case "rbytes":
					c.readBytes = number(v)
				case "wbytes":
					c.writeBytes = number(v)
				case "rios":
					c.reads = number(v)
				case "wios":
					c.writes = number(v)
				}
			}
			r.disks[f[0]] = c
		}
	}
	l.filesystems(r)
	return r, nil
}

func (l linux) boot() string {
	b, _ := os.ReadFile(filepath.Join(l.root, "proc/sys/kernel/random/boot_id"))
	return strings.TrimSpace(string(b))
}

func (l linux) filesystems(r *raw) {
	for _, d := range []struct{ name, path string }{{"data", l.paths.Data}, {"wal", l.paths.WAL}} {
		if d.path == "" {
			continue
		}
		total, avail, err := statfs(d.path)
		if err != nil {
			r.missing = append(r.missing, "filesystem_"+d.name)
			continue
		}
		r.fs = append(r.fs, telemetry.HostFS{Name: d.name, TotalBytes: total, AvailBytes: avail})
	}
}

func (l linux) lines(rel string) ([][]string, error) { return readLines(filepath.Join(l.root, rel)) }

// readLines splits a small kernel file into fields, skipping empty lines.
func readLines(path string) (out [][]string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20) // the intr line of /proc/stat is long on big machines
	for sc.Scan() {
		if w := strings.Fields(sc.Text()); len(w) > 0 {
			out = append(out, w)
		}
	}
	return out, sc.Err()
}

func number(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}
