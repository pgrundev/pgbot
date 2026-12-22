package advice

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRules_areAllListed(t *testing.T) {
	used := map[string]bool{}
	for dir, re := range map[string]*regexp.Regexp{
		"../analysis": regexp.MustCompile(`"((?:index|query|vacuum)\.[a-z_]+)"`),
		"../plan":     regexp.MustCompile(`\badd\("([a-z_]+)"`),
	} {
		files, _ := filepath.Glob(dir + "/*.go")
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				id := m[1]
				if dir == "../plan" {
					id = "plan." + id
				}
				used[id] = true
			}
		}
	}
	for id := range used {
		if Rules[id] == "" {
			t.Errorf("%s is not in Rules", id)
		}
	}
	for id := range Rules {
		if !used[id] {
			t.Errorf("%s is in Rules, but no advisor gives it", id)
		}
	}
}
