package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestForgeAliasesExtensionsAndUnknownCommandsAsk(t *testing.T) {
	for _, tc := range []struct{ command, action string }{
		{`gh alias set m "pr merge"`, "repository_routing_change"},
		{`gh alias import aliases.yml`, "repository_routing_change"},
		{`gh extension install example/example-helper`, "repository_routing_change"},
		{`gh m 1`, "repository_routing_change"},
		{`gh m`, "repository_routing_change"},
		{"gh pr frobnicate", "unverified_shell"},
		{`gh pr "$VERB"`, "unverified_shell"},
		{"glab mr frobnicate", "unverified_shell"},
		{`gh pr review 42 "$FLAGS"`, "unverified_shell"},
		{`glab "$N" merge 1`, "unverified_shell"},
		{`gh release "$V" v1`, "unverified_shell"},
		{`gh issue "$V" 1 --body x`, "unverified_shell"},
		{`gh pr review 42 -$R`, "unverified_shell"},
		{`gh pr --repo $REPO view 42`, "unverified_shell"},
		{`gh pr -R$REPO view 42`, "unverified_shell"},
		{`gh pr --repo=$REPO view 42`, "unverified_shell"},
		// #2398 review: repository options must not split into a new MR verb.
		{`glab mr --repo $REPO view 42`, "unverified_shell"},
		{`glab mr -R$REPO view 42`, "unverified_shell"},
		{`glab mr --repo=$REPO view 42`, "unverified_shell"},
		// #2525 maintainer review (2026-12-14 13:07 UTC): preserve global repository routing decisions.
		{`gh -R o/r pr view 42`, "repository_routing_change"},
		{`glab -R o/r mr view 42`, "repository_routing_change"},
		{`gh -R o/r pr list`, "repository_routing_change"},
		{`glab --repo o/r mr list`, "repository_routing_change"},
		{`gh -R o/r pr checkout 12`, "repository_routing_change"},
		{`glab --repo=o/r mr checkout 12`, "repository_routing_change"},
		{`gh -R o/r pr view merge`, "repository_routing_change"},
		{`glab -R o/r mr view merge`, "repository_routing_change"},
		{`gh -R "$R" pr view 42`, "repository_routing_change"},
		{`glab -R "$R" mr view 42`, "repository_routing_change"},
		{`gh -R o/r pr create --fill`, "repository_routing_change"},
		{`glab --repo o/r mr create --fill`, "repository_routing_change"},
		{`gh -R o/r pr close 12`, "repository_routing_change"},
		{`glab --repo=o/r mr close 12`, "repository_routing_change"},
		{`glab -R o/r mr update 1 --title x`, "repository_routing_change"},
		{`glab --repo o/r mr note 1 -m hi`, "repository_routing_change"},
		{`glab --repo=o/r mr delete 1`, "repository_routing_change"},
		{`gh "$X" list --search merge`, "unverified_shell"},
		{`gh pr $V list --search merge`, "unverified_shell"},
		{`glab mr -R $R merge 1`, "unverified_shell"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(tc.command))
			if err != nil || result.Decision != Ask || result.Action != tc.action {
				t.Errorf("%q = %+v, %v; want %s ask", tc.command, result, err, tc.action)
			}
		})
	}
}

func TestKnownForgeCommandsKeepOrdinaryHandling(t *testing.T) {
	for _, command := range []string{
		"gh pr create --title test", "gh pr view 1", "gh issue view 1",
		"gh alias list", "gh extension list", "gh version", "gh --help",
		`gh pr view "$PR"`, `gh pr -R "$REPO" view 42`, "glab mr view 1",
		`gh pr review 1 --repo "$REPO"`, `gh pr review 1 -R "$REPO"`,
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want ordinary handling", command, result, err)
		}
	}
}

func TestGitConfigFileWritesAsk(t *testing.T) {
	for _, tc := range []struct{ tool, path, cwd string }{
		{"Write", "/workspace/seat/.git/config", ""},
		{"Edit", ".git/config", ""},
		{"Edit", "/workspace/seat/.git/config.worktree", ""},
		{"Write", "/workspace/seat/.git/worktrees/feature/config", ""},
		{"Write", "/workspace/seat/.git/worktrees/feature/config.worktree", ""},
		{"Write", ".git/modules/cache/config", ""},
		{"Edit", "project/.git/modules/cache/config", ""},
		{"Write", `.git\modules\cache\config`, ""},
		{"Write", "config", "/home/example/repo/.git/modules/cache"},
		{"Write", ".git/hooks/pre-commit", ""},
		{"Edit", "project/.git/modules/cache/hooks/pre-push", ""},
		{"Write", `.git\hooks\pre-commit`, ""},
		{"Write", "~/.gitconfig", ""},
		{"Edit", "~/.config/git/config", ""},
		{"Write", "/home/example/.gitconfig", ""},
		{"Edit", "/home/example/.config/git/config", ""},
		{"Write", `.git\config.`, ""},
		{"Edit", ".git/config.", ""},
		{"Write", ".git/config::$DATA", ""},
		{"Edit", ".gitconﬁg", ""},
		{"Write", ".git/conﬁg", ""},
		{"Write", "config", "/home/example/repo/.git"},
		{"Write", "config", `C:\repo\.git`},
		// #2525 review: normalize before walking complete path components.
		{"Edit", "a/../.git/hooks/pre-commit", ""},
		{"Write", "a/../.git/modules/cache/config", ""},
		{"Write", "a/../.git/worktrees/feature/config", ""},
		{"Write", "a.git/hooks/b/.git/hooks/pre-commit", ""},
		{"Write", "x/.git/y/.git/config", ""},
		{"Write", "/home/example/repo/.git/x/../config", ""},
		{"Write", ".git/x/../config", "/home/example/repo"},
	} {
		t.Run(tc.tool+" "+tc.cwd+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path, "old_string": "remote", "new_string": "changed"})
			facts := actionFacts("")
			facts.Cwd = tc.cwd
			facts.ToolName, facts.ToolInput = tc.tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "repository_routing_change") {
				t.Fatalf("config edit = %+v, %v; want ask", result, err)
			}
		})
	}
}

