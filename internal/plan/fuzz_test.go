package plan

import "testing"

func FuzzCleanExpr(f *testing.F) {
	for _, s := range []string{"a -- x\nFROM t", "$$a$$ $$b$$", `"a""b" 'x`, "E'\\'' /* /* */", "$é$ 1e5 $1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if once := CleanExpr(in); CleanExpr(once) != once {
			t.Errorf("%q: %q, then %q", in, once, CleanExpr(once))
		}
	})
}
