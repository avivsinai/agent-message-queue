package route

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAmqrcDispatchPlan(t *testing.T) {
	cases := []struct {
		name        string
		content     string
		want        string
		wantErr     bool
		errContains string
	}{
		{
			name:    "omitted dispatch defaults to advise",
			content: `{"root":".agent-mail"}`,
			want:    DispatchPlanAdvise,
		},
		{
			name:    "empty plan defaults to advise",
			content: `{"root":".agent-mail","dispatch":{"lead":"lead","plan":""}}`,
			want:    DispatchPlanAdvise,
		},
		{
			name:    "explicit advise",
			content: `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"advise"}}`,
			want:    DispatchPlanAdvise,
		},
		{
			name:    "explicit off",
			content: `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"off"}}`,
			want:    DispatchPlanOff,
		},
		{
			name:        "follow refused with plain sentence",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"follow"}}`,
			wantErr:     true,
			errContains: `accepted values are "off" and "advise"`,
		},
		{
			name:        "non-string plan does not break routing and is refused",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":123}}`,
			wantErr:     true,
			errContains: `accepted values are "off" and "advise"`,
		},
		{
			name:        "unknown value refused",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"auto"}}`,
			wantErr:     true,
			errContains: `accepted values are "off" and "advise"`,
		},
		{
			name:        "case sensitive refusal",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"ADVISE"}}`,
			wantErr:     true,
			errContains: `accepted values are "off" and "advise"`,
		},
		{
			name:        "whitespace padded value refused",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":" advise "}}`,
			wantErr:     true,
			errContains: `accepted values are "off" and "advise"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rcPath := filepath.Join(dir, ".amqrc")
			if err := os.WriteFile(rcPath, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := (Walker{}).FindAmqrc(dir)
			if err != nil {
				t.Fatalf("FindAmqrc() should not block routing on dispatch.plan, got err = %v", err)
			}
			fromRoot, err := (Walker{}).FindAmqrcForRoot(filepath.Join(dir, ".agent-mail"))
			if err != nil {
				t.Fatalf("FindAmqrcForRoot() should not block routing on dispatch.plan, got err = %v", err)
			}
			if tc.wantErr {
				if _, planErr := got.DispatchPlan(); planErr == nil || !strings.Contains(planErr.Error(), "dispatch.plan") || !strings.Contains(planErr.Error(), tc.errContains) {
					t.Fatalf("DispatchPlan() err = %v, want dispatch.plan error containing %q", planErr, tc.errContains)
				}
				if _, rootPlanErr := fromRoot.DispatchPlan(); rootPlanErr == nil || !strings.Contains(rootPlanErr.Error(), "dispatch.plan") || !strings.Contains(rootPlanErr.Error(), tc.errContains) {
					t.Fatalf("FindAmqrcForRoot().DispatchPlan() err = %v, want dispatch.plan error containing %q", rootPlanErr, tc.errContains)
				}
				return
			}
			plan, err := got.DispatchPlan()
			if err != nil || plan != tc.want {
				t.Fatalf("DispatchPlan() = (%q, %v), want (%q, nil)", plan, err, tc.want)
			}
			rootPlan, err := fromRoot.DispatchPlan()
			if err != nil || rootPlan != tc.want {
				t.Fatalf("FindAmqrcForRoot().DispatchPlan() = (%q, %v), want (%q, nil)", rootPlan, err, tc.want)
			}
		})
	}
}
