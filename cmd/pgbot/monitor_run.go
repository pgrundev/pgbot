package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/pgrundev/pgbot/internal/config"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/host"
	"github.com/pgrundev/pgbot/internal/monitor"
	"github.com/pgrundev/pgbot/internal/push"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/watch"
	"github.com/pgrundev/pggo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// collectorFlags configure `pgbot monitor run`. Every flag is also a key of the
// optional settings file, so there is one definition of each.
type collectorFlags struct {
	settings        string
	mode            string
	every           []string
	history         string
	noHistory       bool
	detailRetention time.Duration
	retention       time.Duration
	maxDiskMB       int64
	ndjson          bool
	noInspect       bool
	noStore         bool
	storePath       string
	listen          string
	statusFile      string
	connectSocket   string
	collectorID     string
	quiet           bool
	config          string
	logs            logSourceFlags
	host            string
	hostTarget      string
	hostPaths       host.Paths
	push            push.Config
	spoolMB         int64
}

func (f *collectorFlags) register(fl *pflag.FlagSet) {
	fl.StringVar(&f.settings, "settings", "", "TOML file with these same options (key = flag name); flags win over the file")
	fl.StringVar(&f.mode, "mode", "eco", "sampling pace: eco (activity every 10s), balanced (5s) or live (2s)")
	fl.StringSliceVar(&f.every, "every", nil, "override one pace, e.g. activity=15s; categories: "+strings.Join(cadenceNames, ", ")+"; 0 turns one off")
	fl.StringVar(&f.history, "history", "", "history file (default ~/.local/state/pgbot/history.db)")
	fl.BoolVar(&f.noHistory, "no-history", false, "keep nothing locally (needs another output)")
	fl.DurationVar(&f.detailRetention, "detail-retention", history.DefaultLimits.Detail, "keep minute samples, sessions and blocking this long")
	fl.DurationVar(&f.retention, "retention", history.DefaultLimits.Retention, "keep hourly summaries, logs and plans this long")
	fl.Int64Var(&f.maxDiskMB, "max-disk", history.DefaultLimits.MaxBytes>>20, "history size limit in MB; the oldest data goes first")
	fl.BoolVar(&f.ndjson, "ndjson", false, "print every batch to stdout, one JSON document per line")
	fl.BoolVar(&f.noInspect, "no-inspect", false, "skip the periodic full inspection")
	fl.BoolVar(&f.noStore, "no-store", false, "don't save the periodic inspection as an inspect baseline")
	fl.StringVar(&f.storePath, "store", "", "baseline store of the periodic inspection (default as for inspect)")
	fl.StringVar(&f.listen, "listen", "", "serve /livez, /readyz and /status on this loopback address, e.g. 127.0.0.1:9187")
	fl.StringVar(&f.statusFile, "status-file", "", "also write the collector's status to this file, from the start and at every change")
	fl.StringVar(&f.collectorID, "collector-id", "", "report under this name instead of a random one, so a receiver recognizes a replacement; only one collector at a time may use it")
	fl.StringVar(&f.connectSocket, "connect-socket", "", "open every database connection through this Unix socket (a forwarder); TLS still checks the connection string's host")
	f.logs.register(fl)
	fl.StringVar(&f.logs.file, "log-file", "", "also read this server log: a file (with its rotated copies), directory or glob on this machine")
	fl.BoolVar(&f.logs.server, "server-log", false, "also read the server log through the connection (needs EXECUTE on pg_read_binary_file)")
	fl.StringVar(&f.host, "host", "", "also measure the database's machine: linux (this machine), cgroup=PATH or node-exporter=URL or file")
	fl.StringVar(&f.hostTarget, "host-target", "", "the target that runs on that machine (fingerprint shown by check-config); required with --host")
	fl.StringVar(&f.hostPaths.Data, "host-data-dir", "", "data directory on that machine, to watch its free space")
	fl.StringVar(&f.hostPaths.WAL, "host-wal-dir", "", "WAL directory on that machine, when it is a separate filesystem")
	fl.StringVar(&f.push.Base, "push", "", "also send every batch to this address (https, off by default); the token comes from $PGBOT_PUSH_TOKEN or --push-token-file")
	fl.StringVar(&f.push.TokenFile, "push-token-file", "", "file holding the push token, readable by its owner only; it may be replaced while running")
	fl.StringVar(&f.push.CAFile, "push-ca-file", "", "PEM file with an additional certificate authority for --push")
	fl.StringVar(&f.push.Dir, "spool", "", "where batches wait for --push (default ~/.local/state/pgbot/spool)")
	fl.Int64Var(&f.spoolMB, "spool-max-disk", 256, "spool size limit in MB; the oldest batches go first")
	fl.DurationVar(&f.push.MaxAge, "spool-max-age", 24*time.Hour, "discard batches that could not be sent for this long")
	fl.StringVar(&f.config, "config", "", "path to .pgbot.toml, for the limits of incidents and the periodic inspection (default: discover)")
	fl.BoolVar(&f.quiet, "quiet", false, "log only problems to stderr")
}

