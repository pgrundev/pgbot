package findings

import (
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func stockNeon(provider, standbys string) *model.Context {
	return &model.Context{
		Server: model.ServerInfo{Provider: provider},
		Settings: &model.Settings{Params: map[string]string{
			"fsync": "off", "full_page_writes": "off", "ignore_checksum_failure": "on", "data_checksums": "off",
			"synchronous_commit": "on", "synchronous_standby_names": standbys,
			"autovacuum":   "off", // a real problem on any provider
			"archive_mode": "off", "wal_level": "replica",
		}},
		Archiver: &model.Archiver{},
		Limits:   &model.Limits{ConnectionsUsed: 5, ConnectionsMax: 901},
	}
}

func TestExpected_stockNeon(t *testing.T) {
	c := stockNeon("neon", "walproposer")
	fs := Compute(c)
	got := map[string]bool{}
	for _, e := range c.ProviderExpected {
		if e.Title == "" || e.Explanation == "" {
			t.Errorf("%s needs a title and a reason: %+v", e.ID, e)
		}
		got[e.ID] = true
	}
	for id := range expectedOn["neon"] {
		if has(fs, id) != nil {
			t.Errorf("%s is normal on Neon but is still a finding", id)
		}
		if !got[id] {
			t.Errorf("%s must stay visible in provider_expected", id)
		}
	}
	if has(fs, "autovacuum_off") == nil {
		t.Error("a real problem must still be reported on Neon")
	}
}

func TestExpected_otherProvidersUnchanged(t *testing.T) {
	for _, p := range []string{"", "unknown", "rds", "supabase"} {
		c := stockNeon(p, "walproposer")
		fs := Compute(c)
		for id := range expectedOn["neon"] {
			if has(fs, id) == nil {
				t.Errorf("provider %q: %s must still fire", p, id)
			}
		}
		if len(c.ProviderExpected) != 0 {
			t.Errorf("provider %q: unexpected provider_expected %+v", p, c.ProviderExpected)
		}
	}
}

func TestExpected_userStandbysOnNeon(t *testing.T) {
	if has(Compute(stockNeon("neon", "ANY 1 (s1, s2)")), "sync_rep_degraded") == nil {
		t.Error("a user-configured standby list must still be checked on Neon")
	}
}

// A typo in the table would silently leave the false alarm in place.
func TestExpected_idsExist(t *testing.T) {
	for p, ids := range expectedOn {
		for id := range ids {
			if _, ok := catalog[id]; !ok {
				t.Errorf("%s: %q is not in the catalog", p, id)
			}
		}
	}
}
