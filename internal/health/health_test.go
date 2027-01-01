package health

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func ok() model.Section { return model.Section{Exactness: model.ExactnessScraped} }
func no(why string) model.Section {
	return model.Section{Exactness: model.ExactnessUnavailable, Reason: why}
}

func full(fs ...model.Finding) *model.Context {
	return &model.Context{Server: model.ServerInfo{HasPgMonitor: true}, Health: &model.Health{Section: ok()}, Activity: &model.Activity{Section: ok()},
		Locks: &model.Locks{Section: ok()}, Limits: &model.Limits{Section: ok()}, Queries: &model.Queries{Section: ok(), Enabled: true},
		Tables: &model.Tables{Section: ok()}, Indexes: &model.Indexes{Section: ok()}, Replication: &model.Replication{Section: ok()}, Security: &model.Security{Section: ok()}, Findings: fs}
}

func finding(id, sev string, conf float64) model.Finding {
	return model.Finding{ID: id, Severity: sev, Confidence: conf}
}

func TestScore(t *testing.T) {
	crit, warn, info := model.SeverityCritical, model.SeverityWarn, model.SeverityInfo
	muted := finding("fsync_off", crit, 1)
	muted.Suppressed = true
	var many []model.Finding
	for range 40 {
		many = append(many, finding("table_bloat", warn, 1))
	}
	for name, c := range map[string]struct {
		in    []model.Finding
		score int
		state string
	}{
		"nothing found":                    {nil, 100, "healthy"},
		"the published prices":             {[]model.Finding{finding("low_cache_hit", warn, 1), finding("io_timing_off", info, 1)}, 96, "healthy"},
		"a critical is never healthy":      {[]model.Finding{finding("blocking_chains", crit, 1)}, 90, "critical"},
		"nor one nobody knows":             {[]model.Finding{finding("invented_later", crit, 1)}, 90, "critical"},
		"nor a doubtful one":               {[]model.Finding{finding("index_invalid", crit, 0.3)}, 90, "critical"},
		"suppressed costs nothing":         {[]model.Finding{muted}, 100, "healthy"},
		"tentative costs what a note does": {[]model.Finding{finding("unused_indexes", warn, 0.4)}, 99, "healthy"},
		"no confidence recorded":           {[]model.Finding{finding("unused_indexes", warn, 0)}, 97, "healthy"},
		"many warnings":                    {many[:4], 88, "good"},
		"more":                             {many[:10], 70, "needs_attention"},
		"never below zero":                 {many, 0, "critical"},
	} {
		h := Compute(full(c.in...))
		if *h.Score != c.score || h.State != c.state || h.Completeness != "complete" || h.Coverage != 1 || h.Gaps != nil {
			t.Errorf("%s: %d %s %s %v %v, want %d %s", name, *h.Score, h.State, h.Completeness, h.Coverage, h.Gaps, c.score, c.state)
		}
	}
}

func TestCategoriesAddUp(t *testing.T) {
	c := full(finding("deadlocks", model.SeverityInfo, 1), finding("blocking_chains", model.SeverityCritical, 1),
		finding("unused_indexes", model.SeverityWarn, 1), finding("fsync_off", model.SeverityCritical, 1), finding("invented_later", model.SeverityWarn, 1))
	h := Compute(c)
	lost := 0
	for _, s := range h.Categories {
		lost += 100 - *s.Score
		switch s.Category {
		case model.CategoryPerformance:
			if *s.Score != 89 || s.State != "critical" || !slices.Equal(s.IDs, []string{"blocking_chains", "deadlocks"}) {
				t.Errorf("performance: %d %s %v", *s.Score, s.State, s.IDs)
			}
		case model.CategoryCapacity:
			if *s.Score != 100 || s.State != "healthy" || s.IDs != nil {
				t.Errorf("capacity: %+v", s)
			}
		}
	}
	if !slices.Equal(h.Other, []string{"invented_later"}) || 100-*h.Score != lost+3 {
		t.Errorf("other %v, total %d, lost in categories %d", h.Other, *h.Score, lost)
	}
	// Equal evidence, equal answer, and grading does not change the evidence.
	if again := Compute(c); !reflect.DeepEqual(h, again) {
		t.Error("the second answer differs")
	}
}

