package launch

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAuthorityLinesProviderWording(t *testing.T) {
	for _, test := range []struct {
		name, provider string
		args           []string
		want           string
	}{
		{name: "claude bypass", provider: ClaudeProvider, args: []string{"--dangerously-skip-permissions"}, want: "coder: disables Claude Code permission prompts (--dangerously-skip-permissions)"},
		{name: "claude bypass mode", provider: ClaudeProvider, args: []string{"--permission-mode", "bypassPermissions"}, want: "coder: disables Claude Code permission prompts (--permission-mode bypassPermissions)"},
		{name: "claude edits", provider: ClaudeProvider, args: []string{"--permission-mode", "acceptEdits"}, want: "coder: auto-accepts Claude Code file edits (--permission-mode acceptEdits)"},
		{name: "claude auto", provider: ClaudeProvider, args: []string{"--permission-mode", "auto"}, want: "coder: lets Claude Code auto mode approve aligned actions (--permission-mode auto)"},
		{name: "claude dont ask", provider: ClaudeProvider, args: []string{"--permission-mode", "dontAsk"}, want: "coder: auto-denies Claude Code actions that would otherwise prompt (--permission-mode dontAsk)"},
		{name: "claude tools", provider: ClaudeProvider, args: []string{"--allowedTools", "Read,Bash(gh:*)"}, want: `coder: pre-approves Claude Code tools: "Read,Bash(gh:*)"`},
		{name: "codex bypass", provider: CodexProvider, args: []string{"--dangerously-bypass-approvals-and-sandbox"}, want: "coder: disables Codex approval prompts and sandbox enforcement (--dangerously-bypass-approvals-and-sandbox)"},
		{name: "codex yolo", provider: CodexProvider, args: []string{"--yolo"}, want: "coder: disables Codex approval prompts and sandbox enforcement (--yolo)"},
		{name: "codex reviewer", provider: CodexProvider, args: []string{"-c", "approvals_reviewer=auto_review"}, want: "coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=auto_review)"},
		{name: "codex reviewer guardian", provider: CodexProvider, args: []string{"-c", `approvals_reviewer="guardian_subagent"`}, want: "coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=guardian_subagent)"},
		{name: "codex sandbox", provider: CodexProvider, args: []string{"--sandbox", "workspace-write"}, want: "coder: sets the Codex sandbox to workspace-write"},
		{name: "codex network", provider: CodexProvider, args: []string{"-c", "sandbox_workspace_write.network_access=true"}, want: "coder: gives the Codex sandbox network access"},
		{name: "codex roots", provider: CodexProvider, args: []string{"-c", codexMailboxesTokenWithPrefix()}, want: "coder: adds writable folders: the seat's AMQ mailboxes"},
		{name: "codex search", provider: CodexProvider, args: []string{"--search"}, want: "coder: enables Codex web search (--search)"},
		{name: "agy bypass", provider: AgyProvider, args: []string{"--dangerously-skip-permissions"}, want: "coder: disables agy permission prompts (--dangerously-skip-permissions)"},
		{name: "agy edits", provider: AgyProvider, args: []string{"--mode", "accept-edits"}, want: "coder: auto-accepts agy file edits (--mode accept-edits)"},
		{name: "agy auto", provider: AgyProvider, args: []string{"--mode", "auto"}, want: "coder: lets agy auto mode approve actions (--mode auto)"},
		{name: "cursor force", provider: CursorProvider, args: []string{"--force"}, want: "coder: bypasses Cursor approval checks (--force)"},
		{name: "cursor yolo", provider: CursorProvider, args: []string{"--yolo"}, want: "coder: bypasses Cursor approval checks (--yolo)"},
		{name: "grok sandbox", provider: GrokProvider, args: []string{"--sandbox", "workspace-write"}, want: "coder: sets the Grok sandbox to workspace-write"},
		{name: "grok tools", provider: GrokProvider, args: []string{"--tools", "shell,read"}, want: `coder: enables Grok tools: "shell,read"`},
		{name: "pi approve", provider: PiProvider, args: []string{"--approve"}, want: "coder: grants Pi project-code approval (--approve)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := ProjectAgentConfig{Handle: "coder", Adapter: test.provider, Command: append([]string{test.provider}, test.args...)}
			if got := AuthorityLines(config, nil); !reflect.DeepEqual(got, []string{test.want}) {
				t.Fatalf("AuthorityLines = %q, want %q", got, test.want)
			}
		})
	}
}

func codexMailboxesTokenWithPrefix() string {
	return codexMailboxesArgPrefix + codexMailboxesToken
}

func TestAuthorityLinesUsesFinalPlan(t *testing.T) {
	wrapper := &Wrapper{Executable: "/bin/sh", Args: []string{"--yolo"}}
	config := ProjectAgentConfig{Handle: "coder", Adapter: CodexProvider, Command: []string{"codex"}, Wrapper: wrapper}
	plan := &AgentPlan{Handle: "coder", Argv: []string{"/bin/sh", "--yolo", "codex", "--search"}, Wrapper: wrapper, ApprovalReviewer: "guardian_subagent"}
	want := []string{
		`coder: runs through wrapper /bin/sh with args ["--yolo"]`,
		"coder: enables Codex web search (--search)",
		"coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=guardian_subagent)",
	}
	if got := AuthorityLines(config, plan); !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityLines = %q, want %q", got, want)
	}
}

