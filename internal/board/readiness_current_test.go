package board

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type readinessRunner struct {
	raw  []byte
	err  error
	argv []string
}

func (r *readinessRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.argv = slices.Clone(argv)
	return r.raw, r.err
}
func (r *readinessRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func TestConfirmPRHeadOpen(t *testing.T) {
	head := "1234567890123456789012345678901234567890"
	for _, tc := range []struct {
		name string
		raw  string
		err  error
		want bool
	}{
		{name: "open same head", raw: `{"state":"OPEN","headRefOid":"` + head + `"}`, want: true},
		{name: "merged", raw: `{"state":"MERGED","headRefOid":"` + head + `"}`},
		{name: "head moved", raw: `{"state":"OPEN","headRefOid":"abcdefabcdefabcdefabcdefabcdefabcdefabcd"}`},
		{name: "read failed", err: errors.New("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &readinessRunner{raw: []byte(tc.raw), err: tc.err}
			got := ConfirmPRHeadOpen(context.Background(), Env{Run: r}, "demo/project", 1965, head)
			if got != tc.want {
				t.Fatalf("ConfirmPRHeadOpen = %v, want %v", got, tc.want)
			}
			wantArgv := []string{"gh", "pr", "view", "1965", "--repo", "demo/project", "--json", "state,headRefOid"}
			if !slices.Equal(r.argv, wantArgv) {
				t.Fatalf("argv = %v", r.argv)
			}
		})
	}
}

var _ Runner = (*readinessRunner)(nil)
