package gate

import (
	"strings"
	"testing"
)

func TestDecisionInspectsShellWrappersAndInterpreterPayloads(t *testing.T) {
	// Regression: wrapper positions used to let one-way operations bypass the gate.
	for _, tc := range []struct{ command, action string }{
		{"sh -lc 'gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'", "pr_merge"},
		{"bash -ec 'git push --force origin feature'", "force_push"},
		{"(gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + ")", "pr_merge"},
		{"{ gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "; }", "pr_merge"},
		{"f(){ git push -f origin feature; }; f", "force_push"},
		{"timeout 60 gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"nice -n 5 gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"eval 'gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'", "pr_merge"},
		{"eval echo $X", "unverified_shell"},
		{"git rebase -x $C main", "unverified"},
		{`env -S "git clean -e $X"`, "unverified_shell"},
		{"$(echo gh) pr merge 42", "unverified_shell"},
		{"$GH pr merge 42", "unverified_shell"},
		{"env $GH pr merge 42", "unverified_shell"},
		{"pushd /workspace/other && git push origin feature", "unverified_shell"},
		{"GIT_DIR=/workspace/other/.git git push origin feature", "unverified"},
		{"glab release create v1.2.3", "release_create"},
		{"node -p 'gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'", "pr_merge"},
		{"node --print '[\"gh\",\"pr\",\"merge\"]'", "unverified_shell"},
		{"perl -E 'qx{gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "}'", "pr_merge"},
		{"python3 -c 'subprocess.run([\"git\",\"clean\",\"-fd\"])'", "unverified_shell"},
		{"python3 -c 'subprocess.run([\"git\",\"worktree\",\"remove\",\"--force\",\"old\"])'", "unverified_shell"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(tc.command))
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, tc.action) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.action)
			}
		})
	}
	for _, command := range []string{
		"bash tools/check.sh", "sh -c 'go test ./...'", "bash -lc 'make test'",
		"python3 -c 'print(1)'", "node script.js", "echo '$HOME'",
	} {
		t.Run("allow "+command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", result, err)
			}
		})
	}
}
