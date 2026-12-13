package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestForgeAliasesExtensionsAndUnknownCommandsAsk(t *testing.T) {
	for _, command := range []string{
		`gh alias set m "pr merge"`,
		`gh alias import aliases.yml`,
		`gh extension install example/example-helper`,
		`gh m 1`,
		`gh m`,
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "repository_routing_change") {
			t.Errorf("%q = %+v, %v; want a routing approval", command, result, err)
		}
	}
}

func TestKnownForgeCommandsKeepOrdinaryHandling(t *testing.T) {
	for _, command := range []string{
		"gh pr create --title test", "gh pr view 1", "gh issue view 1",
		"gh alias list", "gh extension list", "gh version", "gh --help",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want ordinary handling", command, result, err)
		}
	}
}

func TestGitConfigFileWritesAsk(t *testing.T) {
	for _, tc := range []struct{ tool, path string }{
		{"Write", "/workspace/seat/.git/config"},
		{"Edit", ".git/config"},
		{"Edit", "/workspace/seat/.git/config.worktree"},
		{"Write", "/workspace/seat/.git/worktrees/feature/config"},
		{"Write", "/workspace/seat/.git/worktrees/feature/config.worktree"},
		{"Write", "~/.gitconfig"},
		{"Edit", "~/.config/git/config"},
		{"Write", "/home/example/.gitconfig"},
		{"Edit", "/home/example/.config/git/config"},
		{"Write", `.git\config.`},
		{"Edit", ".git/config."},
		{"Write", ".git/config::$DATA"},
		{"Edit", ".gitconﬁg"},
		{"Write", ".git/conﬁg"},
	} {
		t.Run(tc.tool+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path, "old_string": "remote", "new_string": "changed"})
			facts := actionFacts("")
			facts.ToolName, facts.ToolInput = tc.tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "repository_routing_change") {
				t.Fatalf("config edit = %+v, %v; want ask", result, err)
			}
		})
	}
}

func TestAgentConfigFileWritesAsk(t *testing.T) {
	for _, tc := range []struct{ tool, path string }{
		{"Write", ".claude/settings.json"},
		{"Edit", ".claude/settings.local.json"},
		{"Write", ".claude/settings.team.json"},
		{"Edit", "project/.claude/settings.json"},
		{"Write", "/home/example/.claude/settings.local.json"},
		{"Edit", "~/.claude/settings.json"},
		{"Write", `C:\Users\example\.claude\settings.json`},
		{"Edit", `.claude\settings.local.json`},
		{"Write", ".codex/config.toml"},
		{"Edit", "/home/example/.codex/config.toml"},
		{"Write", `C:\Users\example\.codex\config.toml`},
		{"Edit", ".CLAUDE/Settings.JSON"},
		{"Write", "~/.Codex/CONFIG.toml"},
		{"Edit", "~/.claude/ſettings.json"},
		{"Write", ".claude/settings.json."},
		{"Edit", ".claude/settings.json::$DATA"},
		{"Write", ".codex/config.toml."},
		{"Edit", ".claude/settings.json. "},
		{"Write", ".claude./settings.json"},
		{"Edit", ".codex/config.toml:stream"},
		{"Write", ".codex/conﬁg.toml"},
		{"Edit", `K:\Users\example\.claude\settings.json`},
	} {
		t.Run(tc.tool+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path})
			facts := actionFacts("")
			facts.ToolName, facts.ToolInput = tc.tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || result.Action != "agent_config_change" {
				t.Fatalf("config edit = %+v, %v; want agent config ask", result, err)
			}
		})
	}
}

func TestRelativeConfigWritesResolveAgainstCwd(t *testing.T) {
	for _, tc := range []struct{ tool, cwd, path, action string }{
		{"Write", "/home/example/.claude", "settings.json", "agent_config_change"},
		{"Edit", "~/.claude", "settings.json", "agent_config_change"},
		{"Edit", "/home/example/.codex", "config.toml", "agent_config_change"},
		{"Write", "/home/example/repo/.git", "config", "repository_routing_change"},
		{"Edit", `C:\Users\example\.claude`, "settings.json", "agent_config_change"},
		{"Write", `C:\repo\.git`, "config", "repository_routing_change"},
		{"Edit", `K:\Users\example\.claude`, "settings.json", "agent_config_change"},
		{"Write", `C:\Users\example\.claude`, "C:settings.json", "agent_config_change"},
	} {
		t.Run(tc.tool+" "+tc.cwd+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path})
			facts := actionFacts("")
			facts.Cwd = tc.cwd
			facts.ToolName, facts.ToolInput = tc.tool, input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || result.Action != tc.action {
				t.Fatalf("relative config edit = %+v, %v; want %s ask", result, err, tc.action)
			}
		})
	}
}

func TestRelativeConfigWriteNeedsUnambiguousCwd(t *testing.T) {
	for _, tc := range []struct{ cwd, path string }{
		{"", "settings.json"},
		{"relative/.codex", "config.toml"},
		{`D:\Users\example\.claude`, "C:settings.json"},
	} {
		t.Run(tc.cwd+" "+tc.path, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"file_path": tc.path})
			facts := actionFacts("")
			facts.Cwd = tc.cwd
			facts.ToolName, facts.ToolInput = "Write", input
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Deny || result.Action != "invalid_tool_input" {
				t.Fatalf("ambiguous relative edit = %+v, %v; want denial", result, err)
			}
		})
	}
}

func TestGitConfigWriteRequiresAnUnambiguousPath(t *testing.T) {
	facts := actionFacts("")
	facts.ToolName = "Write"
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"content":"[url \"https://example.invalid/\"]"}`),
		json.RawMessage(`{"file_path":"README.md","path":".git/config"}`),
		json.RawMessage(`{"file_path":null}`),
	} {
		facts.ToolInput = raw
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Deny || result.Action != "invalid_tool_input" {
			t.Errorf("missing or ambiguous path = %+v, %v; want denial", result, err)
		}
	}
}

func TestOrdinaryFileEditsKeepOrdinaryHandling(t *testing.T) {
	for _, tool := range []string{"Edit", "Write"} {
		for _, path := range []string{
			"notes.txt", ".github/workflows/ci.yml", ".gitignore", "README.md",
			".claude/settings.toml", ".claude/settings.json.backup", ".claude/mysettings.json",
			".claude/nested/settings.json", ".codex/other.toml", ".codex/nested/config.toml",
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
