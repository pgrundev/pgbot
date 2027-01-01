package main

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var reConnect = regexp.MustCompile(`(?:connect|sendto|sendmsg)\(.*sa_family=(AF_\w+)(?:.*?htons\((\d+)\).*?"([^"]+)")?`)

// A default inspect, watched from outside with strace and from the server's own
// statistics: one process that leaves none behind, no connection except to the
// database, and no read of a server log. It runs as a superuser with AI keys in
// the environment, so nothing is absent only for want of a privilege or a key.
func TestIntegration_inspectFootprint(t *testing.T) {
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Skip("needs strace")
	}
	dsn, db := fixtureDB(t, 140000, `CREATE EXTENSION pg_stat_statements`)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if net.ParseIP(u.Hostname()) == nil {
		t.Skip("needs a numeric address in PGBOT_TEST_SUPERUSER_DSN, so that a name lookup would show")
	}
	bin, dir := buildPGBot(t), t.TempDir()
	trace := filepath.Join(dir, "trace")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// strace ends when the last process it follows ends, so a survivor would
	// show as a timeout.
	cmd := exec.CommandContext(ctx, strace, "-f", "-qq", "-s", "256", "-e", "signal=none",
		"-e", "trace=execve,execveat,clone,clone3,?fork,?vfork,connect,sendto,sendmsg,bind,openat", "-o", trace, bin, "inspect")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DATABASE_URL="+dsn, "XDG_STATE_HOME="+filepath.Join(dir, "state"), "OPENAI_API_KEY=x", "ANTHROPIC_API_KEY=x", "GEMINI_API_KEY=x")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); ctx.Err() != nil {
		t.Fatalf("something was still running after 90 seconds: %s", out.String())
	} else if err != nil && cmd.ProcessState.ExitCode() > 2 {
		t.Skipf("strace cannot run here: %v %s", err, out.String())
	}
	if !strings.Contains(out.String(), "Database health") {
		t.Fatalf("not a report: %s", out.String())
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	execs, toDatabase := 0, 0
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.Contains(line, "execve"):
			execs++
		case strings.Contains(line, "fork("), strings.Contains(line, "clone") && strings.Contains(line, "flags=") && !strings.Contains(line, "CLONE_THREAD"):
			t.Errorf("started a process: %s", line)
		case strings.Contains(line, " bind("):
			t.Errorf("listens: %s", line)
		case strings.Contains(line, "openat(") && (strings.Contains(line, `"/var/log`) || strings.Contains(line, `.log"`)):
			t.Errorf("opened a log: %s", line)
		}
		if m := reConnect.FindStringSubmatch(line); m != nil {
			if m[2] == u.Port() && m[3] == u.Hostname() {
				toDatabase++
			} else {
				t.Errorf("contacted something else than the database: %s", line)
			}
		}
	}
	if execs != 1 || toDatabase == 0 {
		t.Errorf("%d programs started, %d connections to the database; the trace is not complete", execs, toDatabase)
	}

	// PGBot marks its statements, and pg_stat_statements keeps the mark.
	rows, err := db.Query(ctx, `SELECT query FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid
		WHERE d.datname = current_database() AND query LIKE '%/* pgbot%' AND query NOT LIKE '%s.dbid%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	statements, reads := 0, regexp.MustCompile(`(?i)pg_read_(binary_)?file|pg_ls_logdir|pg_current_logfile|\bcopy\b`)
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			t.Fatal(err)
		}
		if statements++; reads.MatchString(q) {
			t.Errorf("reads a server log: %s", q)
		}
	}
	if rows.Err() != nil || statements < 10 {
		t.Errorf("only %d statements of the inspection were found (%v)", statements, rows.Err())
	}
	t.Logf("%d connections, all to the database; %d statements, none reads a server log", toDatabase, statements)
}
