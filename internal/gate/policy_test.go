package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

func actionFacts(command string) Facts {
	input, _ := json.Marshal(map[string]any{"command": command})
	return Facts{
		Session: "session-a", Harness: "claude", Cwd: "/workspace/seat", OwnerChannel: "terminal",
		ToolName: "Bash", ToolInput: input,
		Repository: Repository{
			Worktree: "/workspace/seat", CurrentBranch: "feature",
			Remotes:         map[string]string{"origin": "git@example.test:seat/project.git"},
			PushRemotes:     map[string][]string{"origin": {"git@example.test:seat/project.git"}},
			DefaultBranches: map[string]string{"origin": "main"},
			PushTarget:      PushTarget{Remote: "origin", Branch: "feature"},
			Tags:            map[string]bool{"v1.2.3": true}, TagsComplete: true,
			BranchWorktreesComplete: true,
		},
	}
}

func TestDecisionDefaults(t *testing.T) {
	for _, tc := range []struct{ name, command, action string }{
		{"merge", "gh pr merge 42", "pr_merge"},
		{"close", "gh pr close 42", "pr_close"},
		{"reopen", "gh pr reopen 42", "pr_reopen"},
		{"approve", "gh pr review 42 --approve", "pr_approve"},
		{"glab", "glab mr approve 42", "mr_approve"},
		{"write API", "gh api repos/example/project --method PATCH", "forge_write_api"},
		{"wrapped write", "env MODE=prod gh pr merge 42", "pr_merge"},
		{"release", "gh release create v1.2.3", "release_create"},
		{"force", "git push --force-with-lease origin feature", "force_push"},
		{"force refspec", "git push origin +feature:feature", "force_push"},
		{"mirror", "git push --mirror origin", "destructive_or_unverified_push"},
		{"default branch", "git push origin main", "protected_branch_push"},
		{"unknown default", "git push origin feature", "push_unverified_branch"},
		{"other remote", "git push --repo=example.invalid/other.git feature", "push_non_owned_remote"},
		{"tag flags", "git push origin feature --tags", "tag_or_release_push"},
		{"known tag", "git push origin v1.2.3", "tag_or_release_push"},
		{"incomplete tags", "git push origin feature", "push_unverified_ref"},
		{"tag refspec", "git push origin HEAD:refs/tags/v1.2.3", "tag_or_release_push"},
		{"explicit deletion", "git push origin :feature", "branch_delete_outside_worktree"},
		{"foreign file", "rm -rf /workspace/other", "file_delete_outside_worktree"},
		{"Git metadata", "rm .git/config", "file_delete_outside_worktree"},
		{"outside directory", "cd /workspace/other && rm file", "unverified_shell"},
		{"other branch", "git branch -D another", "branch_delete_outside_worktree"},
		{"inline forge script", "bash -c 'gh pr merge 42'", "pr_merge"},
		{"inline flags", "python3 -O -c 'gh pr merge 42'", "pr_merge"},
		{"command substitution", "echo $(gh pr merge 42)", "pr_merge"},
		{"quoted substitution", `echo "$(gh pr merge 42)"`, "unverified_shell"},
		{"backtick substitution", "echo `git push --force`", "unverified_shell"},
		{"newline command", "make test\ngh pr merge 42", "pr_merge"},
		{"continued merge", "gh pr \\\nmerge 42", "pr_merge"},
		{"expanded path", "rm -f \"$OUTSIDE\"", "unverified_shell"},
		{"conditional merge", "if gh pr merge 42; then echo done; fi", "pr_merge"},
		{"exec merge", "exec gh pr merge 42", "pr_merge"},
		{"separate webhook method", "curl -X POST https://slack.invalid/api/chat.postMessage", "external_message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := actionFacts(tc.command)
			switch tc.name {
			case "unknown default":
				facts.Repository.DefaultBranches = nil
			case "incomplete tags":
				facts.Repository.TagsComplete = false
			}
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, tc.action) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.action)
			}
		})
	}
}

func TestNeedsBranchWorktreesUsesParsedPushPlan(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"git push origin feature", true},
		{"git push origin +selfbr:claimed", true},
		{"git push origin +claimed", true},
		{"git push origin +HEAD:refs/heads/claimed", true},
		{"bash -ec 'git push origin feature'", true},
		{"gh pr merge 42", false},
		{"echo git push --force", false},
		{"git push origin v1.2.3", false},
		{"git push origin :feature", false},
	} {
		facts := actionFacts(tc.command)
		facts.Repository.BranchWorktreesComplete = false
		got, err := NeedsBranchWorktrees(Policy{Enabled: true}, facts)
		if err != nil || got != tc.want {
			t.Errorf("%q = %t, %v; want %t", tc.command, got, err, tc.want)
		}
	}
}

