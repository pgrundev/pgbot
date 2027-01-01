package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/advice"
)

// A table can be named so that printing the name acts on the terminal.
func TestOneAdvice_namesCannotDriveTheTerminal(t *testing.T) {
	var b bytes.Buffer
	name := "t\x1b]0;owned\x07\x1b[2J\u009b1A\r\u202e"
	if err := OneAdvice(&b, advice.Advice{Title: name, Object: name, SQL: "DROP INDEX \"" + name + "\";", Action: name}, "", true, 100); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.ContainsAny(out, "\x07\r\u009b\u202e") || strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[2J") {
		t.Errorf("%q", out)
	}
	if in := "\x1b[1;31mred\x1b[0m\tline\n"; Plain(in) != in {
		t.Errorf("colours or lines are gone: %q", Plain(in))
	}
}
