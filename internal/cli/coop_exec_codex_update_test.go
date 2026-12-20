//go:build darwin || linux

package cli

import (
	"fmt"
	"testing"
	"time"
)

// Startup-guard review found that the newer-cache test stopped at a missing
// binary. These observations reach the actual cache decision after version
// verification, including its positive release paths.
func TestCodexVersionCacheDecidesTheUpdatePrompt(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, latest, dismissed string
		installed               [3]uint64
		ruledOut                bool
	}{
		{"newer", "0.180.0", "", [3]uint64{0, 179, 0}, false},
		{"current 0.178.0", "0.178.0", "", [3]uint64{0, 178, 0}, true},
		// Review finding: a user report and PR #2785 review found that exact-version checks held valid fresh caches on Codex 0.179.0 and other newer releases.
		{"current 0.179.0", "0.179.0", "", [3]uint64{0, 179, 0}, true},
		{"dismissed", "0.180.0", "0.180.0", [3]uint64{0, 179, 0}, true},
		{"below cache rule", "0.144.0", "", [3]uint64{0, 144, 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(`{"latest_version":%q,"dismissed_version":%q,"last_checked_at":%q}`, tc.latest, tc.dismissed, now.Format(time.RFC3339)))
			if got := codexCachedVersionRulesOutPrompt(raw, tc.installed, now); got != tc.ruledOut {
				t.Fatalf("prompt ruled out = %v, want %v", got, tc.ruledOut)
			}
		})
	}
}