func TestPushAskNamesEveryClaimingWorktree(t *testing.T) {
	for _, command := range []string{
		"git push origin HEAD:refs/heads/claimed",
		"git push origin +selfbr:claimed",
		"git push origin +claimed",
		"git push origin +HEAD:refs/heads/claimed",
	} {
		facts := actionFacts(command)
		facts.Repository.BranchWorktrees = map[string][]string{"claimed": {"/worktrees/one", "/worktrees/two"}}
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Ask || !strings.Contains(result.Action, branchCheckedOutElsewhere) {
			t.Fatalf("%q = %+v, %v", command, result, err)
		}
		for _, want := range []string{"claimed", "/worktrees/one", "/worktrees/two"} {
			if !strings.Contains(result.Reason, want) {
				t.Errorf("reason %q omits %q", result.Reason, want)
			}
			if want != "claimed" && strings.Contains(result.Target, want) {
				t.Errorf("target %q exposes %q", result.Target, want)
			}
		}
	}
	result, err := Decide(Policy{Enabled: true}, actionFacts("git push +origin"))
	if err != nil || !strings.Contains(result.Action, "push_non_owned_remote") {
		t.Fatalf("forced remote = %+v, %v; want non-owned remote ask", result, err)
	}
}

func TestDecisionAllowsOrdinaryAndOwnedWork(t *testing.T) {
	for _, command := range []string{
		"go test ./...", "gh pr create --title test", "gh api repos/example/project",
		"git push origin feature", "git push origin feature:feature", "git push --repo=origin feature", "git push",
		"rm -rf build", "git branch -D feature",
	} {
		facts := actionFacts(command)
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want allow", command, result, err)
		}
	}
}

func TestDecisionNeedsOwnerChannelAndValidConfiguration(t *testing.T) {
	facts := actionFacts("gh pr merge 42")
	var result Result
	var err error
	for _, channel := range []string{"", "board"} {
		facts.OwnerChannel = channel
		result, err = Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Deny || result.Reason == "" {
			t.Fatalf("owner channel %q = %+v, %v; want explained denial", channel, result, err)
		}
	}
	result, err = Decide(Policy{Enabled: true, Rules: []Rule{{Tool: "Bash", Effect: Allow}}}, facts)
	if err != nil || result.Decision != Deny {
		t.Fatalf("invalid custom rule = %+v, %v; want deny", result, err)
	}
	facts.ToolInput = json.RawMessage(`{"description":"no command"}`)
	result, err = Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Deny {
		t.Fatalf("malformed Bash input = %+v, %v; want deny", result, err)
	}
}

func TestCustomRulesAndMessageWrites(t *testing.T) {
	result, _ := Decide(Policy{Enabled: true}, Facts{OwnerChannel: "buzz", ToolName: "mcp__chat__slack_send_message", ToolInput: json.RawMessage(`{"text":"hello"}`)})
	if result.Decision != Ask || result.Action != "external_message" {
		t.Fatalf("external write = %+v; want ask", result)
	}
	result, _ = Decide(Policy{Enabled: true, UseDefaultRules: boolPointer(false), Rules: []Rule{{Tool: "Bash", CommandPrefix: "custom publish", Effect: Ask}}}, actionFacts("custom publish --channel public"))
	if result.Decision != Ask || result.Action != "custom_rule" {
		t.Fatalf("custom rule = %+v; want ask", result)
	}
	result, _ = Decide(Policy{Enabled: true, UseDefaultRules: boolPointer(false)}, actionFacts("gh pr merge 42"))
	if result.Decision != Allow {
		t.Fatalf("disabled built-in rules = %+v; want allow", result)
	}
}

func TestDisabledPolicyDoesNotChangeHarnessPermissions(t *testing.T) {
	result, err := Decide(Policy{}, actionFacts("gh pr merge 42"))
	if err != nil || result.Decision != Allow {
		t.Fatalf("disabled gate = %+v, %v; want allow", result, err)
	}
}

func boolPointer(value bool) *bool { return &value }

func TestDecisionBoundsOpaqueCommands(t *testing.T) {
	command := "echo" + strings.Repeat(" $(date)", 65)
	result, err := Decide(Policy{Enabled: true}, actionFacts(command))
	if err != nil || result.Decision != Ask || result.Action != "unverified_shell" {
		t.Fatalf("unbounded opaque syntax = %+v, %v; want an owner ask", result, err)
	}
}

func TestDecisionKeepsOrdinaryCallsQuiet(t *testing.T) {
	commands := []string{
		"go test ./...", "go build ./cmd/amq", "go vet ./...", "make test",
		"git status --short", "git diff --stat", "git log --oneline -n 3",
		"git branch --show-current", "git branch new-feature", "git branch -m old new", "git show --stat HEAD", "git fetch origin",
		"git commit -m rm", "grep python3 internal/gate/policy.go", "echo gh pr merge 42",
		"echo git push --force", "python3 tools/check.py", "bash tools/check.sh",
		"node --test", "env GOFLAGS=-race go test ./...", "time go test ./...",
		"sudo -u example make test", "command -v gh", "ls > output",
		"echo /home/example", "printf '<result>'", "echo '$HOME'",
	}
	for _, command := range commands {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want normal harness permissions", command, result, err)
		}
	}
}