func TestAuthorityLinesInputAndNoAuthority(t *testing.T) {
	config := ProjectAgentConfig{
		Handle: "coder", Adapter: ClaudeProvider,
		Command:      []string{"claude", "--permission-mode", "manual"},
		InitialInput: &InitialInputRequest{Kind: InitialInputArgument, SHA256: "sha256:initial"},
		ResumeInput:  &InitialInputRequest{Kind: InitialInputArgument, SHA256: "sha256:resume"},
	}
	want := []string{
		"coder: supplies committed initial instructions to Claude Code (argument, sha256:initial)",
		"coder: supplies committed resume instructions to Claude Code (argument, sha256:resume)",
	}
	if got := AuthorityLines(config, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityLines = %q, want %q", got, want)
	}
	for _, test := range []struct {
		provider string
		args     []string
	}{
		{provider: ClaudeProvider, args: []string{"--permission-mode", "plan"}},
		{provider: CodexProvider, args: []string{"-c", "approvals_reviewer=user", "-c", "sandbox_workspace_write.network_access=false", "-c", "sandbox_workspace_write.writable_roots=[]"}},
		{provider: AgyProvider, args: []string{"--mode", "plan"}},
		{provider: PiProvider, args: []string{"--no-approve"}},
		{provider: PiProvider, args: []string{"-na"}},
	} {
		config := ProjectAgentConfig{Handle: "coder", Adapter: test.provider, Command: append([]string{test.provider}, test.args...)}
		if got := AuthorityLines(config, nil); len(got) != 0 {
			t.Fatalf("%s %v produced authority %q", test.provider, test.args, got)
		}
	}
}

func TestAuthorityGrammarCoverage(t *testing.T) {
	for _, test := range []struct {
		provider               string
		rules                  map[string]argumentRule
		bypass                 map[string]struct{}
		authority, noAuthority map[string]struct{}
	}{
		{provider: ClaudeProvider, rules: claudeArgRules(), bypass: claudeBypassArgs(),
			authority:   setOf("--allowedTools", "--permission-mode", "--dangerously-skip-permissions", "--permission-mode bypassPermissions"),
			noAuthority: setOf("--effort", "--model", "-n", "--name", "--no-chrome", "--safe-mode", "--verbose")},
		{provider: CodexProvider, rules: codexArgRules(), bypass: codexBypassArgs(),
			authority:   setOf("-c", "--sandbox", "--search", "--dangerously-bypass-approvals-and-sandbox", "--yolo"),
			noAuthority: setOf("--ask-for-approval", "--model", "--no-alt-screen")},
		{provider: AgyProvider, rules: agyArgRules(), bypass: agyBypassArgs(),
			authority: setOf("--mode", "--dangerously-skip-permissions"), noAuthority: setOf("--model", "--effort")},
		{provider: CursorProvider, rules: cursorArgRules(), bypass: cursorBypassArgs(),
			authority: setOf("--force", "--yolo"), noAuthority: setOf("--model")},
		{provider: GrokProvider, rules: grokArgRules(), bypass: grokBypassArgs(),
			authority: setOf("--tools", "--sandbox"), noAuthority: setOf("--disallowed-tools", "--effort", "--model", "--no-alt-screen", "--no-auto-update")},
		{provider: PiProvider, rules: piArgRules(), bypass: piBypassArgs(),
			authority: setOf(), noAuthority: setOf("--model", "--no-approve", "-na")},
	} {
		t.Run(test.provider, func(t *testing.T) {
			for name := range test.rules {
				if _, ok := test.authority[name]; !ok {
					if _, reviewed := test.noAuthority[name]; !reviewed {
						t.Errorf("argument %q has no authority classification", name)
					}
				}
			}
			for name := range test.bypass {
				if _, ok := test.authority[name]; !ok {
					if _, reviewed := test.noAuthority[name]; !reviewed {
						t.Errorf("bypass %q has no authority classification", name)
					}
				}
			}
		})
	}
	for name := range codexConfigOverrideValues {
		if !slices.Contains([]string{"approvals_reviewer", "sandbox_workspace_write.network_access", "sandbox_workspace_write.writable_roots", "check_for_update_on_startup", "model_reasoning_effort"}, name) {
			t.Errorf("Codex override %q has no authority classification", name)
		}
	}
	for _, rules := range []map[string]valueRule{commonCommittedEnvRules(), claudeEnvRules(), piEnvRules()} {
		for name := range rules {
			if !slices.Contains([]string{"COLORTERM", "LANG", "LC_ALL", "NO_COLOR", "TERM", "AMQ_SEAT_STATUS"}, name) {
				t.Errorf("environment key %q has no authority classification", name)
			}
		}
	}
}

func setOf(values ...string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func TestAuthorityPiShortApprovalIsNotPlanInput(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	if _, _, err := PartitionStaticProviderArgs(PiProvider, []string{"-a"}); err == nil {
		t.Fatal("static Pi -a was accepted")
	}
	request := planRequest(project, PiProvider)
	request.BypassArgs = []string{"-a"}
	if _, err := NewPiAdapter(executable).PlanFresh(request); err == nil {
		t.Fatal("final Pi plan accepted -a")
	}
}

func TestAuthorityLinesQuoteWrapperAndToolText(t *testing.T) {
	config := ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider,
		Command: []string{"claude", "--allowedTools", "Read\nBash"}, Wrapper: &Wrapper{Executable: "/tmp/a b\nwrapper", Args: []string{"-c", "echo\nnext"}}}
	lines := AuthorityLines(config, nil)
	if len(lines) != 2 || strings.Contains(lines[0], "\n") || strings.Contains(lines[1], "\n") {
		t.Fatalf("authority lines contain a raw newline: %q", lines)
	}
}
