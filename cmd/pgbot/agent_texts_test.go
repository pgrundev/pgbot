package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// buildPGBot builds the real command, for tests about the whole process.
func buildPGBot(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pgbot")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

var (
	reSaidCommand = regexp.MustCompile("(?:^|[`(;|\n ])pgbot ([a-z][a-z-]*)(?: ([a-z][a-z-]*))?([^`|\n]*)")
	reSaidFlag    = regexp.MustCompile(`--[a-z][a-z-]*`)
	reSaidTool    = regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)`")
)

// What the plugin, the skill, the slash commands and the quickstart say must exist, with the flags they show.
func TestAgentTextsNameRealCommandsAndTools(t *testing.T) {
	bin := buildPGBot(t)
	tools := map[string]bool{}
	for _, tool := range pgbotTools() {
		tools[tool.Name] = true
	}
	notTools := map[string]bool{"workload_evidence": true, "planner_validated": true, "not_checked": true, "more_calls": true,
		"connection_string": true, "pg_monitor": true, "shared_preload_libraries": true, "pg_stat_statements": true, "pg_stat_user_indexes": true}
	help := func(args ...string) string {
		out, err := exec.Command(bin, append(args, "--help")...).CombinedOutput()
		if err != nil {
			return ""
		}
		return string(out)
	}
	files, _ := filepath.Glob("../../commands/*.md")
	files = append(files, "../../skills/postgres-diagnostics/SKILL.md")
	files = append(files, "../../docs/quickstart.md")
	commands := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range reSaidCommand.FindAllStringSubmatch(string(raw), -1) {
			text := help(m[1])
			if !strings.Contains(text, "pgbot "+m[1]) {
				// Prose such as "pgbot reports" is no command line.
				if strings.Contains(m[0], "`pgbot ") {
					t.Errorf("%s: no command %q", f, m[0])
				}
				continue
			}
			if m[2] != "" {
				if sub := help(m[1], m[2]); strings.Contains(sub, "pgbot "+m[1]+" "+m[2]) {
					text = sub
				}
			}
			commands++
			for _, flag := range reSaidFlag.FindAllString(m[3], -1) {
				if !strings.Contains(text, flag+" ") {
					t.Errorf("%s: pgbot %s %s has no %s", f, m[1], m[2], flag)
				}
			}
		}
		for _, m := range reSaidTool.FindAllStringSubmatch(string(raw), -1) {
			if !tools[m[1]] && !notTools[m[1]] {
				t.Errorf("%s: no MCP tool %q", f, m[1])
			}
		}
	}
	if commands < 45 {
		t.Errorf("only %d command lines were recognized", commands)
	}
	skill, _ := os.ReadFile("../../skills/postgres-diagnostics/SKILL.md")
	for _, tool := range advisorTools() {
		if !strings.Contains(string(skill), "`"+tool.Name+"`") {
			t.Errorf("the skill does not mention the %s tool", tool.Name)
		}
	}
}
