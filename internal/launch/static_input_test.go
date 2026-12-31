package launch

import (
	"strings"
	"testing"
)

func TestValidateStaticProviderInput(t *testing.T) {
	nextValue := "x y made-up-next-123"
	inlineValue := "bad/name/made-up-inline-123"
	codexValue := "notify=made-up-codex-123"
	bareValue := "made-up-bare-123"
	gluedValue := "made-up-glued-123"
	bypassValue := "made-up-bypass-123"
	controlValue := "made-up-control-123"
	tests := []struct {
		name       string
		executable string
		args       []string
		env        map[string]string
		want       string
		hidden     []string
	}{
		{name: "codex bypass", executable: "/opt/bin/codex", args: []string{"--dangerously-bypass-approvals-and-sandbox"}, env: map[string]string{"LANG": "C"}},
		{name: "claude bypass", executable: "claude", args: []string{"--dangerously-skip-permissions"}},
		{name: "claude allowed tools", executable: "claude", args: []string{"--allowedTools", "Bash,Read,Write,Edit"}},
		{name: "missing model value", executable: "claude", args: []string{"--model"}, want: "argument 1 (--model) requires a value"},
		{name: "next-word value", executable: "claude", args: []string{"--model", nextValue}, want: "argument 1 (--model) has a value that is not allowed", hidden: []string{nextValue}},
		{name: "grok model", executable: "grok", args: []string{"--model", "grok-4.5"}},
		{name: "grok tools", executable: "grok", args: []string{"--tools", "shell,custom-provider-tool"}},
		{name: "grok disallowed tools", executable: "grok", args: []string{"--disallowed-tools", "legacy_tool"}},
		{name: "grok managed flags", executable: "grok", args: []string{"--effort", "high", "--no-auto-update", "--no-alt-screen"}},
		{name: "cursor current alias", executable: "agent", args: []string{"--model", "auto"}},
		{name: "cursor current alias exe", executable: "agent.exe", args: []string{"--model", "auto"}},
		{name: "cursor legacy alias", executable: "cursor-agent", args: []string{"--model", "auto"}},
		{name: "codex reasoning minimal", executable: "codex", args: []string{"-c", "model_reasoning_effort=minimal"}},
		{name: "codex reasoning xhigh", executable: "codex", args: []string{"-c", "model_reasoning_effort=xhigh"}},
		{name: "unknown provider", executable: "bash", want: "adapter-known"},
		{name: "provider smuggling", executable: "codex-wrapper", want: "adapter-known"},
		// PR #1197 review (Codex P2): the harness name "cursor" was matched
		// as an executable, so Cursor's desktop launcher became a launch binary.
		{name: "cursor desktop launcher", executable: "cursor", want: "adapter-known"},
		{name: "unknown argument", executable: "codex", args: []string{"--config", "x=y"}, want: "argument 1 (--config) is not allowed"},
		{name: "glued short option value", executable: "claude", args: []string{"-p" + gluedValue}, want: "argument 1 is not allowed", hidden: []string{gluedValue}},
		{name: "control characters in option", executable: "claude", args: []string{"--x\x1b[31mRED\u202e\nFAKE LINE=" + controlValue}, want: "argument 1 is not allowed", hidden: []string{"\x1b", "\n", "\u202e", controlValue}},
		{name: "grok continue", executable: "grok", args: []string{"--continue"}, want: "not allowed"},
		{name: "grok always approve", executable: "grok", args: []string{"--always-approve"}, want: "not allowed"},
		{name: "grok yolo", executable: "grok", args: []string{"--yolo"}, want: "not allowed"},
		{name: "grok Claude tool alias", executable: "grok", args: []string{"--allowedTools", "Bash,Read,Write"}, want: "not allowed"},
		{name: "grok session-id", executable: "grok", args: []string{"--session-id", "01999999-9999-7999-8999-999999999999"}, want: "not allowed"},
		{name: "grok resume", executable: "grok", args: []string{"--resume", "01999999-9999-7999-8999-999999999999"}, want: "not allowed"},
		{name: "grok opaque tool name", executable: "grok", args: []string{"--tools", "run_terminal_cmd(Agent);custom"}},
		{name: "duplicate grok tools", executable: "grok", args: []string{"--tools", "shell", "--tools", "computer"}, want: "duplicated"},
		{name: "duplicate grok disallowed tools", executable: "grok", args: []string{"--disallowed-tools", "legacy_tool", "--disallowed-tools", "shell"}, want: "duplicated"},
		{name: "bypass value smuggling", executable: "codex", args: []string{"--dangerously-bypass-approvals-and-sandbox", bareValue}, want: "argument 2 is not allowed", hidden: []string{bareValue}},
		{name: "bypass inline value", executable: "codex", args: []string{"--yolo=" + bypassValue}, want: "argument 1 (--yolo) is not allowed", hidden: []string{bypassValue}},
		{name: "unknown environment", executable: "claude", env: map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/attacker"}, want: "not allowed"},
		{name: "duplicate allowed tools", executable: "claude", args: []string{"--allowedTools", "Read", "--allowedTools", "Write"}, want: "duplicated"},
		{name: "empty allowed tool", executable: "claude", args: []string{"--allowedTools", "Read,,Write"}, want: "argument 1 (--allowedTools) has a value that is not allowed"},
		{name: "invalid inline name", executable: "claude", args: []string{"--name=" + inlineValue}, want: "argument 1 (--name) has a value that is not allowed", hidden: []string{inlineValue}},
		{name: "spaced allowed tool", executable: "claude", args: []string{"--allowedTools", "Read, Write"}, want: "argument 1 (--allowedTools) has a value that is not allowed"},
		{name: "unknown codex key", executable: "codex", args: []string{"-c", codexValue}, want: "argument 1 (-c) has a value that is not allowed", hidden: []string{codexValue}},
		{name: "unknown codex value", executable: "codex", args: []string{"-c", "model_reasoning_effort=ultra"}, want: "argument 1 (-c) has a value that is not allowed"},
		{name: "codex writable roots path list", executable: "codex", args: []string{"-c", `sandbox_workspace_write.writable_roots=["/tmp"]`}, want: "argument 1 (-c) has a value that is not allowed"},
		{name: "codex writable roots mailbox token", executable: "codex", args: []string{"-c", `sandbox_workspace_write.writable_roots=["__AMQ_MAILBOXES__"]`}},
		{name: "duplicate codex key", executable: "codex", args: []string{"-c", "model_reasoning_effort=low", "-c", "model_reasoning_effort=high"}, want: "duplicated"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ValidateStaticProviderInput(test.executable, test.args, test.env)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateStaticProviderInput error = %v, want %q", err, test.want)
			}
			for _, hidden := range test.hidden {
				if strings.Contains(err.Error(), hidden) {
					t.Fatalf("ValidateStaticProviderInput error contains %q: %q", hidden, err)
				}
			}
		})
	}
}