var cadenceNames = []string{"activity", "throughput", "statements", "relations", "inspect", "logs", "host"}

func cadenceField(c *sampler.Cadence, name string) *time.Duration {
	return map[string]*time.Duration{"activity": &c.Activity, "throughput": &c.Throughput, "statements": &c.Statements,
		"relations": &c.Relations, "inspect": &c.Inspect, "logs": &c.Logs, "host": &c.Host}[name]
}

// cadence resolves --mode and --every.
func (f *collectorFlags) cadence() (mode string, c sampler.Cadence, err error) {
	c, ok := sampler.Modes[f.mode]
	if !ok {
		return "", c, usageErrf("unknown --mode %q (valid: eco, balanced, live)", f.mode)
	}
	mode = f.mode
	for _, kv := range f.every {
		name, value, _ := strings.Cut(kv, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		field := cadenceField(&c, name)
		d, err := time.ParseDuration(value)
		switch {
		case field == nil:
			return "", c, usageErrf("--every %s: unknown category (valid: %s)", kv, strings.Join(cadenceNames, ", "))
		case err != nil:
			return "", c, usageErrf("--every %s: %v", kv, err)
		case d == 0 && name == "activity":
			return "", c, usageErrf("--every %s: activity cannot be turned off", kv)
		case d != 0 && d < time.Second:
			return "", c, usageErrf("--every %s: the shortest interval is 1s", kv)
		case name == "activity" && d > sampler.FlushEvery:
			return "", c, usageErrf("--every %s: activity must be sampled at least once a minute", kv)
		}
		*field, mode = d, "custom"
	}
	return mode, c, nil
}

// loadSettings applies the settings file to flags the command line did not set.
func (f *collectorFlags) loadSettings(fl *pflag.FlagSet) error {
	if f.settings == "" {
		return nil
	}
	raw := map[string]any{}
	if _, err := toml.DecodeFile(f.settings, &raw); err != nil {
		return usageErrf("--settings %s: %v", f.settings, err)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fg := fl.Lookup(k)
		if fg == nil || k == "settings" {
			return usageErrf("--settings %s: unknown option %q", f.settings, k)
		}
		if fg.Changed {
			continue
		}
		vals, isList := raw[k].([]any)
		if !isList {
			vals = []any{raw[k]}
		}
		for _, v := range vals {
			if err := fl.Set(k, fmt.Sprint(v)); err != nil {
				return usageErrf("--settings %s: %s: %v", f.settings, k, err)
			}
		}
	}
	return nil
}

func newMonitorRunCmd() *cobra.Command {
	var f collectorFlags
	cmd := &cobra.Command{
		Use:   "run [connection-string]",
		Short: "Collect continuously in the foreground and keep local history (Linux and macOS)",
		Long: `Samples one database until stopped and keeps the result in a local history file.
Read it back with ` + "`pgbot history`" + `. It follows problems over time and
logs one line when an incident opens, gets worse or ends. It needs no account, network service, AI key or
Docker, connects read-only, and holds at most two connections (two more for a few
seconds while the periodic inspection runs).

It runs in the foreground: use systemd or a container to keep it running (see
docs/monitor-run.md). The connection string comes from the argument, $DATABASE_URL,
$PGBOT_DATABASE_URL or $PGSERVICE; prefer the environment, because arguments are
visible to other users of the machine.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := f.loadSettings(cmd.Flags()); err != nil {
				return err
			}
			return runCollector(cmd.Context(), collectorConn(args), f)
		},
	}
	f.register(cmd.Flags())
	return cmd
}

var collectorName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func collectorConn(args []string) string {
	return firstNonEmpty(argAt(args, 0), os.Getenv("DATABASE_URL"), os.Getenv("PGBOT_DATABASE_URL"), pgServiceFallback())
}

func collectorLimits() conn.Limits {
	return conn.Limits{MaxConns: sampler.PoolSize, StatementTimeout: sampler.QueryLimit}
}

func targetFingerprint(t *conn.Target) string {
	host, port := hostPort(t)
	return store.Fingerprint(host, port, t.Caps.Database, t.Caps.SystemIdentifier)
}

// connectionKey names where a connection string leads, without its password.
func connectionKey(connString string) (string, error) {
	cfg, err := pggo.ParseConfig(connString)
	if err != nil {
		return "", fmt.Errorf("connection string: %s", conn.RedactConnString(err.Error()))
	}
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s|%d|%s|%s", cfg.Host, cfg.Port, cfg.Database, cfg.User)))[:32], nil
}

func runCollector(ctx context.Context, connString string, f collectorFlags) error {
	if connString == "" {
		return usageErrf("no connection string (pass one or set $DATABASE_URL)")
	}
	mode, cadence, err := f.cadence()
	if err != nil {
		return err
	}
	if f.collectorID != "" && !collectorName.MatchString(f.collectorID) {
		return usageErrf("--collector-id: 1 to 64 letters, digits, dots, dashes or underscores")
	}
	if f.connectSocket != "" {
		if conn.SSHTunnelActive() {
			return usageErrf("use --connect-socket or --ssh-tunnel, not both")
		}
		conn.SetDialSocket(f.connectSocket)
	}
	key, err := connectionKey(connString)
	if err != nil {
		return err
	}
	if f.noHistory && !f.ndjson && f.push.Base == "" {
		return usageErrf("--no-history leaves nowhere to put the samples; add --ndjson or --push")
	}
	var logMu sync.Mutex
	logf := func(format string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintf(os.Stderr, time.Now().UTC().Format("2006-01-02T15:04:05Z ")+format+"\n", a...)
	}
	info := func(format string, a ...any) {
		if !f.quiet {
			logf(format, a...)
		}
	}

	cfg := sampler.Config{Mode: mode, Cadence: cadence, Fingerprint: targetFingerprint, Logf: logf,
		Connect: func(ctx context.Context) (*conn.Target, error) {
			return conn.ConnectLimited(ctx, connString, collectorLimits())
		}}

	if f.logs.file != "" && f.logs.server {
		return usageErrf("use --log-file or --server-log, not both")
	}

	var hist *history.Store
	if f.noHistory {
		cfg.CollectorID = sampler.NewID()
	} else {
		hist, err = history.Open(f.history, history.Limits{Detail: f.detailRetention, Retention: f.retention, MaxBytes: f.maxDiskMB << 20})
		if err != nil {
			return fmt.Errorf("history: %w", err)
		}
		defer hist.Close() //nolint:errcheck // every batch is already committed
		if cfg.CollectorID, err = hist.CollectorID(); err != nil {
			return fmt.Errorf("history: %w", err)
		}
		if cfg.Known, err = hist.KnownTarget(key); err != nil {
			return fmt.Errorf("history: %w", err)
		}
		rules, err := config.Load(f.config)
		if err != nil {
			return usageErrf("%v", err)
		}
		for _, w := range rules.Warnings {
			logf("%s: %s", rules.Source, w)
		}
		w := &watch.Watcher{History: hist, Rules: rules.Incidents, Logf: logf}
		if !f.noStore && !f.noInspect {
			w.Changes = storedChanges(f.storePath)
		}
		cfg.Sinks = append(cfg.Sinks, hist, w)
	}
	if f.collectorID != "" {
		cfg.CollectorID = f.collectorID
	}
	if f.ndjson {
		cfg.Sinks = append(cfg.Sinks, ndjsonSink{})
	}
	if !f.noInspect {
		cfg.Inspect = func(ctx context.Context) (json.RawMessage, error) { return collectorInspect(ctx, connString, f) }
	}

	if f.logs.file != "" || f.logs.server {
		var saved func(target string) (string, error)
		if hist != nil {
			saved = hist.LogCursor
		}
		cfg.Logs = (&logPoller{f: f.logs, cursor: saved}).poll
	}

	var identified atomic.Pointer[telemetry.Target]
	if cfg.Host, err = f.hostSource(&identified); err != nil {
		return err
	}

	stateDir, err := collectorStateDir()
	if err != nil {
		return err
	}
	pusher, err := f.pusher(logf)
	if err != nil {
		return err
	}
	if pusher != nil {
		cfg.Sinks = append(cfg.Sinks, pusher)
	}
	tracker := sampler.NewTracker(sampler.Status{CollectorID: cfg.CollectorID, Version: version, Mode: mode})
	cfg.OnBatch, cfg.OnStatus = tracker.Batch, tracker.Category
	if f.statusFile != "" {
		if err := tracker.Copy(f.statusFile); err != nil {
			return usageErrf("--status-file: %v", err)
		}
	}
	var unlock func()
	defer func() {
		if pusher != nil {
			pusher.Close(5 * time.Second)
		}
		if unlock != nil {
			tracker.Stop()
			unlock()
		}
	}()
	// One collector per target on this machine; the kernel frees the lock if the
	// process dies.
	claim := func(t telemetry.Target) error {
		if unlock != nil {
			return nil // reconnected to the target already claimed
		}
		u, err := monitor.Lock(filepath.Join(stateDir, "collector-"+t.Fingerprint+".lock"))
		if errors.Is(err, monitor.ErrBusy) {
			return fmt.Errorf("another collector is already running for database %q (%s)", t.Database, t.Fingerprint)
		}
		if err != nil {
			return fmt.Errorf("collector lock: %w", err)
		}
		unlock = u
		if pusher != nil {
			if err := pusher.Start(t.Fingerprint); err != nil {
				return fmt.Errorf("spool: %w", err)
			}
			tracker.Push(func() any { return pusher.Status() })
		}
		tracker.File(filepath.Join(stateDir, "collector-"+t.Fingerprint+".json"), t)
		return nil
	}
	if cfg.Known != nil {
		if err := claim(*cfg.Known); err != nil {
			return err
		}
	}
	announced := false
	cfg.Identified = func(t telemetry.Target) error { // called by one goroutine only
		if err := claim(t); err != nil {
			return err
		}
		identified.Store(&t)
		if hist != nil {
			if err := hist.RememberConnection(key, t.Fingerprint); err != nil {
				return fmt.Errorf("history: %w", err)
			}
		}
		if !announced {
			announced = true
			info("collecting database %q (target %s, PostgreSQL %d, %s mode)", t.Database, t.Fingerprint, t.VersionNum/10000, mode)
			if t.Provider == string(conn.ProviderNeon) {
				logf("warning: regular polling keeps a serverless compute awake, which is billed")
			}
		}
		return nil
	}

	if f.listen != "" {
		srv, addr, err := tracker.Listen(f.listen)
		if err != nil {
			return usageErrf("--listen: %v", err)
		}
		defer srv.Close() //nolint:errcheck // the process is ending
		info("health at http://%s/readyz", addr)
	}
	s, err := sampler.New(cfg)
	if err != nil {
		return usageErrf("%v", err)
	}
	if err := s.Run(ctx); err != nil {
		if errors.Is(err, sampler.ErrTargetChanged) && hist != nil {
			// Stop once, so that nobody overlooks it, but let the next start follow
			// the address: a database created anew is a target of its own.
			if ferr := hist.ForgetConnection(key); ferr != nil {
				return fmt.Errorf("%w; history: %w", err, ferr)
			}
			return fmt.Errorf("%w; the next start will collect it as a new target, and the old history is kept", err)
		}
		return err
	}
	info("stopped; the last samples are saved")
	return nil
}

// pusher sets up --push, or returns nil when it is not wanted.
func (f *collectorFlags) pusher(logf func(string, ...any)) (*push.Pusher, error) {
	c := f.push
	if c.Base == "" {
		if c.TokenFile != "" || c.CAFile != "" || c.Dir != "" {
			return nil, usageErrf("--push-token-file, --push-ca-file and --spool need --push")
		}
		return nil, nil
	}
	c.Token, c.MaxBytes, c.Version, c.Logf = os.Getenv("PGBOT_PUSH_TOKEN"), f.spoolMB<<20, version, logf
	if c.Dir == "" {
		dir, err := collectorStateDir()
		if err != nil {
			return nil, err
		}
		c.Dir = filepath.Join(dir, "spool")
	}
	p, err := push.New(c)
	if err != nil {
		return nil, usageErrf("--push: %v", err)
	}
	return p, nil
}

// hostSource opens --host. The operator names the target the machine belongs to;
// for any other target the measurements are withheld.
func (f *collectorFlags) hostSource(identified *atomic.Pointer[telemetry.Target]) (func(context.Context) (*telemetry.HostSample, error), error) {
	if f.host == "" {
		if f.hostTarget != "" || f.hostPaths != (host.Paths{}) {
			return nil, usageErrf("--host-target and --host-*-dir need --host")
		}
		return nil, nil
	}
	if f.hostTarget == "" {
		return nil, usageErrf("--host needs --host-target: PGBot does not guess which machine a database runs on.\nRun `pgbot monitor check-config` for the target's fingerprint")
	}
	src, err := host.Open(f.host, f.hostPaths)
	if err != nil {
		return nil, usageErrf("--host: %v", err)
	}
	return func(ctx context.Context) (*telemetry.HostSample, error) {
		t := identified.Load()
		if t == nil {
			return nil, nil
		}
		if t.Fingerprint != f.hostTarget {
			return nil, &sampler.StatusError{Status: telemetry.StatusUnsupported, Reason: "--host-target names another database"}
		}
		return src.Sample(ctx)
	}, nil
}

func collectorStateDir() (string, error) {
	p, err := history.DefaultPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(p)
	return dir, os.MkdirAll(dir, 0o700)
}

// collectorInspect is one full inspection on short-lived connections of its own,
// so it never makes the activity poll wait.
func collectorInspect(ctx context.Context, connString string, f collectorFlags) (json.RawMessage, error) {
	t, err := conn.ConnectLimited(ctx, connString, collectorLimits())
	if err != nil {
		return nil, err
	}
	defer t.Close()
	// The collector samples waits all the time; the inspection need not.
	c, _, _, err := collectAndAnalyze(ctx, t, inspectFlags{masked: true, interval: time.Second, ashHz: 0, timeout: 50 * time.Second,
		profile: "full", failOn: "none", noStore: f.noStore, storePath: f.storePath, noHistory: f.noHistory, historyPath: f.history, config: f.config})
	if err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

type ndjsonSink struct{}

func (ndjsonSink) Write(_ context.Context, e sampler.Envelope) error {
	b := *e.Batch
	b.SentAt = time.Now().UTC()
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(raw, '\n'))
	return err
}
