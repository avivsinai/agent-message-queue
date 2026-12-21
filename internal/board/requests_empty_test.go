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
		{"complete", true, "recent (14 days) 0", "History coverage incomplete"},
		{"partial", false, "History coverage incomplete", "No requests recorded in the last 14 days."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Model{Requests: RequestView{Coverage: RequestCoverage{Complete: tc.complete}}}
			text, _ := renderFaces(t, m, "requests")
			if !strings.Contains(text, tc.want) || strings.Contains(text, tc.blocked) {
				t.Fatalf("Requests empty state does not match coverage:\n%s", text)
			}
		})
	}
}
