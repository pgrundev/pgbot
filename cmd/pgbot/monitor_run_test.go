package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/monitor"
	"github.com/pgrundev/pgbot/internal/push"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/spf13/pflag"
)

func TestCollectorSettings(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.toml")
	load := func(body string, args ...string) (collectorFlags, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var f collectorFlags
		fl := pflag.NewFlagSet("t", pflag.ContinueOnError)
		f.register(fl)
		if err := fl.Parse(append(args, "--settings", file)); err != nil {
			t.Fatal(err)
		}
		return f, f.loadSettings(fl)
	}
	f, err := load("mode = \"live\"\nevery = [\"activity=15s\", \"inspect=0\"]\nmax-disk = 7\nquiet = true", "--max-disk", "9")
	if err != nil {
		t.Fatal(err)
	}
	mode, c, err := f.cadence()
	if err != nil || mode != "custom" || c.Activity != 15*time.Second || c.Inspect != 0 || c.Throughput != 15*time.Second {
		t.Errorf("%s %+v %v", mode, c, err)
	}
	if f.maxDiskMB != 9 || !f.quiet {
		t.Errorf("a flag must win over the file: %+v", f)
	}
	for _, body := range []string{"nope = 1", "push-token = \"x\"", "database-url = \"x\"", "settings = \"x\"", "max-disk = \"much\"", "mode ="} {
		if _, err := load(body); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
	for _, every := range []string{"activity=0", "activity=2m", "activity=10ms", "nothing=1s", "inspect"} {
		f, _ := load("", "--every", every)
		if _, _, err := f.cadence(); err == nil {
			t.Errorf("accepted --every %s", every)
		}
	}
}

// Every combination that would silently do nothing, or do it for the wrong
// database, is refused before anything connects.
func TestCollectorRefusesUnclearOptions(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PGBOT_PUSH_TOKEN", "")
	const dsn = "postgres://u:secret-canary@127.0.0.1:1/db"
	for want, f := range map[string]collectorFlags{
		"nowhere to put":          {noHistory: true},
		"not both":                {logs: logSourceFlags{file: "x", server: true}},
		"--collector-id:":         {collectorID: "a b"},
		"does not guess":          {host: "linux"},
		"need --host":             {hostTarget: "x"},
		"set the token in either": {push: pushTo("https://example.test"), spoolMB: 1},
		"only https":              {push: pushTo("http://example.test"), spoolMB: 1},
	} {
		f.mode = "eco"
		err := runCollector(context.Background(), dsn, f)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "canary") {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestSecondCollectorIsRefused(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := collectorStateDir()
	if err != nil {
		t.Fatal(err)
	}
	const dsn = "postgres://u:p@127.0.0.1:1/db"
	key, _ := connectionKey(dsn)
	seedHistory(t, key, telemetry.Target{Fingerprint: "fp1", Database: "db"})
	unlock, err := monitor.Lock(filepath.Join(dir, "collector-fp1.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	// The database is unreachable, but the history remembers which one it is.
	if err := runCollector(context.Background(), dsn, collectorFlags{mode: "eco", quiet: true}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("got %v", err)
	}
}

func pushTo(base string) push.Config { return push.Config{Base: base, MaxAge: time.Hour} }

func seedHistory(t *testing.T, key string, target telemetry.Target) {
	t.Helper()
	h, err := history.Open("", history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	at := time.Now().Add(-time.Hour)
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: "b", CollectorID: "c", Epoch: "e", Target: target, Start: at, End: at.Add(time.Minute)}
	if err := h.Write(context.Background(), sampler.Envelope{Batch: b}); err != nil {
		t.Fatal(err)
	}
	if err := h.RememberConnection(key, target.Fingerprint); err != nil {
		t.Fatal(err)
	}
}

// The status file explains a source that was never reached: without a target
// there is no batch and no collector-*.json.
func TestStatusFileBeforeTheFirstConnection(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "status.json")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := runCollector(ctx, "postgres://u:secret-canary@127.0.0.1:1/db", collectorFlags{mode: "eco", every: []string{"activity=1s"}, quiet: true, statusFile: file, collectorID: "sup-1"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), telemetry.StatusUnreachable) || !strings.Contains(string(raw), `"collector_id": "sup-1"`) || strings.Contains(string(raw), "canary") {
		t.Errorf("%s", raw)
	}
}
