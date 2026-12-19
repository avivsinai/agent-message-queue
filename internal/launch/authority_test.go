package launch

import (
	"reflect"
	"testing"
)

func TestAuthorityLinesNameGrantedBypassesAndWrappers(t *testing.T) {
	// Contract: the owner sees each granted bypass and wrapper authority. A
	// classifier based on executable names would misreport a renamed provider,
	// and flattening Cursor flags would hide their different permissions.
	plan := Plan{Agents: []AgentPlan{
		{Handle: "claude-seat", Provider: ClaudeProvider, Argv: []string{"renamed-claude", "--permission-mode", "bypassPermissions"}},
		{Handle: "codex-seat", Provider: CodexProvider, Argv: []string{"renamed-codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{Handle: "google-seat", Provider: AgyProvider, Argv: []string{"renamed-agy", "--dangerously-skip-permissions"}},
		{Handle: "cursor-seat", Provider: CursorProvider, Argv: []string{"renamed-cursor", "--force"}},
		{Handle: "yolo-seat", Provider: CursorProvider, Argv: []string{"renamed-cursor", "--yolo"}},
		{Handle: "pi-seat", Provider: PiProvider, Argv: []string{"renamed-pi", "--no-approve"}},
		{Handle: "wrapped-seat", Argv: []string{"env", "SAFE=1", "custom-agent", "--anything"}, Wrapper: &Wrapper{Executable: "env", Args: []string{"SAFE=1"}}},
		{Handle: "ordinary-seat", Provider: ClaudeProvider, Argv: []string{"renamed-claude", "--model", "opus"}},
	}}
	want := []string{
		"claude-seat: --permission-mode bypassPermissions grants Claude Code permission-prompt bypass",
		"codex-seat: --dangerously-bypass-approvals-and-sandbox grants Codex approval and sandbox bypass",
		"google-seat: --dangerously-skip-permissions grants Google CLI permission-prompt bypass",
		"cursor-seat: --force grants Cursor force mode (allows command execution without per-command prompts)",
		"yolo-seat: --yolo grants Cursor yolo mode (allows commands and file changes without prompts)",
		"pi-seat: --no-approve grants Pi project-code approval denial (does not grant project approval)",
		"wrapped-seat: wrapper env SAFE=1 runs before the provider and its arguments",
	}
	if got := AuthorityLines(plan); !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityLines() =\n%q\nwant\n%q", got, want)
	}
}

func TestAuthorityLinesReadsFinalWrappedResumeArgv(t *testing.T) {
	// Contract: dynamic resume arguments must not prevent disclosure of the
	// exact trusted bypass or shift the provider position under a wrapper.
	plan := Plan{Agents: []AgentPlan{{
		Handle: "builder", Provider: CodexProvider,
		Argv:    []string{"env", "MODE=test", "renamed-codex", "resume", "conversation-id", "--yolo"},
		Wrapper: &Wrapper{Executable: "env", Args: []string{"MODE=test"}},
	}}}
	want := []string{
		"builder: wrapper env MODE=test runs before the provider and its arguments",
		"builder: --yolo grants Codex approval and sandbox bypass",
	}
	if got := AuthorityLines(plan); !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityLines() = %q, want %q", got, want)
	}
}
