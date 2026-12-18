package render

import (
	"strings"
	"testing"
)

func TestVersionSupportNote(t *testing.T) {
	for _, v := range []int{140020, 150015, 160011, 170011, 180006, 190000, 0} {
		if n := versionSupportNote(v); n != "" {
			t.Errorf("%d: unexpected note %q", v, n)
		}
	}
	if n := versionSupportNote(120022); !strings.Contains(n, "PostgreSQL 12 is not supported") || !strings.Contains(n, "not a healthy one") {
		t.Errorf("12: %q", n)
	}
	if n := versionSupportNote(130023); !strings.Contains(n, "PostgreSQL 13 is not supported") {
		t.Errorf("13: %q", n)
	}
	if n := versionSupportNote(200000); !strings.Contains(n, "newer than pgbot has been tested") {
		t.Errorf("20: %q", n)
	}
}
