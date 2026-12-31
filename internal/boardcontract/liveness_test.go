package boardcontract

import (
	"testing"
	"time"
)

func TestLivenessWindowFromConfigs(t *testing.T) {
	for _, tc := range []struct {
		name, user, project string
		want                time.Duration
	}{
		{name: "default", want: DefaultLivenessWindow},
		{name: "user", user: `{"liveness_window":"2h"}`, want: 2 * time.Hour},
		{name: "project precedence", user: `{"liveness_window":"2h"}`, project: `{"liveness_window":"3h"}`, want: 3 * time.Hour},
		{name: "refused project retains user", user: `{"liveness_window":"2h"}`, project: `{"liveness_window":"invalid"}`, want: 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LivenessWindowFromConfigs([]byte(tc.user), []byte(tc.project)); got != tc.want {
				t.Fatalf("LivenessWindowFromConfigs(%q, %q) = %v, want %v", tc.user, tc.project, got, tc.want)
			}
		})
	}
}
