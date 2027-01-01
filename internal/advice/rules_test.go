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
	for path, re := range map[string]*regexp.Regexp{
		"../analysis/*.go":    regexp.MustCompile(`"((?:index|query|vacuum)\.[a-z_]+)"`),
		"../plan/evidence.go": regexp.MustCompile(`\badd\("([a-z_]+)"`),
	} {
		files, _ := filepath.Glob(path)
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
				if strings.HasPrefix(path, "../plan") {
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
