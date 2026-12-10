package gate

import "testing"

func assertGateDecision(t *testing.T, command string, decision string) {
	t.Helper()
	result, err := Decide(Policy{Enabled: true}, actionFacts(command))
	if err != nil || result.Decision != decision {
		t.Errorf("%q = %+v, %v; want %s", command, result, err, decision)
	}
}

func TestQuotedExecutionPayloadsAsk(t *testing.T) {
	for _, command := range []string{
		`awk 'BEGIN{system("gh pr merge 1")}'`,
		`gawk 'BEGIN{system("gh pr merge 1")}'`,
		`awk 'BEGIN{print | "sh"}'`,
		`vim -c '!gh pr merge 1'`,
		`less +'!gh pr merge 1'`,
		`osascript -e 'do shell script "gh pr merge 1"'`,
	} {
		assertGateDecision(t, command, Ask)
	}
}

func TestExecutionAssignmentValuesAsk(t *testing.T) {
	for _, command := range []string{
		`PAGER='gh pr merge 1' git log`,
		`EDITOR='gh pr merge 1' git commit -m test`,
		`VISUAL='gh pr merge 1' git commit -m test`,
	} {
		assertGateDecision(t, command, Ask)
	}
	assertGateDecision(t, `PAGER=less git log`, Allow)
	assertGateDecision(t, `COMMIT_MESSAGE='text only' git commit -m test`, Allow)
}

func TestGitExecutionOperandsAsk(t *testing.T) {
	for _, command := range []string{
		`git rebase --exec 'gh pr merge 1'`,
		`git rebase -x 'gh pr merge 1'`,
		`git bisect run gh pr merge 1`,
		`git submodule foreach 'gh pr merge 1'`,
	} {
		assertGateDecision(t, command, Ask)
	}
	assertGateDecision(t, `git rebase --continue`, Allow)
}

func TestStreamedMakefilesAsk(t *testing.T) {
	assertGateDecision(t, `make -f <(printf 'gh pr merge 1')`, Ask)
	assertGateDecision(t, `make -f Makefile test`, Allow)
	assertGateDecision(t, `awk '{print $1}'`, Allow)
	assertGateDecision(t, `jq '.items[]'`, Allow)
	assertGateDecision(t, `go test -run TestGit`, Allow)
}
