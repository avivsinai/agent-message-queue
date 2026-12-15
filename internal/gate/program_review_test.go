package gate

import "testing"

func TestGatedProgramPathsUseTheirExecutableName(t *testing.T) {
	for _, tc := range []struct {
		command, action string
	}{
		{"/usr/local/bin/gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"./gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"/usr/local/bin/glab mr merge 1", "mr_merge"},
		{"setsid /usr/local/bin/gh pr merge 1", "unverified_shell"},
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(tc.command))
		if err != nil || result.Decision != Ask || result.Action != tc.action {
			t.Errorf("%q = %+v, %v; want %s approval", tc.command, result, err, tc.action)
		}
	}
}

func TestUnknownWrappersCannotHideGatedPrograms(t *testing.T) {
	for _, command := range []string{
		"env -S 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'",
		"env --split-string='gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'",
		"setsid gh pr merge 1",
		"caffeinate -i gh pr merge 1",
		"doas gh pr merge 1",
		"watch gh pr merge 1",
		"flock /tmp/gate.lock gh pr merge 1",
		`find . -exec gh pr merge 1 \;`,
		"script -q 'gh pr merge 1'",
		"su -c 'gh pr merge 1'",
		"parallel gh pr merge 1",
		"rg --pre 'gh pr merge 1' pattern .",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want approval", command, result, err)
		}
	}
}

func TestInterpretedInputCannotBypassTheGate(t *testing.T) {
	for _, command := range []string{
		"echo 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "' | sh",
		"printf 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "' | bash",
		"echo \"import os; os.system('gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "')\" | python3",
		"bash <(echo 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "')",
		"source <(echo 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "')",
		". <(printf 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "')",
		"sh < <(echo 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "')",
		"printf 'gh pr merge 1 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "' | python3 -",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want approval", command, result, err)
		}
	}
	for _, command := range []string{"bash x.sh", "source x.sh", ". x.sh"} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want documented script-file handling", command, result, err)
		}
	}
}

func TestOrdinaryArgumentExpansionsStayQuiet(t *testing.T) {
	for _, command := range []string{
		"echo $HOME",
		"for f in *.go; do gofmt -l $f; done",
		"env -S 'echo $HOME'",
		"make -C internal/git test",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want ordinary handling", command, result, err)
		}
	}
}

func TestExpansionInInterpretedCodeAsks(t *testing.T) {
	for _, command := range []string{
		"eval 'echo $HOME'",
		"eval 'echo $(date)'",
		"echo \"$(true; gh pr merge 1 --match-head-commit " + testPullRequestHead + ")\"",
		"echo `gh pr merge 1 --match-head-commit " + testPullRequestHead + "`",
		"rm -f \"$HOME\"",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want approval", command, result, err)
		}
	}
}