func TestWhatWasNotSeen(t *testing.T) {
	get := func(h *model.HealthScore, cat string) model.CategoryScore {
		return h.Categories[slices.IndexFunc(h.Categories, func(s model.CategoryScore) bool { return s.Category == cat })]
	}
	t.Run("nothing", func(t *testing.T) {
		h := Compute(&model.Context{})
		if h.Score != nil || h.State != "unknown" || h.Completeness != "unavailable" || h.Coverage != 0 || len(h.Gaps) == 0 {
			t.Errorf("%+v", h)
		}
		raw, _ := json.Marshal(h)
		if !strings.HasPrefix(string(raw), `{"score":null,`) {
			t.Error(string(raw))
		}
		// What was found all the same is not hidden.
		if h := Compute(&model.Context{Findings: []model.Finding{finding("fsync_off", model.SeverityCritical, 1)}}); h.Score != nil || h.State != "critical" {
			t.Errorf("%+v", h)
		}
	})
	// Each part of the inspection, and the categories that are unknown without it.
	for name, x := range map[string]struct {
		hide    func(c *model.Context)
		unknown []string
		gap     string
	}{
		"indexes":          {func(c *model.Context) { c.Indexes.Section = no("denied") }, []string{"indexing"}, "indexes: denied"},
		"tables":           {func(c *model.Context) { c.Tables.Section = no("denied") }, []string{"performance", "reliability", "capacity", "indexing"}, "tables: denied"},
		"replication":      {func(c *model.Context) { c.Replication.Section = no("denied") }, []string{"reliability"}, "replication: denied"},
		"one of its views": {func(c *model.Context) { c.Replication.Unavailable = []string{"slots: denied"} }, []string{"reliability"}, "replication: slots: denied"},
		"archiving":        {func(c *model.Context) { c.Archiver = &model.Archiver{Section: no("denied")} }, []string{"reliability"}, "WAL archiving: denied"},
		"on a standby": {func(c *model.Context) {
			c.Server.InRecovery, c.Archiver = true, &model.Archiver{Section: no("not on a standby")}
		}, nil, ""},
		"collations": {func(c *model.Context) {
			c.Server.VersionNum, c.Collation = 150000, &model.Collation{Section: no("denied")}
		}, []string{"reliability"}, "collations: denied"},
		"before 15": {func(c *model.Context) {
			c.Server.VersionNum, c.Collation = 140000, &model.Collation{Section: no("needs 15")}
		}, nil, ""},
		"limits":            {func(c *model.Context) { c.Limits.Section = no("denied") }, []string{"capacity"}, "connection limits: denied"},
		"security":          {func(c *model.Context) { c.Security.Section = no("denied") }, []string{"security"}, "privileges and policies: denied"},
		"an older document": {func(c *model.Context) { c.Security = nil }, []string{"security"}, "privileges and policies: not collected"},
		"settings":          {func(c *model.Context) { c.Settings = &model.Settings{Section: no("denied")} }, []string{"performance", "reliability", "capacity", "security"}, "settings: denied"},
	} {
		t.Run(name, func(t *testing.T) {
			c := full()
			x.hide(c)
			h := Compute(c)
			var unknown []string
			for _, s := range h.Categories {
				if (s.Score == nil) != (s.State == "unknown") {
					t.Errorf("%+v", s)
				}
				if s.Score == nil {
					unknown = append(unknown, s.Category)
				}
			}
			if !slices.Equal(unknown, x.unknown) {
				t.Errorf("unknown %v, want %v", unknown, x.unknown)
			}
			if x.gap == "" {
				if h.State != "healthy" || h.Gaps != nil {
					t.Errorf("%+v", h)
				}
			} else if h.State == "healthy" || h.Completeness != "partial" || !slices.Equal(h.Gaps, []string{x.gap}) {
				t.Errorf("%+v", h)
			}
		})
	}
	t.Run("a role that sees little", func(t *testing.T) {
		c := full()
		c.Server.HasPgMonitor = false
		c.Queries.PgssHidden, c.Limits.ConnectionsUnclassified = 40, 3
		h := Compute(c)
		if h.State != "unknown" || h.Coverage != 0.5 || get(h, model.CategoryPerformance).Score != nil || len(h.Gaps) != 3 {
			t.Errorf("%+v", h)
		}
		// A problem it did see counts, without vouching for the rest of the category.
		c.Findings = []model.Finding{finding("idle_in_transaction", model.SeverityWarn, 1)}
		if s := get(Compute(c), model.CategoryPerformance); s.Score == nil || *s.Score != 97 || s.State != "unknown" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("no pg_stat_statements", func(t *testing.T) {
		c := full()
		c.Queries = &model.Queries{Section: no("pg_stat_statements is not installed")}
		if h := Compute(c); h.State != "good" || h.Coverage != 0.7 || !strings.Contains(h.Gaps[0], "not enabled") {
			t.Errorf("%+v", h)
		}
	})
	t.Run("a schema check", func(t *testing.T) {
		h := Compute(&model.Context{Profile: "schema", Indexes: &model.Indexes{Section: ok()}, Security: &model.Security{Section: ok()}, Findings: []model.Finding{finding("fk_unindexed", model.SeverityWarn, 1)}})
		if *h.Score != 97 || h.State != "unknown" || h.Completeness != "partial" || h.Coverage != 0.25 || len(h.Gaps) != 1 {
			t.Errorf("%+v", h)
		}
	})
}

func TestWeightsSumToOne(t *testing.T) {
	var sum float64
	for _, w := range weights {
		sum += w.weight
	}
	if math.Abs(sum-1) > 1e-9 {
		t.Error(sum)
	}
}

func TestOf(t *testing.T) {
	have := &model.HealthScore{State: "good"}
	if Of(&model.Context{HealthScore: have}) != have || Of(full()).State != "healthy" {
		t.Error("the document's own score wins; without one it is computed")
	}
	if Text(nil) != "not graded" || Text(Compute(full())) != "100/100" || StateText("needs_attention") != "needs attention" || StateText("") != "unknown" {
		t.Error("text")
	}
}
