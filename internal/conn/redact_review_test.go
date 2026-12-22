package conn

import (
	"strings"
	"testing"
)

// Literals in spellings where a quote, a tag or a cut confuses a simple reader.
func TestScrubQueryText_oddQuoting(t *testing.T) {
	for name, in := range map[string]string{
		"nested dollar quotes":        `DO $body$ BEGIN EXECUTE $$ hunter $$; END $body$`,
		"comment after a nested body": "DO $a$ BEGIN PERFORM $$ -- hunter\n $$; END $a$",
		"non-ASCII tag":               `SELECT $é$hunter$é$`,
		"non-ASCII tag, cut":          `SELECT $é$hunter`,
		"apostrophe in an identifier": `SELECT "o'brien", 'hunter'`,
		"lone quote after identifier": `SELECT "o'brien", x FROM t WHERE n = 'hunter' AND "it's" = 'hunter`,
		"continued escape string":     "SELECT E'a'\n'b\\'hunter'",
		"unicode string":              `SELECT U&'hunter\0041' UESCAPE '!'`,
		"bit and national strings":    `SELECT B'1', X'hunter', N'hunter'`,
		"unclosed identifier":         `SELECT "abc 'hunter' x`,
		"invalid UTF-8":               "SELECT '\xff\xfe hunter\xc3' , $\xff$hunter$\xff$",
		"nested comment":              `SELECT 1 /* a /* b */ hunter */ + 1`,
		"unclosed nested comment":     `SELECT 1 /* a /* b */ hunter`,
	} {
		if out := ScrubQueryText(in); strings.Contains(out, "hunter") {
			t.Errorf("%s: %q leaks into %q", name, in, out)
		}
	}
	for in, want := range map[string]string{
		`SELECT 1e5, 0x1F, 1_000, 1.5e-3 FROM t2 WHERE a1 = $1`: `SELECT ?, ?, ?, ? FROM t2 WHERE a1 = $1`,
		`SELECT "o'brien" FROM "a""b" WHERE x = 'y'`:            `SELECT "o'brien" FROM "a""b" WHERE x = '?'`,
		`SELECT a$$b FROM t`:                                    `SELECT a$$b FROM t`,
	} {
		if out := ScrubQueryText(in); out != want {
			t.Errorf("%q: got %q, want %q", in, out, want)
		}
	}
	long := strings.Repeat("SELECT 'hunter' /* hunter */ $$hunter$$; ", 50_000)
	if strings.Contains(ScrubQueryText(long), "hunter") {
		t.Error("a long statement leaks")
	}
}
