package analysis

import (
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
)

func p[T any](v T) *T { return &v }

// snap is a quiet PG16 database whose statistics are 30 days old.
func snap() *model.Context {
	return &model.Context{
		SchemaVersion: model.SchemaVersion, Fingerprint: "f1",
		CollectedAt: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		Server:      model.ServerInfo{VersionNum: 160004, Database: "shop"},
		Window:      model.Window{WindowAgeSeconds: p(int64(30 * 86400))},
		Settings: &model.Settings{Params: map[string]string{
			"autovacuum": "on", "track_counts": "on", "autovacuum_naptime": "1min",
			"autovacuum_vacuum_threshold": "50", "autovacuum_vacuum_scale_factor": "0.2",
			"autovacuum_vacuum_insert_threshold": "1000", "autovacuum_vacuum_insert_scale_factor": "0.2",
			"autovacuum_analyze_threshold": "50", "autovacuum_analyze_scale_factor": "0.1",
			"autovacuum_vacuum_max_threshold": "100000000",
			"autovacuum_freeze_max_age":       "200000000", "autovacuum_multixact_freeze_max_age": "400000000",
		}},
		Tables: &model.Tables{}, Indexes: &model.Indexes{}, Queries: &model.Queries{Enabled: true},
	}
}

func table(name string, rows, dead int64) model.TableStat {
	return model.TableStat{Schema: "public", Name: name, LiveTuples: rows, DeadTuples: dead, RelTuples: p(float64(rows)),
		RelPages: p(rows / 60), TotalBytes: rows * 200, InsertsSinceVacuum: p(int64(0)), Inserts: p(rows), Deletes: p(int64(0))}
}

func TestTriggerFormulas(t *testing.T) {
	cases := []struct {
		name    string
		version int
		edit    func(*model.Context, *model.TableStat)
		check   func(Trigger) bool
	}{
		{"defaults", 160000, func(*model.Context, *model.TableStat) {},
			func(g Trigger) bool {
				return g.DeadLimit == 200_050 && g.InsertsLimit == 201_000 && g.AnalyzeLimit == 100_050
			}},
		{"never vacuumed counts as empty", 160000, func(_ *model.Context, s *model.TableStat) { s.RelTuples = p(-1.0) },
			func(g Trigger) bool { return g.DeadLimit == 50 }},
		{"table option wins", 160000, func(_ *model.Context, s *model.TableStat) {
			s.StorageOptions = map[string]string{"autovacuum_vacuum_scale_factor": "0.01", "autovacuum_vacuum_threshold": "7"}
		}, func(g Trigger) bool { return g.DeadLimit == 10_007 }},
		{"option -1 falls back to the server", 160000, func(_ *model.Context, s *model.TableStat) {
			s.StorageOptions = map[string]string{"autovacuum_vacuum_scale_factor": "-1"}
		}, func(g Trigger) bool { return g.DeadLimit == 200_050 }},
		{"insert vacuum disabled", 160000, func(_ *model.Context, s *model.TableStat) {
			s.StorageOptions = map[string]string{"autovacuum_vacuum_insert_threshold": "-1"}
		}, func(g Trigger) bool { return !g.InsertsKnown }},
		{"no insert vacuum before 13", 120000, func(*model.Context, *model.TableStat) {},
			func(g Trigger) bool { return !g.InsertsKnown }},
		{"cap applies on 18", 180000, func(_ *model.Context, s *model.TableStat) { s.RelTuples = p(1e9) },
			func(g Trigger) bool { return g.DeadLimit == 100_000_000 && g.Capped }},
		{"no cap on 17", 170000, func(_ *model.Context, s *model.TableStat) { s.RelTuples = p(1e9) },
			func(g Trigger) bool { return g.DeadLimit == 200_000_050 && !g.Capped }},
		{"cap switched off per table", 180000, func(_ *model.Context, s *model.TableStat) {
			s.RelTuples, s.StorageOptions = p(1e9), map[string]string{"autovacuum_vacuum_max_threshold": "-1"}
		}, func(g Trigger) bool { return g.DeadLimit == 200_000_050 && !g.Capped }},
		{"18 scales inserts by the unfrozen part", 180000, func(_ *model.Context, s *model.TableStat) {
			s.RelPages, s.RelAllFrozen = p(int64(1000)), p(int64(750))
		}, func(g Trigger) bool { return g.InsertsLimit == 51_000 }},
		{"freeze age takes the lower value", 160000, func(_ *model.Context, s *model.TableStat) {
			s.StorageOptions = map[string]string{"autovacuum_freeze_max_age": "900000000"}
		}, func(g Trigger) bool { return g.XIDLimit == 200_000_000 }},
		{"missing settings are named", 160000, func(c *model.Context, _ *model.TableStat) { c.Settings = nil },
			func(g Trigger) bool { return g.DeadLimit == 200_050 && len(g.Assumed) >= 6 }},
	}
	for _, tc := range cases {
		c, s := snap(), table("t", 1_000_000, 0)
		c.Server.VersionNum = tc.version
		tc.edit(c, &s)
		if g := TriggerFor(c, s); !tc.check(g) {
			t.Errorf("%s: %+v", tc.name, g)
		}
	}
}

