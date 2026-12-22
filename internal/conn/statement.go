package conn

import (
	"regexp"
	"strings"
)

// ScrubStatement is ScrubQueryText for text that leaves the machine. Utility
// statements also hold values without quotes: role names, and settings such as
// SET application_name = billing. They are cut to what the statement does.
// Cleaning the result again changes nothing.
func ScrubStatement(sql string) string {
	s := ScrubQueryText(sql)
	if !reUtility.MatchString(s) {
		return s
	}
	parts := splitStatements(s)
	for i, p := range parts {
		parts[i] = cutUtility(p)
	}
	return strings.Join(parts, ";")
}

const (
	sqlName  = `(?:"(?:[^"]|"")*"|[^\s"(),;=.]+)`
	sqlStart = `(?is)^((?:\s|-- \?[ \t]*(?:\n|$)|-- \?|/\* \? \*/)*)`
)

var (
	// A cheap first look; most statements have none of these words.
	reUtility = regexp.MustCompile(`(?i)\b(?:set|reset|show|grant|revoke|reassign|owned|role|user|group|policy|privileges|label|owner|authorization)\b`)
	// Everything after the head can name a role.
	reRoleStatement = regexp.MustCompile(sqlStart + `(grant|revoke|reassign\s+owned|drop\s+owned|alter\s+default\s+privileges|security\s+label|comment\s+on\s+role|` +
		`(?:create|alter|drop)\s+(?:role|user\s+mapping|user|group|policy)|set\s+(?:(?:session|local)\s+)?role|set\s+(?:(?:session|local)\s+)?session\s+authorization)\b.*$`)
	reSet        = regexp.MustCompile(sqlStart + `(set\s+(?:(?:session|local)\s+)?` + sqlName + `(?:\.` + sqlName + `)?)(\s*=|\s+to\b|\s+).*$`)
	reSetPlain   = regexp.MustCompile(sqlStart + `set\s+(?:(?:session|local)\s+)?(?:transaction|constraints|session\s+characteristics)\b`)
	reDefinition = regexp.MustCompile(sqlStart + `(?:create|alter)\b`)
	reOwner      = regexp.MustCompile(`(?i)\b(owner\s+to|owner\s*=|owner|authorization)\s+` + sqlName)
	reAttached   = regexp.MustCompile(`(?is)\b(set\s+` + sqlName + `(?:\.` + sqlName + `)?)\s*(?:=|\bto\b).*$`)
	reHasConfig  = regexp.MustCompile(sqlStart + `(?:create|alter)\s+(?:or\s+replace\s+)?(?:function|procedure|routine|database|system)\b`)
)

func cutUtility(s string) string {
	switch {
	case reRoleStatement.MatchString(s):
		return reRoleStatement.ReplaceAllString(s, "$1$2 ?")
	case reSetPlain.MatchString(s):
		return s
	case reSet.MatchString(s):
		return reSet.ReplaceAllString(s, "$1$2 = ?")
	case reDefinition.MatchString(s):
		if reHasConfig.MatchString(s) {
			s = reAttached.ReplaceAllString(s, "$1 = ?")
		}
		return reOwner.ReplaceAllString(s, "$1 ?")
	}
	return s
}

// splitStatements cuts scrubbed text at semicolons outside quoted names.
func splitStatements(s string) (out []string) {
	start, quoted := 0, false
	for i := range len(s) {
		switch {
		case s[i] == '"':
			quoted = !quoted
		case s[i] == ';' && !quoted:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
