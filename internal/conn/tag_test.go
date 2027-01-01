package conn

import (
	"strings"
	"testing"
)

func TestTagAfterFirstKeyword(t *testing.T) {
	cases := map[string]string{
		"SELECT 1": "SELECT /* pgbot:engine */ 1",
		"-- note\n  WITH x AS (SELECT 1) SELECT * FROM x": "-- note\n  WITH /* pgbot:engine */ x AS (SELECT 1) SELECT * FROM x",
		"/* c */ SELECT a FROM b":                         "/* c */ SELECT /* pgbot:engine */ a FROM b",
		"SELECT /* pgbot:collector */ 1":                  "SELECT /* pgbot:collector */ 1",
		"-- only a comment":                               "-- only a comment",
	}
	for in, want := range cases {
		if got := Tag(in); got != want {
			t.Errorf("Tag(%q) = %q, want %q", in, got, want)
		}
	}
	withFilter := "SELECT pid FROM pg_stat_activity WHERE position('/* pgbot:' IN query) = 0"
	if got := Tag(withFilter); !strings.HasPrefix(got, "SELECT "+Marker+" pid") {
		t.Errorf("a filter mentioning the marker is not a tag: %q", got)
	}
	if Tag(Tag("SELECT 1")) != Tag("SELECT 1") {
		t.Error("Tag is not idempotent")
	}
	long := Tag("SELECT " + strings.Repeat("count(*), ", 300) + "1")
	if !strings.Contains(long[:200], Marker) {
		t.Error("marker must sit within the first bytes so pg_stat_activity's 1,024-byte cut keeps it")
	}
}

func TestSelfPredicateExcludesEveryPGBot(t *testing.T) {
	p := (&Target{self: newSelfPIDs()}).selfPredicate()
	for _, want := range []string{"pid <> pg_backend_pid()", "'pgbot'", "'PGBot for Mac (collector)'", "position('/* pgbot:'"} {
		if !strings.Contains(p, want) {
			t.Errorf("self predicate %q lacks %q", p, want)
		}
	}
	tg := &Target{self: newSelfPIDs()}
	tg.self.add(77)
	if !strings.Contains(tg.selfPredicate(), "pid <> ALL(ARRAY[77]::int[])") {
		t.Errorf("own PIDs missing: %s", tg.selfPredicate())
	}
}
