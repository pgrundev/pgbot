// Package host reads machine measurements for a database whose operator says,
// explicitly, that it runs there. PGBot never guesses that mapping, and it never
// infers host pressure from database sessions: without a mapping host data is
// unavailable, not zero.
package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// raw is one reading: counters since boot plus current values. nil = no source.
type raw struct {
	at      time.Time
	boot    string // changes when the machine restarts
	scope   string // host | vm | container
	cpus    *float64
	cpu     *cpuTime
	memTot  *float64
	memFree *float64 // available, not merely free
	swap    *float64
	disks   map[string]diskCount
	fs      []telemetry.HostFS
	missing []string // fields that could not be read, beyond the nil ones
}

// cpuTime is in seconds, summed over all CPUs.
type cpuTime struct{ total, busy, iowait float64 }

type diskCount struct{ readBytes, writeBytes, reads, writes float64 }

// Source reads one machine.
type Source struct {
	name string
	read func(ctx context.Context) (*raw, error)
	prev *raw
	ids  map[string]string // device → disk0, disk1, ...
}

// Paths are the directories whose filesystems matter. Empty = not configured.
type Paths struct{ Data, WAL string }

// Open parses a --host value: linux, cgroup=PATH, or node-exporter=URL-or-file.
func Open(spec string, p Paths) (*Source, error) {
	kind, arg, _ := strings.Cut(spec, "=")
	s := &Source{ids: map[string]string{}}
	switch {
	case kind == "linux" && arg == "":
		s.name, s.read = "linux_proc", linux{root: "/", paths: p}.read
	case kind == "cgroup" && arg != "":
		s.name, s.read = "linux_proc", linux{root: "/", cgroup: arg, paths: p}.read
	case kind == "node-exporter" && arg != "":
		s.name, s.read = "node_exporter", newExporter(arg, p).read
	default:
		return nil, fmt.Errorf("unknown host source %q (valid: linux, cgroup=PATH, node-exporter=URL or file)", spec)
	}
	return s, nil
}

// maxDisks bounds the disk series of one target.
const maxDisks = 16

// Sample returns the measurements since the previous call. The first call, and
// the first after a restart of the machine, only set the base and return nil.
func (s *Source) Sample(ctx context.Context) (*telemetry.HostSample, error) {
	cur, err := s.read(ctx)
	if errors.Is(err, fs.ErrPermission) {
		return nil, &sampler.StatusError{Status: telemetry.StatusDenied, Reason: "host counters are not readable by this user"}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &sampler.StatusError{Status: telemetry.StatusUnsupported, Reason: "the host source does not exist on this machine"}
	}
	if err != nil {
		return nil, err
	}
	prev := s.prev
	s.prev = cur
	if prev == nil || prev.boot != cur.boot {
		return nil, nil
	}
	secs := cur.at.Sub(prev.at).Seconds()
	if secs <= 0 {
		return nil, &sampler.StatusError{Status: telemetry.StatusError, Reason: "the host source returned the same reading again"}
	}
	h := &telemetry.HostSample{Source: s.name, Scope: cur.scope, Mapping: "operator_asserted", At: cur.at.UTC(), IntervalSeconds: secs,
		CPUCount: cur.cpus, MemTotalBytes: cur.memTot, MemAvailBytes: cur.memFree, SwapUsedBytes: cur.swap, Filesystems: cur.fs,
		Unavailable: append([]string{}, cur.missing...)}
	if cur.cpu != nil && prev.cpu != nil {
		// A counter that went backwards was reset; this interval says nothing.
		if total := cur.cpu.total - prev.cpu.total; total > 0 && cur.cpu.busy >= prev.cpu.busy {
			h.CPUBusyRatio = ptr(min(1, (cur.cpu.busy-prev.cpu.busy)/total))
			if cur.cpu.iowait >= 0 {
				h.CPUIOWaitRatio = ptr(min(1, max(0, cur.cpu.iowait-prev.cpu.iowait)/total)) // the kernel lets iowait go back a little
			}
		}
	}
	names := make([]string, 0, len(cur.disks))
	for d := range cur.disks {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		if s.ids[d] == "" {
			if len(s.ids) == maxDisks {
				continue
			}
			s.ids[d] = fmt.Sprintf("disk%d", len(s.ids))
		}
		a, known := prev.disks[d]
		b := cur.disks[d]
		if !known || b.readBytes < a.readBytes || b.writeBytes < a.writeBytes || b.reads < a.reads || b.writes < a.writes {
			continue // attached or reset since the last reading
		}
		h.Disks = append(h.Disks, telemetry.HostDisk{Device: s.ids[d], ReadBytesPerS: (b.readBytes - a.readBytes) / secs,
			WriteBytesPerS: (b.writeBytes - a.writeBytes) / secs, ReadsPerS: (b.reads - a.reads) / secs, WritesPerS: (b.writes - a.writes) / secs})
	}
	for name, v := range map[string]*float64{"cpu_count": h.CPUCount, "cpu_busy_ratio": h.CPUBusyRatio, "cpu_iowait_ratio": h.CPUIOWaitRatio,
		"mem_total_bytes": h.MemTotalBytes, "mem_available_bytes": h.MemAvailBytes, "swap_used_bytes": h.SwapUsedBytes} {
		if v == nil {
			h.Unavailable = append(h.Unavailable, name)
		}
	}
	if len(h.Disks) == 0 {
		h.Unavailable = append(h.Unavailable, "disks")
	}
	sort.Strings(h.Unavailable)
	return h, nil
}

func ptr(v float64) *float64 { return &v }

var (
	reVirtual   = regexp.MustCompile(`^(loop|ram|zram|dm-|md|sr|fd|nbd)`)
	rePartition = regexp.MustCompile(`^((?:nvme\d+n\d+|mmcblk\d+))p\d+$|^((?:sd|vd|xvd|hd)[a-z]+)\d+$`)
)

// wholeDisks drops partitions and stacked devices, whose traffic is already
// counted on the disk below them.
func wholeDisks(in map[string]diskCount) map[string]diskCount {
	out := map[string]diskCount{}
	for d, c := range in {
		if reVirtual.MatchString(d) {
			continue
		}
		if m := rePartition.FindStringSubmatch(d); m != nil {
			if _, ok := in[m[1]+m[2]]; ok {
				continue
			}
		}
		out[d] = c
	}
	return out
}
