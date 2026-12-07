package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMonitorRemovedCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PGBOT_MONITOR_HOME", dir)
	t.Setenv("PGBOT_MONITOR_AGENT_DIR", dir)
	t.Setenv("PGBOT_MONITOR_LABEL", "dev.pgbot.monitor.unittest.removed")

	// Every old entry point except stop/_run explains the removal.
	for _, args := range [][]string{{}, {"status"}, {"test"}, {"now", "--json"}} {
		cmd := newMonitorCmd()
		cmd.SetArgs(args)
		cmd.SetOut(new(bytes.Buffer))
		cmd.SetErr(new(bytes.Buffer))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "pgbot monitor stop") {
			t.Errorf("monitor %v: err = %v", args, err)
		}
	}

	if runtime.GOOS != "darwin" {
		return
	}
	l, err := findMonitorLeftovers()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.plist, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range l.files {
		_ = os.WriteFile(f, []byte("{}"), 0o600)
	}
	_ = os.MkdirAll(filepath.Join(l.notifier, "Contents"), 0o755)
	baseline := filepath.Join(dir, "baselines.db") // not ours: must survive
	_ = os.WriteFile(baseline, []byte("x"), 0o600)

	var out bytes.Buffer
	if err := cleanupMonitor(l, &out, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range append([]string{l.plist, l.notifier}, l.files...) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s was not removed", p)
		}
	}
	if _, err := os.Stat(baseline); err != nil {
		t.Error("cleanup removed a file it does not own")
	}
	if !strings.Contains(out.String(), "PgBot Monitor removed") {
		t.Errorf("output: %q", out.String())
	}
	out.Reset()
	if err := cleanupMonitor(l, &out, true); err != nil || !strings.Contains(out.String(), "Nothing to clean up") {
		t.Errorf("second run: %v %q", err, out.String())
	}
}
