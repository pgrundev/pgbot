package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var reBash = regexp.MustCompile("(?s)```bash\n(.*?)```")

// quickstart returns the commands of docs/quickstart.md, in order. The install
// step is marked sh instead of bash and left out.
func quickstart(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../docs/quickstart.md")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, m := range reBash.FindAllStringSubmatch(string(raw), -1) {
		b.WriteString(m[1])
	}
	return b.String()
}

// The whole page runs as written, against a real server; only the address and
// the names of the database and the role are replaced. It takes about five
// minutes, because the collector needs two periods to compare:
//
//	PGBOT_TEST_QUICKSTART=1 PGBOT_TEST_SUPERUSER_DSN=postgres://… go test ./cmd/pgbot -run Quickstart -timeout 15m
func TestIntegration_quickstart(t *testing.T) {
	super := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if super == "" || os.Getenv("PGBOT_TEST_QUICKSTART") == "" {
		t.Skip("set PGBOT_TEST_QUICKSTART=1 and PGBOT_TEST_SUPERUSER_DSN (needs bash and psql, five minutes)")
	}
	admin := super[:strings.LastIndex(super, "/")]
	addr := admin[strings.LastIndex(admin, "@")+1:]
	name := fmt.Sprintf("pgbot_quickstart_%d", time.Now().UnixNano())
	script := quickstart(t)
	for _, r := range [][2]string{
		{"postgres://postgres:secret@localhost:5432", admin},
		{"pgbot_ro:quickstart@localhost:5432/shop", name + ":quickstart@" + addr + "/" + name},
		{"--database shop", "--database " + name + " --role " + name},
		{"$ADMIN_URL/shop", "$ADMIN_URL/" + name},
		{"DATABASE shop", "DATABASE " + name},
		{"pgbot_ro", name},
	} {
		if !strings.Contains(script, r[0]) {
			t.Fatalf("the page no longer says %q", r[0])
		}
		script = strings.ReplaceAll(script, r[0], r[1])
	}
	t.Cleanup(func() { // normally the page has done it
		_ = exec.Command("psql", "-q", admin+"/postgres", "-c", "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)", "-c", "DROP ROLE IF EXISTS "+name).Run()
	})
	work := t.TempDir()
	// inspect reports what it found through its exit code; everything else must
	// succeed. The marks let the test read one command's output.
	prelude := `set -o pipefail
trap 'rc=$?; case "$BASH_COMMAND" in "pgbot inspect"*) [ $rc -le 2 ];; *) false;; esac || { echo "FAILED($rc): $BASH_COMMAND"; kill $(jobs -p) 2>/dev/null; exit 1; }' ERR
trap 'case "$BASH_COMMAND" in pgbot*) echo "=== $BASH_COMMAND";; esac' DEBUG
`
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", prelude+script)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(buildPGBot(t))+":"+os.Getenv("PATH"), "XDG_STATE_HOME="+filepath.Join(work, "state"), "NO_COLOR=1", "PAGER=cat")
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if p := os.Getenv("PGBOT_TEST_QUICKSTART_LOG"); p != "" {
		_ = os.WriteFile(p, raw, 0o600)
	}
	if err != nil || strings.Contains(out, "FAILED(") {
		t.Fatalf("%v\n%s", err, out)
	}
	section := func(command string) string {
		_, after, ok := strings.Cut(out, "=== "+command)
		if !ok {
			t.Fatalf("%q did not run", command)
		}
		body, _, _ := strings.Cut(after, "\n=== ")
		return body
	}
	for command, wants := range map[string][]string{
		"pgbot init --verify":       {"pg_monitor"},
		"pgbot history --last":      {"observed"},
		"pgbot history queries":     {"SELECT id, total FROM orders"},
		"pgbot advise --kind query": {"times slower", "from the monitor history", "structure changed", "pgbot plan diff plan_"},
		"pgbot plan diff":           {"structure changed", "Seq Scan"},
		"pgbot advise --kind index": {"public.orders (customer_id)", "CREATE INDEX CONCURRENTLY"},
		"pgbot advise show":         {"CREATE INDEX CONCURRENTLY"},
		"pgbot workbook compare":    {"winner: with-index"},
		"pgbot prompt \"$ADVICE\"":  {"CREATE INDEX CONCURRENTLY", "Rollback"},
		"pgbot verify request":      {`"target_alias": "shop"`, `"create_index"`, "nothing was started"},
	} {
		got := section(command)
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in\n%s", command, w, got)
			}
		}
	}
	if strings.Contains(section("pgbot verify request"), "quickstart@") {
		t.Error("the request holds the password")
	}
}
