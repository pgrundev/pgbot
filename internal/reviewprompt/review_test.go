package reviewprompt

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/advice"
)

// Object names may hold any character; a brief is printed in terminals.
func TestBrief_hasNoControlCharacters(t *testing.T) {
	name := "t\x1b]0;owned\x07\u202e\u009b2J"
	s := ForAdvice(advice.Advice{ID: "adv_1", Title: "Index on " + name, Object: name, SQL: `CREATE INDEX ON "` + name + `" (a);`,
		Action: "look at " + name, Evidence: []advice.Evidence{{Name: name, Text: name}}}, Context{Database: name, QueryText: `SELECT "` + name + `"`})
	if i := strings.IndexFunc(s, func(r rune) bool { return r < ' ' && r != '\n' || r >= 0x7f && r < 0xa0 || r == 0x202e }); i >= 0 {
		t.Errorf("control character at %d: %q", i, s[max(0, i-20):i+5])
	}
}
