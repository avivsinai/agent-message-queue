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
			name:        "follow refused with plain sentence until follow slice lands",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"follow"}}`,
			wantErr:     true,
			errContains: "not available until the follow slice lands",
		},
		{
			name:        "unknown value refused",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"auto"}}`,
			wantErr:     true,
			errContains: "invalid dispatch.plan",
		},
		{
			name:        "case sensitive refusal",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":"ADVISE"}}`,
			wantErr:     true,
			errContains: "invalid dispatch.plan",
		},
		{
			name:        "whitespace padded value refused",
			content:     `{"root":".agent-mail","dispatch":{"lead":"lead","plan":" advise "}}`,
			wantErr:     true,
			errContains: "invalid dispatch.plan",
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
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "dispatch.plan") || !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("FindAmqrc() err = %v, want dispatch.plan error containing %q", err, tc.errContains)
				}
				if _, rootErr := (Walker{}).FindAmqrcForRoot(filepath.Join(dir, ".agent-mail")); rootErr == nil || !strings.Contains(rootErr.Error(), "dispatch.plan") || !strings.Contains(rootErr.Error(), tc.errContains) {
					t.Fatalf("FindAmqrcForRoot() err = %v, want dispatch.plan error containing %q", rootErr, tc.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("FindAmqrc() unexpected err = %v", err)
			}
			plan, err := got.DispatchPlan()
			if err != nil || plan != tc.want {
				t.Fatalf("DispatchPlan() = (%q, %v), want (%q, nil)", plan, err, tc.want)
			}

			fromRoot, err := (Walker{}).FindAmqrcForRoot(filepath.Join(dir, ".agent-mail"))
			if err != nil {
				t.Fatalf("FindAmqrcForRoot() unexpected err = %v", err)
			}
			rootPlan, err := fromRoot.DispatchPlan()
			if err != nil || rootPlan != tc.want {
				t.Fatalf("FindAmqrcForRoot().DispatchPlan() = (%q, %v), want (%q, nil)", rootPlan, err, tc.want)
			}
		})
	}
}
