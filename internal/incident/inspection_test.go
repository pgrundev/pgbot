package incident

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func ok() model.Section { return model.Section{Exactness: model.ExactnessScraped} }

func denied() model.Section { return model.Section{Exactness: model.ExactnessUnavailable} }

// fullInspection is an inspection that read everything and found nothing.
func fullInspection() *model.Context {
	flow := 1e6
	return &model.Context{SchemaVersion: model.SchemaVersion, Activity: &model.Activity{Section: ok()}, Locks: &model.Locks{Section: ok()}, Limits: &model.Limits{Section: ok()},
		Settings: &model.Settings{Section: ok(), Params: map[string]string{"work_mem": "4MB", "shared_buffers": "128MB"}}, Security: &model.Security{Section: ok()},
		ActivePeak: &model.ActivePeak{Sessions: 2}, HostMemory: &model.HostMemory{TotalBytes: 8 << 30}, Checksums: &model.Checksums{Section: ok()}, Replication: &model.Replication{Section: ok()}, Archiver: &model.Archiver{Section: ok(), HasArchiveCommand: true},
		Tables: &model.Tables{Section: ok()}, Sequences: &model.Sequences{Section: ok(), NarrowIdentityRead: true}, Horizon: &model.VacuumHorizon{Section: ok()},
		WAL: &model.WAL{Section: ok(), BytesPerSec: &flow}, SchemaRead: true, Findings: []model.Finding{}}
}

func critical(finding, object string) Finding {
	return Finding{ID: finding, Object: object, Severity: "critical", Title: finding + " " + object}
}

// inspect sends a batch with an inspection.
func (s *source) inspect(c *model.Context, fs []Finding, changes ...change) *Result {
	s.t.Helper()
	b := s.batch(changes...)
	var err error
	if b.Snapshot, err = json.Marshal(c); err != nil {
		s.t.Fatal(err)
	}
	return s.step(Input{Now: s.at, Batch: b, Findings: fs, FollowFindings: true})
}

func TestCriticalFindingIsFollowed(t *testing.T) {
	bad := []Finding{critical("checksum_failures", "")}
	s := play(t)
	s.inspect(fullInspection(), []Finding{{ID: "table_bloat", Severity: "warn"}, {ID: "fsync_off", Severity: "critical", Suppressed: true}})
	s.expect("neither critical nor wanted", "")
	s.inspect(fullInspection(), bad)
	s.expect("found", "opened critical_finding")
	s.times(200) // hours without an inspection
	s.inspect(fullInspection(), bad)
	s.expect("no news", "")

	partial := fullInspection()
	partial.Checksums.Section = denied()
	s.inspect(partial, nil)
	partial.Checksums = nil
	s.inspect(partial, nil)
	other := fullInspection()
	other.SchemaVersion = "2.0.0"
	s.inspect(other, nil)
	other.SchemaVersion, other.Profile = model.SchemaVersion, "schema"
	s.inspect(other, nil)
	s.send(func(b *telemetry.Batch) {
		b.Collectors = append(b.Collectors, telemetry.CollectorStatus{Name: "inspect", Status: telemetry.StatusError})
	})
	s.step(Input{Now: s.at, Batch: s.batch(), FollowFindings: true}) // a caller that forgot the snapshot
	b := s.batch()
	b.Snapshot = json.RawMessage(`{"findings":3}`)
	s.step(Input{Now: s.at, Batch: b, FollowFindings: true})
	s.expect("an inspection that failed or was partial changes nothing", "")

	s.inspect(fullInspection(), []Finding{{ID: "checksum_failures", Severity: "warn"}})
	s.expect("still there, no longer critical", "")
	s.inspect(fullInspection(), nil)
	s.expect("gone", "resolved critical_finding recovered")
	s.inspect(fullInspection(), bad)
	s.expect("again within a day", "recurred critical_finding")
	bad[0].Suppressed = true
	s.inspect(fullInspection(), bad)
	s.expect("ignored by the user", "resolved critical_finding suppressed")
}

func TestFindingInOldCallersIsEvidenceOnly(t *testing.T) {
	s := play(t)
	raw, _ := json.Marshal(fullInspection())
	for range 3 {
		b := s.batch()
		b.Snapshot = raw
		s.step(Input{Now: s.at, Batch: b, Findings: []Finding{{ID: "checksum_failures", Severity: "critical"}}})
	}
	s.expect("without follow_findings", "")
	s.inspect(fullInspection(), []Finding{critical("checksum_failures", "")})
	b := s.batch()
	b.Snapshot = raw
	s.step(Input{Now: s.at, Batch: b})
	s.expect("and its silence ends nothing", "opened critical_finding")
}