func byRule(as []advice.Advice, rule string) *advice.Advice {
	for i := range as {
		if as[i].Rule == rule {
			return &as[i]
		}
	}
	return nil
}

func TestVacuumAdvice(t *testing.T) {
	c := snap()
	off := table("off", 100_000, 10)
	off.AutovacuumDisabled = true
	off.StorageOptions = map[string]string{"autovacuum_enabled": "false"}
	aged := table("Aged", 1000, 0) // extreme ages are synthetic: nobody burns a billion ids in a test
	aged.XIDAge = p(int64(1_700_000_000))
	routine := table("routine", 1000, 0)
	routine.XIDAge = p(int64(210_000_000)) // just past the limit: a forced vacuum is simply due
	c.Tables.Top = []model.TableStat{table("late", 1_000_000, 400_000), table("fine", 1_000_000, 100_000), off, routine}
	c.Tables.Watch = []model.TableStat{aged}

	as, _ := Vacuum(c)
	if len(as) != 3 {
		t.Fatalf("want 3 pieces of advice, got %+v", as)
	}
	if a := byRule(as, "vacuum.overdue"); a == nil || a.Object != "public.late" || a.SQL != "VACUUM (ANALYZE) public.late;" {
		t.Errorf("overdue: %+v", a)
	}
	if a := byRule(as, "vacuum.autovacuum_disabled"); a == nil || a.Object != "public.off" || !strings.Contains(a.Rollback, "autovacuum_enabled = false") {
		t.Errorf("disabled: %+v", a)
	}
	if a := byRule(as, "vacuum.freeze_overdue"); a == nil || a.Severity != model.SeverityCritical || !strings.Contains(a.SQL, `public."Aged"`) {
		t.Errorf("freeze: %+v", a)
	}

	// With an old snapshot open, more vacuuming is the wrong advice.
	c.Horizon = &model.VacuumHorizon{Holders: []model.HorizonHolder{{Source: "backend", Holder: "4242", XminAge: 5_000_000, AgeSec: 7200}}}
	as, _ = Vacuum(c)
	if byRule(as, "vacuum.overdue") != nil {
		t.Error("vacuum cannot remove rows an old snapshot still sees")
	}
	if a := byRule(as, "vacuum.horizon_blocked"); a == nil || !strings.Contains(a.Title, "session 4242") || strings.Contains(a.SQL, "terminate") {
		t.Errorf("horizon: %+v", a)
	}

	// A vacuum that is already running is not overdue.
	c.Horizon = nil
	c.Progress = &model.Progress{Operations: []model.ProgressOp{{Operation: "vacuum", Relation: "late", Phase: "scanning heap"}}}
	as, _ = Vacuum(c)
	if byRule(as, "vacuum.overdue") != nil {
		t.Error("the vacuum is running")
	}
}

func TestVacuum_tooLateTriggerNeedsChurnAndSize(t *testing.T) {
	c := snap()
	big := table("events", 50_000_000, 6_000_000)
	c.Tables.Top = []model.TableStat{big, table("small", 50_000, 6_000)}
	as, _ := Vacuum(c)
	if len(as) != 1 || as[0].Rule != "vacuum.trigger_too_late" ||
		as[0].SQL != "ALTER TABLE public.events SET (autovacuum_vacuum_scale_factor = 0.02);" ||
		as[0].Rollback != "ALTER TABLE public.events RESET (autovacuum_vacuum_scale_factor);" {
		t.Fatalf("got %+v", as)
	}
	big.StorageOptions = map[string]string{"autovacuum_vacuum_scale_factor": "0.01"}
	c.Tables.Top = []model.TableStat{big}
	if as, _ := Vacuum(c); byRule(as, "vacuum.trigger_too_late") != nil {
		t.Error("already tuned")
	}
}
