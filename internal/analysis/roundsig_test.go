package analysis

import (
	"math"
	"testing"
)

// A tiny negative difference, which arm64's fused multiply-add can leave where
// amd64 computes exactly 0, rounds to 0 and not to -0 (printed as "-0").
func TestRoundSig_neverNegativeZero(t *testing.T) {
	for _, v := range []float64{-1e-12, math.Copysign(0, -1), 1e-12} {
		if r := roundSig(v); r != 0 || math.Signbit(r) {
			t.Errorf("roundSig(%g) = %g, signbit %v", v, r, math.Signbit(r))
		}
	}
	if roundSig(-0.00006) != -0.0001 {
		t.Error("a real negative value stays negative")
	}
}
