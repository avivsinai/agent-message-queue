package gate

import (
	"runtime"
	"strings"
	"testing"
)

func TestDirectoryChainAllocationScalesWithInput(t *testing.T) {
	allocate := func(substitutions int, discovery bool) uint64 {
		facts := actionFacts(strings.Repeat("echo $(cd inside && rm -f ../x) ", substitutions))
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if discovery {
			_, _ = NeedsBranchWorktrees(Policy{Enabled: true}, facts)
		} else {
			_, _ = Decide(Policy{Enabled: true}, facts)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	for _, test := range []struct {
		name         string
		small, large int
		discovery    bool
	}{
		{name: "parser cache", small: 100, large: 400},
		{name: "discovery predicate", small: 1000, large: 4000, discovery: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			small := allocate(test.small, test.discovery)
			large := allocate(test.large, test.discovery)
			if small == 0 {
				t.Fatal("small classification allocated no memory")
			}
			ratio := float64(large) / float64(small)
			t.Logf("bytes at %d substitutions=%d, at %d=%d, ratio=%.2f", test.small, small, test.large, large, ratio)
			if ratio > 6 {
				t.Fatalf("allocation ratio = %.2f, want at most 6", ratio)
			}
		})
	}
}
