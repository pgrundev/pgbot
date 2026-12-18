package findings

import "testing"

func TestMeanMsKeepsSubMillisecondValues(t *testing.T) {
	for in, want := range map[float64]string{0.17: "0.17", 0.004: "0.00", 3.26: "3.3", 31.4: "31"} {
		if got := meanMs(in); got != want {
			t.Errorf("meanMs(%v) = %q, want %q", in, got, want)
		}
	}
}