func TestFindingKeys(t *testing.T) {
	long := strings.Repeat("ä", 200)
	a, b := critical("x", "slot:"+long+"a").key(), critical("x", "slot:"+long+"b").key()
	if a == b || len(a) > maxObjectKey+2 || strings.ToValidUTF8(a, "") != a || a != critical("x", "slot:"+long+"a").key() {
		t.Errorf("%q %q", a, b)
	}
	for f, want := range map[named]string{{"fsync_off", "setting:fsync"}: "fsync_off:setting:fsync", {"x", ""}: "x", {"x", "4711"}: "x", {"x", "db:[role 3]"}: "x"} {
		if got := critical(f.id, f.object).key(); got != want {
			t.Errorf("%v: %s, want %s", f, got, want)
		}
	}
	s := play(t)
	many := critical("autovacuum_disabled_on_table", "")
	many.Objects = []string{"public.a", "public.b"}
	fs := []Finding{critical("sync_rep_degraded", ""), many, critical("prepared_xact_abandoned", ""), critical("prepared_xact_abandoned", ""), critical("fsync_off", "setting:fsync"), critical("fsync_off", "setting:other")}
	if s.inspect(fullInspection(), fs); len(s.last.Transitions) != 5 {
		t.Errorf("%+v", s.last.Transitions)
	}
	many.Objects = append(many.Objects, "public.c")
	fs[1] = many
	s.log = nil
	s.inspect(fullInspection(), fs)
	s.expect("one more table is the same problem", "")
}

type named struct{ id, object string }

func TestOneInspectionOpensALimitedNumber(t *testing.T) {
	var fs []Finding
	for i := range maxFindings + 10 {
		fs = append(fs, critical("replication_slot_inactive", fmt.Sprintf("slot:s%d", i)))
	}
	s := play(t)
	s.inspect(fullInspection(), fs)
	if n := len(s.last.Transitions); n != maxFindings || s.last.Transitions[0].Evidence["critical_findings_not_opened_yet"] != 10 {
		t.Errorf("%d opened, %v", n, s.last.Transitions[0].Evidence)
	}
	s.log = nil
	s.inspect(fullInspection(), fs)
	if len(s.log) != 10 {
		t.Errorf("the next inspection opened %d", len(s.log))
	}
}

func TestDedicatedRuleOrFinding(t *testing.T) {
	off := false
	connections := []change{gauge("pg_connections_used", 99), gauge("pg_connections_usable", 100)}
	full := []Finding{critical("connection_saturation", "")}

	s := play(t)
	s.inspect(fullInspection(), full, connections...)
	s.expect("its own rule has data", "opened connection_saturation")
	s.inspect(fullInspection(), full)
	s.expect("its incident is open", "")

	s = play(t)
	s.inspect(fullInspection(), full)
	s.expect("the rule has no data", "opened critical_finding")
	s.inspect(fullInspection(), full, connections...)
	s.expect("the rule has data again", "opened connection_saturation, resolved critical_finding covered")

	s = play(t)
	s.inspect(fullInspection(), full)
	s.rules = []Override{{Kind: Saturation, Enabled: &off}}
	s.send()
	s.expect("turned off", "opened critical_finding, resolved critical_finding rule_disabled")
	s.inspect(fullInspection(), full)
	s.inspect(fullInspection(), full, connections...)
	s.expect("and it stays off", "")

	s = play(t)
	s.rules = []Override{{Kind: CriticalFinding, Enabled: &off}}
	s.inspect(fullInspection(), []Finding{critical("fsync_off", "setting:fsync")})
	s.expect("no findings wanted", "")

	old := fullInspection()
	old.Limits.MaxXIDAge = 1_700_000_000
	s = play(t)
	s.inspect(old, []Finding{critical("txid_wraparound", "")}, gauge("pg_xid_age", 1e8))
	s.expect("another database of the server is old", "opened critical_finding")
	s = play(t)
	s.inspect(old, []Finding{critical("txid_wraparound", "")}, gauge("pg_xid_age", 1.7e9))
	s.expect("this one is", "opened freeze_risk")

	lost := fullInspection()
	lost.Replication.Slots = []model.ReplicationSlot{{Name: "a", WALStatus: "unreserved"}, {Name: "b", WALStatus: "extended"}}
	s = play(t)
	r := s.inspect(lost, []Finding{critical("replication_slot_inactive", "slot:a"), critical("replication_slot_inactive", "slot:b")},
		gauge("pg_replicas", 0), labelled("pg_slot_retained_wal", "active", "false", 1<<20))
	if len(r.Transitions) != 1 || r.Transitions[0].Key != "replication_slot_inactive:slot:a" {
		t.Errorf("a slot that loses its WAL while it keeps little: %+v", r.Transitions)
	}
}

