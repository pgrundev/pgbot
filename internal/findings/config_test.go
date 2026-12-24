package findings

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func cfg(params map[string]string, provider string) *model.Context {
	return &model.Context{
		Server:   model.ServerInfo{Provider: provider},
		Settings: &model.Settings{Params: params},
	}
}

func TestConfigSanity(t *testing.T) {
	if f := has(Compute(cfg(map[string]string{"fsync": "off"}, "")), "fsync_off"); f == nil || f.Severity != model.SeverityCritical {
		t.Errorf("fsync=off must be critical, got %+v", f)
	}
	if has(Compute(cfg(map[string]string{"full_page_writes": "off"}, "")), "full_page_writes_off") == nil {
		t.Error("full_page_writes=off must fire")
	}
	if has(Compute(cfg(map[string]string{"autovacuum": "off"}, "")), "autovacuum_off") == nil {
		t.Error("autovacuum=off must fire")
	}
	// random_page_cost=4 only warns on a detected cloud provider.
	if has(Compute(cfg(map[string]string{"random_page_cost": "4"}, "")), "random_page_cost_high") != nil {
		t.Error("rpc=4 with unknown provider must NOT fire")
	}
	if has(Compute(cfg(map[string]string{"random_page_cost": "4"}, "rds")), "random_page_cost_high") == nil {
		t.Error("rpc=4 on rds must fire")
	}
	if has(Compute(cfg(map[string]string{"statement_timeout": "0"}, "")), "statement_timeout_unset") == nil {
		t.Error("statement_timeout=0 must fire (info)")
	}
}

func TestWorkMemOvercommit(t *testing.T) {
	at := func(change func(c *model.Context)) *model.Context {
		c := cfg(map[string]string{"work_mem": "64MB", "hash_mem_multiplier": "2.0", "shared_buffers": "4GB", "max_connections": "5000", "effective_cache_size": "1GB"}, "")
		c.Activity = &model.Activity{Active: 3}
		c.ActivePeak = &model.ActivePeak{Sessions: 100, ObservedSeconds: 86400, Source: model.PeakFromHistory}
		c.HostMemory = &model.HostMemory{TotalBytes: 16 << 30, Scope: "vm"}
		change(c)
		return c
	}
	// 100 × 64 MB × (1 + 2) = 18.75 GiB against 16 - 4 = 12 GiB.
	f := has(Compute(at(func(*model.Context) {})), "work_mem_overcommit")
	if f == nil {
		t.Fatal("18.8 GB of 12 GB must fire")
	}
	all := f.Title + f.Detail + strings.Join(f.Evidence, "\n")
	for _, want := range []string{"18.8 GiB", "12.0 GiB", "observed: 100 active sessions", "monitor run", "assumed:", "hash_mem_multiplier 2"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in %s", want, all)
		}
	}
	for name, c := range map[string]struct {
		change  func(c *model.Context)
		fires   bool
		missing string // part of MemoryNotChecked
	}{
		"it fits":            {func(c *model.Context) { c.ActivePeak.Sessions = 60 }, false, ""},
		"hash counts double": {func(c *model.Context) { c.ActivePeak.Sessions = 65 }, true, ""},
		"no multiplier":      {func(c *model.Context) { delete(c.Settings.Params, "hash_mem_multiplier"); c.ActivePeak.Sessions = 97 }, true, ""},
		"only this moment":   {func(c *model.Context) { c.ActivePeak = nil }, false, ""},
		"no memory":          {func(c *model.Context) { c.HostMemory = nil }, false, "memory is not known"},
		"no sessions":        {func(c *model.Context) { c.ActivePeak, c.Activity = nil, nil }, false, "sessions could not be read"},
		"sessions not visible": {func(c *model.Context) {
			c.ActivePeak, c.Activity = nil, &model.Activity{Section: model.Section{Exactness: model.ExactnessUnavailable}}
		}, false, "sessions could not be read"},
		"nobody active": {func(c *model.Context) { c.ActivePeak, c.Activity.Active = nil, 0 }, false, "no other session was active"},
		"no settings":   {func(c *model.Context) { c.Settings = nil }, false, "could not be read"},
		"some hidden": {func(c *model.Context) {
			c.ActivePeak.Sessions = 5
			c.Limits = &model.Limits{ConnectionsUnclassified: 9}
		}, false, "9 other sessions"},
		"some hidden, too much": {func(c *model.Context) { c.Limits = &model.Limits{ConnectionsUnclassified: 9} }, true, ""},
	} {
		ctx := at(c.change)
		if got := has(Compute(ctx), "work_mem_overcommit") != nil; got != c.fires {
			t.Errorf("%s: fired %v", name, got)
		}
		if got := MemoryNotChecked(ctx); (got == "") != (c.missing == "") || !strings.Contains(got, c.missing) {
			t.Errorf("%s: not checked %q", name, got)
		}
	}
}

func TestParseMemBytes(t *testing.T) {
	cases := map[string]int64{"4MB": 4 << 20, "8192kB": 8192 * 1024, "1GB": 1 << 30, "512": 512}
	for in, want := range cases {
		if got, ok := parseMemBytes(in); !ok || got != want {
			t.Errorf("parseMemBytes(%q) = %d,%v want %d", in, got, ok, want)
		}
	}
}
