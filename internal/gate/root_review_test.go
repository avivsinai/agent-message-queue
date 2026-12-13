package gate

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitBarePushDoesNotUseTrackedPushTarget(t *testing.T) {
	for _, command := range []string{
		"git push upstream",
		"git push --repo=upstream",
		"git push https://example.invalid/unowned/project.git",
	} {
		facts := actionFacts(command)
		facts.Repository.Remotes["upstream"] = "git@example.test:seat/upstream.git"
		facts.Repository.PushRemotes["upstream"] = []string{"git@example.test:seat/upstream.git"}
		facts.Repository.DefaultBranches["upstream"] = "main"
		facts.Repository.PushTarget = PushTarget{Remote: "origin", Branch: "feature"}
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want an unresolved destination approval", command, result, err)
		}
	}
}

func TestUnknownShellExpansionsAndGitGlobalsAsk(t *testing.T) {
	for _, command := range []string{
		`echo "$(true; gh pr merge 42)"`,
		"echo \"`true; gh pr merge 42`\"",
		`echo "$(git status)"`,
		`echo "$(gh pr merge)"`,
		`$TOOL --version`,
		`git --config-env remote.origin.url=EVIL push --force origin main`,
		`git --config-env=remote.origin.url=EVIL push origin feature`,
		`git -c core.pager=cat status`,
		`git --git-dir=/workspace/repo/.git status`,
		`git --git-dir /workspace/repo/.git status`,
		`git --exec-path=/workspace/bin status`,
		`git -C /workspace/other status`,
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want fail-closed parsing", command, result, err)
		}
	}
	for _, command := range []string{`git --no-pager log -1`, `git --version`, `echo '$HOME'`} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("safe literal %q = %+v, %v; want ordinary handling", command, result, err)
		}
	}
}

func TestCustomRuleToolNameMatchesBashCaseInsensitively(t *testing.T) {
	defaults := false
	policy := Policy{
		Enabled:         true,
		UseDefaultRules: &defaults,
		Rules:           []Rule{{Tool: "bash", CommandPrefix: "gh pr merge", Effect: "ask"}},
	}
	result, err := Decide(policy, actionFacts("gh pr merge 42"))
	if err != nil || result.Decision != Ask || result.Action != "custom_rule" {
		t.Fatalf("Bash rule = %+v, %v", result, err)
	}
}

func TestRelativeDeletionUsesActualWorkingDirectory(t *testing.T) {
	facts := actionFacts("")
	facts.Cwd = filepath.Join(facts.Repository.Worktree, "nested", "dir")
	directory := filepath.Clean(filepath.Join(facts.Cwd, ".."))
	facts.ResolvedDirectories = map[string]ResolvedDirectory{directory: {Logical: directory, Physical: directory}}
	for _, command := range []string{"rm ../docs", "cd .."} {
		facts.ToolInput, _ = json.Marshal(map[string]string{"command": command})
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want in-worktree handling", command, result, err)
		}
	}
	facts.ToolInput, _ = json.Marshal(map[string]string{"command": "rm ../../../outside"})
	result, err := Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "file_delete_outside_worktree") {
		t.Fatalf("relative outside deletion = %+v, %v", result, err)
	}
	facts.ResolvedDirectories = nil
	facts.ToolInput, _ = json.Marshal(map[string]string{"command": "cd .."})
	result, err = Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Ask || result.Action != "unverified_shell" {
		t.Fatalf("unresolved directory identity = %+v, %v; want fail-closed ask", result, err)
	}
	facts.ResolvedDirectories = map[string]ResolvedDirectory{directory: {Logical: directory, Physical: directory}}
	facts.Repository.ResolvedWorktree = ""
	result, err = Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Ask || result.Action != "unverified_shell" {
		t.Fatalf("missing root identity = %+v, %v; want fail-closed ask", result, err)
	}
	facts.ResolvedDirectories[facts.Cwd] = ResolvedDirectory{Logical: facts.Cwd, Physical: facts.Cwd}
	facts.ToolInput, _ = json.Marshal(map[string]string{"command": "rm docs"})
	result, err = Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Ask || result.Action != "file_delete_outside_worktree" {
		t.Fatalf("missing deletion root identity = %+v, %v; want fail-closed ask", result, err)
	}
}
