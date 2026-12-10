package board

import (
	"strings"
	"testing"
)

// PR #1971 regression: truncated AMQ history must not claim no requests exist.
func TestRequestsEmptyStateRequiresCompleteHistory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		complete bool
		want     string
		blocked  string
	}{
		{"complete", true, "No requests recorded in the last 14 days.", "Recent request history is incomplete."},
		{"partial", false, "Recent request history is incomplete.", "No requests recorded in the last 14 days."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Model{Requests: RequestView{Coverage: RequestCoverage{Complete: tc.complete}}}
			_, page := renderFaces(t, m, "requests")
			if !strings.Contains(page, tc.want) || strings.Contains(page, tc.blocked) {
				t.Fatalf("Requests empty state does not match coverage:\n%s", page)
			}
		})
	}
}