func TestAgentConfigFileWritesAsk(t *testing.T) {
	for _, tc := range []struct{ tool, path, cwd string }{
		{"Write", ".claude/settings.json", ""},
		{"Edit", ".claude/settings.local.json", ""},
		{"Write", ".claude/settings.team.json", ""},
		{"Edit", "project/.claude/settings.json", ""},
		{"Write", "/home/example/.claude/settings.local.json", ""},
		{"Edit", "~/.claude/settings.json", ""},
		{"Write", `C:\Users\example\.claude\settings.json`, ""},
		{"Edit", `.claude\settings.local.json`, ""},
		{"Write", ".codex/config.toml", ""},
		{"Edit", "/home/example/.codex/config.toml", ""},
		{"Write", ".codex/rules/default.rules", ""},
		{"Edit", "project/.codex/rules/default.rules", ""},
		{"Write", `.codex\rules\default.rules`, ""},
		{"Edit", "default.rules", "/home/example/.codex/rules"},
		{"Write", `C:\Users\example\.codex\config.toml`, ""},
		{"Edit", ".CLAUDE/Settings.JSON", ""},
		{"Write", "~/.Codex/CONFIG.toml", ""},
		{"Edit", "~/.claude/ſettings.json", ""},
		{"Write", ".claude/settings.json.", ""},
		{"Edit", ".claude/settings.json::$DATA", ""},
		{"Write", ".codex/config.toml.", ""},
		{"Edit", ".claude/settings.json. ", ""},
		{"Write", ".claude./settings.json", ""},
		{"Edit", ".codex/config.toml:stream", ""},
		{"Write", ".codex/conﬁg.toml", ""},
		{"Edit", `K:\Users\example\.claude\settings.json`, ""},
		{"Write", "settings.json", "/home/example/.claude"},
		{"Edit", "settings.json", "~/.claude"},
		{"Edit", "config.toml", "/home/example/.codex"},
		{"Edit", "settings.json", `C:\Users\example\.claude`},
		{"Edit", "settings.json", `K:\Users\example\.claude`},
		{"Write", "C:settings.json", `C:\Users\example\.claude`},
	} {
		t.Run(tc.tool+" "+tc.cwd+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path})
			facts := actionFacts("")
			facts.Cwd = tc.cwd
			facts.ToolName, facts.ToolInput = tc.tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || result.Action != "agent_config_change" {
				t.Fatalf("config edit = %+v, %v; want agent config ask", result, err)
			}
		})
	}
}

func TestGitConfigWriteRequiresAnUnambiguousPath(t *testing.T) {
	for _, tc := range []struct {
		cwd string
		raw json.RawMessage
	}{
		{"", json.RawMessage(`{"content":"[url \"https://example.invalid/\"]"}`)},
		{"", json.RawMessage(`{"file_path":"README.md","path":".git/config"}`)},
		{"", json.RawMessage(`{"file_path":null}`)},
		{"", json.RawMessage(`{"file_path":"settings.json"}`)},
		{"relative/.codex", json.RawMessage(`{"file_path":"config.toml"}`)},
		{`D:\Users\example\.claude`, json.RawMessage(`{"file_path":"C:settings.json"}`)},
	} {
		t.Run(tc.cwd+" "+string(tc.raw), func(t *testing.T) {
			facts := actionFacts("")
			facts.Cwd = tc.cwd
			facts.ToolName, facts.ToolInput = "Write", tc.raw
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Deny || result.Action != "invalid_tool_input" {
				t.Errorf("missing or ambiguous path = %+v, %v; want denial", result, err)
			}
		})
	}
}

func TestOrdinaryFileEditsKeepOrdinaryHandling(t *testing.T) {
	for _, tool := range []string{"Edit", "Write"} {
		for _, path := range []string{
			"notes.txt", ".github/workflows/ci.yml", ".gitignore", "README.md",
			".claude/settings.toml", ".claude/settings.json.backup", ".claude/mysettings.json",
			".claude/nested/settings.json", ".codex/other.toml", ".codex/nested/config.toml",
			// #2525 review: protected names must be complete components.
			".git/hooks-backup/pre-commit", ".git/modules-backup/cache/config",
			"project/.git/modules/cache/config.txt", "project/.git/hooks-extra/pre-commit",
			"project/.git/modules/cache/hooks-extra/pre-commit", "project/.git/modules/hooks/pre-commit",
			".git/hooks/../../notes.txt", ".git-backup/config",
		} {
			input, _ := json.Marshal(map[string]string{"file_path": path})
			facts := actionFacts("")
			facts.ToolName, facts.ToolInput = tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Allow {
				t.Errorf("%s %q = %+v, %v; want ordinary handling", tool, path, result, err)
			}
		}
	}
}
