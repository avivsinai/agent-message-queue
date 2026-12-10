//go:build linux

package adoption

import "testing"

func TestEffectiveCapabilities(t *testing.T) {
	capabilities, err := effectiveCapabilities([]byte("Name:\tamq\nCapEff:\t0000000000280000\n"))
	if err != nil || capabilities != 0x280000 {
		t.Fatalf("capabilities=%x err=%v", capabilities, err)
	}
}
