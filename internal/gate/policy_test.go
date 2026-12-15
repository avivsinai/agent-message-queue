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
		ToolName: "Bash", ToolInput: input, Seats: SeatsAbsent,
		Repository: Repository{
			Worktree: "/workspace/seat", ResolvedWorktree: "/workspace/seat", CurrentBranch: "feature",
			Remotes:         map[string]string{"origin": "git@example.test:seat/project.git"},
			PushRemotes:     map[string][]string{"origin": {"git@example.test:seat/project.git"}},
			DefaultBranches: map[string]string{"origin": "main"},
			PushTarget:      PushTarget{Remote: "origin", Branch: "feature"},
			Tags:            map[string]bool{"v1.2.3": true}, TagsComplete: true,
			BranchWorktreesComplete: true,
		},
	}
}

const testPullRequestHead = "0123456789abcdef0123456789abcdef01234567"

func TestDecisionDefaults(t *testing.T) {
	for _, tc := range []struct{ name, command, action string }{
		{"merge", "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"close", "gh pr close 42", "pr_close"},
		{"reopen", "gh pr reopen 42", "pr_reopen"},
		{"approve", "gh pr review 42 --approve", "pr_approve"},
		{"glab", "glab mr approve 42", "mr_approve"},
		{"write API", "gh api repos/example/project --method PATCH", "forge_write_api"},
		{"wrapped write", "env MODE=prod gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"release", "gh release create v1.2.3", "release_create"},
		{"force", "git push --force-with-lease origin feature", "force_push"},
		{"force refspec", "git push origin +feature:feature", "force_push"},
		{"mirror", "git push --mirror origin", "destructive_or_unverified_push"},
		{"default branch", "git push origin main", "protected_branch_push"},
		// Review #2457: a shell-expanded destination can push the protected branch.
		{"parameter push destination", "B=main; git push origin HEAD:refs/heads/$B", "push_unverified_ref"},
		{"brace push destination", "git push origin HEAD:refs/heads/{main,x}", "push_unverified_ref"},
		{"forced brace push destination", "git push origin +HEAD:refs/heads/{claimed,x}", "force_push,push_unverified_ref"},
		{"quoted push destination", "git push origin 'HEAD:refs/heads/main'", "protected_branch_push"},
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
		{"passkey register", "amq-board passkey register", "agent_config_change"},
		{"passkey remove", "amq-board passkey remove --session main --lost", "agent_config_change"},
		{"inline forge script", "bash -c 'gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'", "pr_merge"},
		{"inline flags", "python3 -O -c 'gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "'", "pr_merge"},
		{"quoted substitution", `echo "$(gh pr merge 42)"`, "unverified_shell"},
		{"backtick substitution", "echo `git push --force`", "unverified_shell"},
		{"newline command", "make test\ngh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"continued merge", "gh pr \\\nmerge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
		{"expanded path", "rm -f \"$OUTSIDE\"", "unverified_shell"},
		{"conditional merge", "if gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "; then echo done; fi", "pr_merge"},
		{"exec merge", "exec gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, "pr_merge"},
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

func TestPullRequestMergeBindsHeadFlag(t *testing.T) {
	for _, test := range []struct{ name, command, repo string }{
		{name: "separate value", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "equals value with auto and admin", command: "gh pr merge --auto --admin 42 --repo github.com/example/project --match-head-commit=" + testPullRequestHead, repo: "github.com/example/project"},
		{name: "PR URL", command: "gh pr merge https://github.com/example/project/pull/42 --match-head-commit=" + testPullRequestHead, repo: "github.com/example/project"},
		{name: "repo before target", command: "gh pr merge --repo github.com/example/project 42 --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "repo equals", command: "gh pr merge --repo=github.com/example/project 42 --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "glued short repo", command: "gh pr merge -Rgithub.com/example/project 42 --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "repo before verb", command: "gh pr -R github.com/example/project merge 42 --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "last repo wins", command: "gh pr -R github.com/a/x merge 42 -R github.com/b/y --match-head-commit " + testPullRequestHead, repo: "github.com/b/y"},
		{name: "grouped body before target", command: "gh pr merge -db 7 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "glued short body", command: "gh pr merge 42 -bX --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "separate short body", command: "gh pr merge 42 -b X --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "grouped strategy flags", command: "gh pr merge -dm 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "false auto value", command: "gh pr merge 42 --repo github.com/example/project --auto=false --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "true squash value", command: "gh pr merge 42 --repo github.com/example/project --squash=true --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "false disable auto value", command: "gh pr merge 42 --repo github.com/example/project --disable-auto=false --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "global repo before group", command: "gh -R github.com/example/project pr merge 42 --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "host-qualified numeric selector", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead, repo: "github.com/example/project"},
		{name: "enterprise host preserved", command: "gh pr merge 42 --repo ghe.example.com/example/project --match-head-commit " + testPullRequestHead, repo: "ghe.example.com/example/project"},
		{name: "ghe tenant preserved", command: "gh pr merge 42 --repo acme.ghe.com/example/project --match-head-commit " + testPullRequestHead, repo: "acme.ghe.com/example/project"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(test.command))
			if err != nil || result.Decision != Ask || result.PullRequest == nil ||
				result.PullRequest.Target != "42" || result.PullRequest.Head != testPullRequestHead || result.PullRequest.Repo != test.repo {
				t.Fatalf("Decide() = %+v, %v; want PR #42 at %s in %q", result, err, testPullRequestHead, test.repo)
			}
		})
	}
}

func TestPullRequestDisableAutoNeedsNoHead(t *testing.T) {
	for _, command := range []string{"gh pr merge 42 --disable-auto", "gh pr merge 42 --disable-auto=true"} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask || result.Action != "pr_merge" {
			t.Fatalf("Decide(%q) = %+v, %v; want ordinary merge approval", command, result, err)
		}
	}
}

func TestPullRequestMergeRejectsMissingOrInvalidHead(t *testing.T) {
	for _, test := range []struct{ name, command string }{
		{name: "missing", command: "gh pr merge 42 --repo github.com/example/project"},
		{name: "short", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit 012345"},
		{name: "uppercase", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + strings.ToUpper(testPullRequestHead)},
		{name: "duplicate", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " --match-head-commit=" + testPullRequestHead},
		{name: "multiple merges", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " && gh pr merge 43 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "splitting target", command: "gh pr merge $N --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "splitting glued repo", command: "gh pr merge --repo github.com/example/project -R$REPO 42 --match-head-commit " + testPullRequestHead},
		{name: "splitting body", command: "gh pr merge 42 --repo github.com/example/project --body $X --match-head-commit " + testPullRequestHead},
		{name: "grouped body consumes head", command: "gh pr merge 42 --repo github.com/example/project -db --match-head-commit=" + testPullRequestHead},
		{name: "grouped subject consumes head", command: "gh pr merge 42 --repo github.com/example/project -st --match-head-commit=" + testPullRequestHead},
		{name: "unknown flag", command: "gh pr merge 42 --repo github.com/example/project --unknown --match-head-commit=" + testPullRequestHead},
		{name: "unknown short flag", command: "gh pr merge 42 --repo github.com/example/project -x --match-head-commit=" + testPullRequestHead},
		{name: "brace expansion", command: "gh pr merge --repo github.com/example/project --match-head-commit " + testPullRequestHead + " {42,--match-head-commit=1111111111111111111111111111111111111111}"},
		{name: "glob expansion", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " --match-head-commi?=1111111111111111111111111111111111111111"},
		{name: "character glob expansion", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " --match-head-commi[t]=1111111111111111111111111111111111111111"},
		{name: "expanded inline target", command: "bash -c \"gh pr merge $N --repo github.com/example/project --match-head-commit " + testPullRequestHead + "\""},
		{name: "unchecked second merge", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " ; xargs gh pr merge 43"},
		{name: "command substitution", command: "echo $(gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + ")"},
		{name: "shell comment", command: "gh pr merge 42 --repo github.com/example/project # --match-head-commit " + testPullRequestHead},
		{name: "shell comment word", command: "gh pr merge 42 --repo github.com/example/project #x --match-head-commit " + testPullRequestHead},
		{name: "zsh glob group", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " (zz|--match-head-commit=1111111111111111111111111111111111111111)"},
		{name: "boolean value after head", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " --admin=true --match-head-commit=1111111111111111111111111111111111111111"},
		{name: "disable auto false still needs head", command: "gh pr merge 42 --repo github.com/example/project --disable-auto=false"},
		{name: "non-boolean auto value", command: "gh pr merge 42 --repo github.com/example/project --auto=1 --match-head-commit " + testPullRequestHead},
		{name: "nonbreaking space in body", command: "gh pr merge 42 --repo github.com/example/project --body x\u00a0--match-head-commit=" + testPullRequestHead},
		{name: "vertical tab in body", command: "gh pr merge 42 --repo github.com/example/project --body x\v--match-head-commit=" + testPullRequestHead},
		{name: "zsh exclusion glob", command: "gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " ^x"},
		{name: "missing selector", command: "gh pr merge --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "missing repo evidence", command: "gh pr merge 42 --match-head-commit " + testPullRequestHead},
		{name: "quoted target", command: "gh pr merge \"$N\" --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "quoted repo", command: "gh pr merge 42 --repo \"$OWNER/project\" --match-head-commit " + testPullRequestHead},
		{name: "quoted repo before verb", command: "gh pr -R \"$OWNER/project\" merge 42 --match-head-commit " + testPullRequestHead},
		{name: "splitting repo before verb", command: "gh pr -R $R merge 12 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "splitting long repo before verb", command: "gh pr --repo $R merge 12 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "splitting glued long repo before verb", command: "gh pr --repo=$R merge 12 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "splitting glued short repo before verb", command: "gh pr -R$R merge 12 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "quoted global repo", command: "gh -R \"$OWNER/project\" pr merge 12 --match-head-commit " + testPullRequestHead},
		{name: "global repo no longer hides merge", command: "gh -R github.com/example/project pr merge 12"},
		{name: "global long repo no longer hides merge", command: "gh --repo=github.com/example/project pr merge 12"},
		{name: "global repo second merge", command: "gh pr merge 12 --repo github.com/example/project --match-head-commit " + testPullRequestHead + " ; gh -R github.com/example/project pr merge 13 --match-head-commit " + testPullRequestHead},
		{name: "oversized PR number", command: "gh pr merge 99999999999999999999 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "leading zero PR number", command: "gh pr merge 012 --repo github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "shell home repo", command: "gh pr merge 12 --repo ~/r --match-head-commit " + testPullRequestHead},
		{name: "URL userinfo repo", command: "gh pr merge https://github.com@evil.example/o/r/pull/12 --match-head-commit " + testPullRequestHead},
		{name: "host-relative repo", command: "gh pr merge 42 --repo example/project --match-head-commit " + testPullRequestHead},
		{name: "uppercase GitHub host", command: "gh pr merge 42 --repo GitHub.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "www GitHub host", command: "gh pr merge 42 --repo www.github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "GitHub API host", command: "gh pr merge 42 --repo api.github.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "URL repo host mismatch", command: "gh pr merge https://github.com/example/project/pull/42 --repo ghe.example.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "www enterprise host", command: "gh pr merge 42 --repo www.ghe.example.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "ghe API tenant host", command: "gh pr merge 42 --repo api.acme.ghe.com/example/project --match-head-commit " + testPullRequestHead},
		{name: "GitHub localhost API host", command: "gh pr merge 42 --repo api.github.localhost/example/project --match-head-commit " + testPullRequestHead},
		{name: "dynamic group with repo value", command: "gh \"$X\" -R github.com/example/project merge 42 --match-head-commit " + testPullRequestHead},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(test.command))
			if err != nil || result.Decision != Deny || !strings.Contains(result.PullRequestHeadError, "--match-head-commit") {
				t.Fatalf("Decide() = %+v, %v; want a head-flag denial", result, err)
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
		if command == "rm -rf build" {
			facts.ResolvedDirectories = map[string]ResolvedDirectory{
				"/workspace/seat": {Logical: "/workspace/seat", Physical: "/workspace/seat"},
			}
		}
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want allow", command, result, err)
		}
	}
}

func TestForgeStateChangesAsk(t *testing.T) {
	for _, tc := range []struct{ command, action string }{
		{"gh pr ready 42", "pr_ready"},
		{"gh pr ready --repo github.com/example/project 42", "pr_ready"},
		{"gh pr --repo github.com/example/project ready 42", "pr_ready"},
		{"gh pr -Rgithub.com/example/project ready 42", "pr_ready"},
		{"gh pr edit 42 --title \"Ready\"", "pr_edit"},
		{"gh pr -R github.com/example/project edit 42 --title \"Ready\"", "pr_edit"},
		{"gh pr edit --title \"Ready\" 42", "pr_edit"},
		{"gh pr edit 42 --body 'reviewed: \"yes\"'", "pr_edit"},
		{"gh pr review 42 --comment --body \"needs work\"", "pr_review"},
		{"gh pr --repo=github.com/example/project review 42 --comment --body \"needs work\"", "pr_review"},
		{"gh pr review --body \"needs work\" --comment 42", "pr_review"},
		{"gh pr review 42 --request-changes --body='needs \"more\" work'", "pr_review"},
		{"gh pr review 42 -r -b 'needs work'", "pr_review"},
		{"gh pr review 42 -b 'needs work' -r", "pr_review"},
		{"gh pr review 42 -b'needs work' -c", "pr_review"},
		{"gh pr review 42 --body=needs-work", "pr_review"},
		{`gh pr review 42 --body=$BODY`, "unverified_shell"},
		{`gh pr review 42 -b$BODY`, "unverified_shell"},
		{`gh pr review 42 --body="$BODY"`, "pr_review"},
		{`gh pr review 42 -b"$BODY"`, "pr_review"},
		{`gh pr review 42 --repo=$REPO`, "unverified_shell"},
		{`gh pr review 42 -R$REPO`, "unverified_shell"},
		{`gh pr review 1 -R "${A[@]}"`, "unverified_shell"},
		{`gh pr review 1 --repo="${A[@]}"`, "unverified_shell"},
		{"gh pr review 42 --body-file review.md --comment", "pr_review"},
		{"gh pr review 42 --body-file=review.md --comment", "pr_review"},
		{"gh pr review 42 -F review.md -c", "pr_review"},
		{"gh pr review 42 -Freview.md -c", "pr_review"},
		{"gh pr review 42 -cb 'needs work'", "pr_review"},
		{"gh pr review 42 --approve=false --body 'needs work'", "pr_review"},
		{"gh pr review 42 -a=false -b 'needs work'", "pr_review"},
		{"gh pr review 42 --repo github.com/example/project --body 'needs work' --comment", "pr_review"},
		{"gh pr review 42 -R github.com/example/project -c -b 'needs work'", "pr_review"},
		{"gh pr review 42 -Rgithub.com/example/project -c -b 'needs work'", "pr_review"},
		{"gh pr review 42 --body '-a' --comment", "pr_review"},
		{"gh pr review 42 --approve --body 'good'", "pr_approve"},
		{"gh pr review 42 -b 'good' -a", "pr_approve"},
		{"gh pr review 42 -ab 'good'", "pr_approve"},
		{"glab mr -R o/r merge 1", "mr_merge"},
		{"glab mr --repo=o/r merge 1", "mr_merge"},
		{"glab -R o/r mr merge 1", "mr_merge"},
		{"glab --repo o/r mr merge 1", "mr_merge"},
		{"glab --repo=o/r mr merge 1", "mr_merge"},
		{"glab mr update 42 --ready", "mr_edit"},
		{"glab mr update --draft", "mr_edit"},
		{"glab mr update 42 --wip", "mr_edit"},
		{"glab mr update 42 -t x", "mr_edit"},
		{"glab mr -R ex/p update 42 --description-file d.md", "mr_edit"},
		{"glab mr update 42 --reviewer +a", "mr_edit"},
		{"glab mr update 42 --lock-discussion", "mr_edit"},
		{"glab mr update 42 --title -h --ready", "mr_edit"},
		{"glab mr note 42 -m x", "external_message"},
		{"glab mr note 42 -m -h", "external_message"},
		{"glab mr -R ex/p note 42 -m x", "external_message"},
		{"glab mr comment 42 -m x", "external_message"},
		{"glab mr -R ex/p comment 42 -m x", "external_message"},
		// #2525 review: older glab has no guaranteed read-only note listing syntax.
		{"glab mr note list 42", "external_message"},
		{"glab mr comment list 42", "external_message"},
		{"glab mr note list 42 --help", "external_message"},
		{"glab mr delete 42", "mr_delete"},
		// #2525 maintainer review (2026-12-15 08:06 UTC): revoke and its unapprove alias mutate approval state.
		{"glab mr revoke 42", "mr_revoke"},
		{"glab mr unapprove 42", "mr_unapprove"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(tc.command))
			if err != nil || result.Decision != Ask || result.Action != tc.action {
				t.Fatalf("Decide() = %+v, %v; want %s ask", result, err, tc.action)
			}
		})
	}
}

func TestForgeReviewWithoutBodyKeepsOrdinaryHandling(t *testing.T) {
	for _, command := range []string{
		"gh pr review 42",
		"gh pr review 42 --comment",
		"gh pr review 42 --request-changes",
		"gh pr review 42 --approve=false",
		"gh pr review 42 -- --body literal",
		"glab mr update --help",
		"glab mr note --help",
		"glab mr comment --help",
	} {
		t.Run(command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", result, err)
			}
		})
	}
}

func TestDestructiveGitCommandsAsk(t *testing.T) {
	for _, tc := range []struct{ command, action string }{
		{"git worktree remove --force /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove /workspace/seat-old --force", "worktree_remove_force"},
		{"git worktree remove -f '/workspace/seat old'", "worktree_remove_force"},
		{"git worktree remove -ff /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove --force --force /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove --f /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove --fo /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove --for /workspace/seat-old", "worktree_remove_force"},
		{"git worktree remove --forc /workspace/seat-old", "worktree_remove_force"},
		{"git clean -fd", "clean_destructive"},
		{"git clean -df", "clean_destructive"},
		{"git clean -f -d", "clean_destructive"},
		{"git clean -d -f", "clean_destructive"},
		{"git clean -fx", "clean_destructive"},
		{"git clean -xf", "clean_destructive"},
		{"git clean -f -x", "clean_destructive"},
		{"git clean -x -f", "clean_destructive"},
		{"git clean --force -d", "clean_destructive"},
		{"git clean -fdx -- 'build dir'", "clean_destructive"},
		{"git clean -xdf -- \"build dir\"", "clean_destructive"},
		{"git clean --f -x", "clean_destructive"},
		{"git clean --fo -d", "clean_destructive"},
		{"git clean --for -d", "clean_destructive"},
		{"git clean --forc -d", "clean_destructive"},
		{"git clean -i -d", "clean_destructive"},
		{"git clean --interactive -x", "clean_destructive"},
		{"git clean -d", "clean_destructive"},
		{"git clean -x", "clean_destructive"},
		{"git clean -X", "clean_destructive"},
		{"git clean -fX", "clean_destructive"},
		{"git clean -f -X", "clean_destructive"},
		{"git clean -n --no-dry-run -fd", "clean_destructive"},
		{"git clean -n --no-d -fd", "clean_destructive"},
		{"git worktree frobnicate", "unverified_shell"},
		{`git worktree "$VERB"`, "unverified_shell"},
		{`git worktree remove "$TARGET"`, "unverified_shell"},
		{`git clean "$FLAGS"`, "unverified_shell"},
		{`git clean -"$FLAGS"`, "unverified_shell"},
		{`git clean "$TARGET"`, "unverified_shell"},
		{`git clean -$e`, "unverified_shell"},
		{`git clean -f$e`, "unverified_shell"},
		{`git clean --exclude=$X`, "unverified_shell"},
		{`git clean --exclude $X`, "unverified_shell"},
		{`git clean -e$X`, "unverified_shell"},
		{`git clean -e $X`, "unverified_shell"},
		{`git clean --no-$X`, "unverified_shell"},
		{`git clean -e "$@"`, "unverified_shell"},
		{`git clean --exclude="$@"`, "unverified_shell"},
		{`git clean -e "${A[@]}"`, "unverified_shell"},
		{`git clean -e "$A[@]"`, "unverified_shell"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(tc.command))
			if err != nil || result.Decision != Ask || result.Action != tc.action {
				t.Fatalf("Decide() = %+v, %v; want %s ask", result, err, tc.action)
			}
		})
	}
}

func TestGitCleanupDryRunAndOrdinaryHandling(t *testing.T) {
	for _, command := range []string{
		"git worktree remove /workspace/seat-old",
		"git worktree remove --no-force /workspace/seat-old",
		"git worktree remove -- --force",
		"git clean -f",
		"git clean -f -- 'directory name'",
		"git clean -nd",
		"git clean -nfd",
		"git clean -ndX",
		"git clean --dry-run -fd",
		"git clean --dry -x",
		"git clean -n -x",
		"git clean -f -e -d",
		"git clean -fe-d",
		"git clean -f --exclude -d",
		"git clean -- -fd",
		"git worktree list",
		"git worktree --help",
		`git worktree remove -- "$TARGET"`,
		`git clean -- "$TARGET"`,
		`git clean -n -- "$TARGET"`,
		`git clean --exclude "$X"`,
		`git clean -e "$X"`,
		`git clean -e "${X}"`,
	} {
		t.Run(command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", result, err)
			}
		})
	}
}

func TestDecisionNeedsOwnerChannelAndValidConfiguration(t *testing.T) {
	facts := actionFacts("gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead)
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

func TestSubagentModelPolicyIsClaudeOnly(t *testing.T) {
	facts := Facts{Harness: "pi", Cwd: "/workspace/seat", OwnerChannel: "terminal", ToolName: "Agent", ToolInput: json.RawMessage(`{"prompt":"x"}`)}
	if result, err := Decide(Policy{Enabled: true, RequireSubagentModel: true}, facts); err != nil || result.Decision != Allow {
		t.Fatalf("pi Agent = %+v, %v; want allow", result, err)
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