func TestArchivingFindingAndMetricAreOneIncident(t *testing.T) {
	fail := []Finding{critical("archiving_failing", "")}
	c := fullInspection()
	c.Archiver.FailedCount = 42
	s := play(t)
	s.inspect(c, fail) // the first batch has no counter to compare with yet
	if x := s.last.Transitions; len(x) != 1 || x[0].ObservedText != "42 failed attempts" {
		t.Fatalf("%+v", x)
	}
	s.times(10, gauge("pg_archive_failures", 3))
	s.inspect(c, fail, gauge("pg_archive_failures", 0))
	s.expect("one message", "opened wal_archiving_failed")
	partial := fullInspection()
	partial.Archiver.Section = denied()
	s.inspect(partial, nil)
	s.expect("archiver not read", "")
	s.inspect(fullInspection(), nil)
	s.expect("archived since", "resolved wal_archiving_failed recovered")

	off := false
	s.rules = []Override{{Kind: ArchiveFailures, Enabled: &off}}
	s.inspect(c, fail)
	s.expect("turned off", "")

	s = play(t)
	c.Archiver.HasArchiveCommand = false
	s.inspect(c, fail, gauge("pg_archive_failures", 0))
	s.expect("no command: nothing fails any more, and nothing is archived", "opened critical_finding")
}

func TestAbsenceNeedsProof(t *testing.T) {
	for _, x := range []struct {
		finding string
		change  func(*model.Context)
	}{
		{"index_invalid", func(c *model.Context) { c.SchemaRead = false }},
		{"int4_identity_column", func(c *model.Context) { c.Sequences.NarrowIdentityRead = false }},
		{"sequence_exhaustion", func(c *model.Context) { c.Sequences.Section = denied() }},
		{"replication_slot_inactive", func(c *model.Context) { c.Replication.Unavailable = []string{"replication slots"} }},
		{"replica_lag_time", func(c *model.Context) {
			c.WAL.BytesPerSec, c.Replication.Replicas = new(float64), []model.ReplicaRow{{}}
		}},
		{"archiving_stalled", func(c *model.Context) { c.WAL.BytesPerSec = nil }},
		{"prepared_xact_abandoned", func(c *model.Context) { c.Horizon.Holders = make([]model.HorizonHolder, model.MaxHorizonHolders) }},
		{"work_mem_overcommit", func(c *model.Context) { c.HostMemory = nil }},
		{"table_exposed_without_rls", func(c *model.Context) { c.Security.Section = denied() }},
		{"a_finding_of_a_later_engine", func(*model.Context) {}},
	} {
		s := play(t)
		s.inspect(fullInspection(), []Finding{critical(x.finding, "")})
		c := fullInspection()
		x.change(c)
		s.inspect(c, nil)
		s.expect(x.finding+" without proof", "opened critical_finding")
		if s.inspect(fullInspection(), nil); x.finding != "a_finding_of_a_later_engine" {
			s.expect(x.finding+" with proof", "resolved critical_finding recovered")
		}
	}

	s := play(t)
	c := fullInspection()
	c.Replication.Section = denied()
	s.inspect(c, []Finding{critical("sync_rep_degraded", "")})
	s.expect("no standby seen, because replication could not be read", "")
}

// Every finding needs an entry, or its incident would never end.
func TestEveryFindingSaysWhatItNeeds(t *testing.T) {
	for _, finding := range findings.CatalogIDs() {
		if needs[finding] == nil {
			t.Errorf("%s: name its sections in needs", finding)
		}
	}
	for finding := range needs {
		if !findings.KnownID(finding) {
			t.Errorf("%s is no finding", finding)
		}
	}
	for finding, rule := range ownRule {
		if !findings.KnownID(finding) || play(t).rule(rule) == nil {
			t.Errorf("%s: %s", finding, rule)
		}
	}
}

func (s *source) rule(kind string) *Rule {
	for _, r := range Defaults() {
		if r.Kind == kind {
			return &r
		}
	}
	return nil
}
