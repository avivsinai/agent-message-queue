package gate

import (
	"runtime"
	"strings"
	"testing"
)

func TestDirectoryChainAllocationScalesWithInput(t *testing.T) {
	allocate := func(substitutions int) uint64 {
		facts := actionFacts(strings.Repeat("echo $(cd inside && rm -f ../x) ", substitutions))
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _ = Decide(Policy{Enabled: true}, facts)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	small := allocate(100)
	large := allocate(400)
	if small == 0 {
		t.Fatal("small classification allocated no memory")
	}
	ratio := float64(large) / float64(small)
	t.Logf("bytes at 100 substitutions=%d, at 400=%d, ratio=%.2f", small, large, ratio)
	if ratio > 6 {
		t.Fatalf("allocation ratio = %.2f, want at most 6", ratio)
	}
}
