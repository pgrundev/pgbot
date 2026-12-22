package render

import (
	"regexp"
	"strings"
	"unicode"
)

var reColour = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Plain drops what a terminal would act on, or use to hide text, from names and
// messages of the inspected server. Line breaks, tabs and colours stay.
func Plain(s string) string {
	var b strings.Builder
	keep := func(s string) {
		b.WriteString(strings.Map(func(r rune) rune {
			if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				return -1
			}
			return r
		}, s))
	}
	last := 0
	for _, m := range reColour.FindAllStringIndex(s, -1) {
		keep(s[last:m[0]])
		b.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	keep(s[last:])
	return b.String()
}
