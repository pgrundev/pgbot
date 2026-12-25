package outcome

import "testing"

func TestNothingThatTakesTimeIsAHundredPercentFaster(t *testing.T) {
	for change, want := range map[float64]string{-0.9958: "-99.5%", -0.99996: "-99.9%", -1: "-100%", -0.5: "-50%", 0.204: "+20%"} {
		if got := percent(change); got != want {
			t.Errorf("%v: %s, want %s", change, got, want)
		}
	}
}
