package host

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

func near(p *float64, want float64) bool { return p != nil && math.Abs(*p-want) < 1e-6 }

// page is a node_exporter answer after secs of 4 CPUs: 1 busy, 0.5 in iowait.
func page(boot, secs, readBytes float64, extra string) string {
	return fmt.Sprintf(`# HELP node_cpu_seconds_total Seconds the CPUs spent in each mode.
node_cpu_seconds_total{cpu="0",mode="user"} %[2]v
node_cpu_seconds_total{cpu="0",mode="iowait"} %[3]v
node_cpu_seconds_total{cpu="1",mode="idle"} %[4]v
node_cpu_seconds_total{cpu="2",mode="idle"} 0
node_cpu_seconds_total{cpu="3",mode="steal"} 0
node_boot_time_seconds %[1]v
node_time_seconds %[5]f
node_memory_MemTotal_bytes 1.6e+10
node_memory_MemAvailable_bytes 4e+09
node_disk_read_bytes_total{device="nvme0n1"} %[6]v
node_disk_read_bytes_total{device="nvme0n1p1"} 99
node_disk_read_bytes_total{device="dm-0"} 99
node_filesystem_size_bytes{device="/dev/x",fstype="ext4",mountpoint="/"} 100
node_filesystem_avail_bytes{device="/dev/x",fstype="ext4",mountpoint="/"} 40
node_filesystem_size_bytes{device="/dev/y",fstype="ext4",mountpoint="/var/lib/postgresql"} 1000
node_filesystem_avail_bytes{device="/dev/y",fstype="ext4",mountpoint="/var/lib/postgresql"} 250
%[7]s`, boot, secs, secs/2, secs*2.5, 1.7e9+secs, readBytes, extra)
}

func TestExporter(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	s, err := Open("node-exporter="+srv.URL, Paths{Data: "/var/lib/postgresql/17/main", WAL: "/wal"})
	if err != nil {
		t.Fatal(err)
	}
	sample := func(b string) *telemetry.HostSample {
		t.Helper()
		body = b
		h, err := s.Sample(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	if h := sample(page(1000, 100, 1000, "")); h != nil {
		t.Error("the first reading has no rates")
	}
	h := sample(page(1000, 110, 6000, ""))
	if h.IntervalSeconds != 10 || !near(h.CPUBusyRatio, 0.25) || !near(h.CPUIOWaitRatio, 0.125) || !near(h.CPUCount, 4) {
		t.Errorf("cpu: %+v busy %v iowait %v", h, h.CPUBusyRatio, h.CPUIOWaitRatio)
	}
	if len(h.Disks) != 1 || h.Disks[0] != (telemetry.HostDisk{Device: "disk0", ReadBytesPerS: 500}) {
		t.Errorf("disks: %+v", h.Disks)
	}
	if len(h.Filesystems) != 2 || h.Filesystems[0].AvailBytes != 250 || h.Filesystems[1].AvailBytes != 40 {
		t.Errorf("filesystems: %+v", h.Filesystems)
	}
	if h.SwapUsedBytes != nil || !slices.Contains(h.Unavailable, "swap_used_bytes") {
		t.Error("swap was not reported, so it is unavailable, not zero")
	}
	// A new disk has no rate yet and an old one that was reset has none either.
	h = sample(page(1000, 120, 5, `node_disk_read_bytes_total{device="sdb"} 7`+"\n"))
	if len(h.Disks) != 0 || !slices.Contains(h.Unavailable, "disks") {
		t.Errorf("after a disk reset: %+v", h.Disks)
	}
	h = sample(page(1000, 130, 15, `node_disk_read_bytes_total{device="sdb"} 27`+"\n"))
	if len(h.Disks) != 2 || h.Disks[1] != (telemetry.HostDisk{Device: "disk1", ReadBytesPerS: 2}) {
		t.Errorf("disks: %+v", h.Disks)
	}
	if h := sample(page(5000, 5, 0, "")); h != nil {
		t.Errorf("a reboot is a new base, got %+v", h)
	}
	if h := sample(page(5000, 15, 0, "")); !near(h.CPUBusyRatio, 0.25) {
		t.Errorf("after the reboot: %+v", h)
	}
	if _, err := s.Sample(context.Background()); err == nil {
		t.Error("the same reading twice must be reported, not turned into rates")
	}
	body = "<html>login</html>"
	if _, err := s.Sample(context.Background()); err == nil {
		t.Error("a page without metrics is not an idle machine")
	}
	srv.Close()
	if _, err := s.Sample(context.Background()); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("unreachable: %v", err)
	}
}

func files(t *testing.T, root string, m map[string]string) {
	t.Helper()
	for name, body := range m {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinuxAndCgroup(t *testing.T) {
	root := t.TempDir()
	write := func(user, iowait, idle, usage, up int) {
		files(t, root, map[string]string{
			"proc/stat":                      fmt.Sprintf("cpu  %d 0 0 %d %d 0 0 0 0 0\ncpu0 1 0\ncpu1 1 0\nintr 5\n", user, idle, iowait),
			"proc/meminfo":                   "MemTotal: 1000 kB\nMemAvailable: 400 kB\nSwapTotal: 10 kB\nSwapFree: 4 kB\n",
			"proc/diskstats":                 fmt.Sprintf(" 8 0 sda %d 0 %d 0 0 0 0 0 0 0 0\n 8 1 sda1 9 0 9 0 0 0 0 0 0 0 0\n", user, user*2),
			"proc/cpuinfo":                   "flags : fpu hypervisor\n",
			"proc/uptime":                    fmt.Sprintf("%d.00 0.00\n", up),
			"proc/sys/kernel/random/boot_id": "b1\n",
			"cg/cpu.stat":                    fmt.Sprintf("usage_usec %d\n", usage),
			"cg/cpu.max":                     "50000 100000\n",
			"cg/memory.current":              "700\n", "cg/memory.max": "1000\n", "cg/memory.stat": "inactive_file 200\n",
		})
	}
	write(100, 0, 100, 0, 100)
	machine := &Source{name: "linux_proc", read: linux{root: root}.read, ids: map[string]string{}}
	group := &Source{name: "linux_proc", read: linux{root: root, cgroup: filepath.Join(root, "cg")}.read, ids: map[string]string{}}
	for _, s := range []*Source{machine, group} {
		if h, err := s.Sample(context.Background()); h != nil || err != nil {
			t.Fatal(h, err)
		}
	}
	write(150, 25, 125, 2_500_000, 110)
	h, err := machine.Sample(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.Scope != "vm" || !near(h.CPUBusyRatio, 0.5) || !near(h.CPUIOWaitRatio, 0.25) || !near(h.CPUCount, 2) || !near(h.MemAvailBytes, 400*1024) || len(h.Disks) != 1 {
		t.Errorf("machine: %+v", h)
	}
	h, err = group.Sample(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 2.5 CPU seconds in 10 s with a limit of half a CPU.
	if h.Scope != "container" || !near(h.CPUBusyRatio, 0.5) || !near(h.CPUCount, 0.5) || h.CPUIOWaitRatio != nil || !near(h.MemAvailBytes, 500) {
		t.Errorf("cgroup: %+v busy %v", h, h.CPUBusyRatio)
	}
	if _, err := (&Source{read: linux{root: filepath.Join(root, "none")}.read}).Sample(context.Background()); err == nil {
		t.Error("a machine without /proc is unsupported, not idle")
	}
}
