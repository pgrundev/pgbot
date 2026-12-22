package sampler

import "testing"

func TestWorkerKindRepeatsNoForeignText(t *testing.T) {
	for in, want := range map[string]string{"": "", "autovacuum worker": "autovacuum worker", "sync for alice@example.com": "background worker"} {
		if got := workerKind(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
