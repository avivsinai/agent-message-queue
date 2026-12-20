package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
		{name: "claude tools", provider: ClaudeProvider, args: []string{"--allowedTools", "Read,Bash(gh:*)"}, want: `coder: pre-approves Claude Code tools: "Read,Bash(gh:*)"`},
		{name: "codex bypass", provider: CodexProvider, args: []string{"--dangerously-bypass-approvals-and-sandbox"}, want: "coder: disables Codex approval prompts and sandbox enforcement (--dangerously-bypass-approvals-and-sandbox)"},
		{name: "codex yolo", provider: CodexProvider, args: []string{"--yolo"}, want: "coder: disables Codex approval prompts and sandbox enforcement (--yolo)"},
		{name: "codex reviewer", provider: CodexProvider, args: []string{"-c", "approvals_reviewer=auto_review"}, want: "coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=auto_review)"},
		{name: "codex reviewer guardian", provider: CodexProvider, args: []string{"-c", `approvals_reviewer="guardian_subagent"`}, want: "coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=guardian_subagent)"},
		{name: "codex sandbox", provider: CodexProvider, args: []string{"--sandbox", "workspace-write"}, want: "coder: grants Codex workspace write access (--sandbox workspace-write)"},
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

func TestAuthorityLinesPiFinalApproval(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	config := ProjectAgentConfig{Handle: "coder", Adapter: PiProvider, Command: []string{"pi"}}
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprintf("approved_%t", approved), func(t *testing.T) {
			agentDir := t.TempDir()
			data, err := json.Marshal(map[string]bool{project: approved})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			request := planRequest(project, PiProvider)
			request.ApprovePi = true
			plan, err := NewPiAdapter(executable).PlanFresh(request)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"coder: grants Pi project-code approval (--approve)"}
			if !approved {
				want = nil
			}
			if got := AuthorityLines(config, &plan); !reflect.DeepEqual(got, want) {
				t.Fatalf("AuthorityLines = %q, want %q; argv=%v", got, want, plan.Argv)
			}
		})
	}
}

func TestAuthorityLinesWrapperWithoutArgs(t *testing.T) {
	config := ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}, Wrapper: &Wrapper{Executable: "/bin/sh"}}
	want := []string{"coder: runs through wrapper /bin/sh"}
	if got := AuthorityLines(config, nil); !reflect.DeepEqual(got, want) {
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
		"coder: supplies committed initial instructions to Claude Code (initial_input, sha256:initial)",
		"coder: supplies committed resume instructions to Claude Code (resume_input, sha256:resume)",
	}
	if got := AuthorityLines(config, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityLines = %q, want %q", got, want)
	}
	for _, test := range []struct {
		provider string
		args     []string
	}{
		{provider: ClaudeProvider, args: []string{"--permission-mode", "plan"}},
		{provider: ClaudeProvider, args: []string{"--permission-mode", "dontAsk"}},
		{provider: CodexProvider, args: []string{"--sandbox", "read-only"}},
		{provider: CodexProvider, args: []string{"-c", "approvals_reviewer=user", "-c", "sandbox_workspace_write.network_access=false", "-c", "sandbox_workspace_write.writable_roots=[]"}},
		{provider: GrokProvider, args: []string{"--sandbox", "read-only"}},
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
	expected := map[string]struct{ authority, noAuthority map[string]struct{} }{
		ClaudeProvider: {authority: setOf("--allowedTools", "--permission-mode", "--dangerously-skip-permissions", "--permission-mode bypassPermissions"),
			noAuthority: setOf("--effort", "--model", "-n", "--name", "--no-chrome", "--safe-mode", "--verbose")},
		CodexProvider: {authority: setOf("-c", "--sandbox", "--search", "--dangerously-bypass-approvals-and-sandbox", "--yolo"),
			noAuthority: setOf("--ask-for-approval", "--model", "--no-alt-screen")},
		AgyProvider:    {authority: setOf("--mode", "--dangerously-skip-permissions"), noAuthority: setOf("--model", "--effort")},
		CursorProvider: {authority: setOf("--force", "--yolo"), noAuthority: setOf("--model")},
		GrokProvider: {authority: setOf("--tools", "--sandbox"),
			noAuthority: setOf("--disallowed-tools", "--effort", "--model", "--no-alt-screen", "--no-auto-update")},
		PiProvider:  {authority: setOf(), noAuthority: setOf("--model", "--no-approve", "-na")},
		ACPProvider: {authority: setOf(), noAuthority: setOf()},
	}
	for provider, grammar := range committedProviderGrammars {
		t.Run(provider, func(t *testing.T) {
			classification, ok := expected[provider]
			if !ok {
				t.Fatalf("provider has no authority classification")
			}
			if grammar.argRules != nil {
				for name := range grammar.argRules() {
					if _, ok := classification.authority[name]; !ok {
						if _, reviewed := classification.noAuthority[name]; !reviewed {
							t.Errorf("argument %q has no authority classification", name)
						}
					}
				}
			}
			if grammar.bypassArgs != nil {
				for name := range grammar.bypassArgs() {
					if _, ok := classification.authority[name]; !ok {
						if _, reviewed := classification.noAuthority[name]; !reviewed {
							t.Errorf("bypass %q has no authority classification", name)
						}
					}
				}
			}
			for name := range grammar.envRules() {
				if !slices.Contains([]string{"COLORTERM", "LANG", "LC_ALL", "NO_COLOR", "TERM", "AMQ_SEAT_STATUS"}, name) {
					t.Errorf("environment key %q has no authority classification", name)
				}
			}
		})
	}
	for _, value := range claudePermissionModeValues {
		if !slices.Contains([]string{"acceptEdits", "auto", "dontAsk", "manual", "plan"}, value) {
			t.Errorf("Claude permission mode %q has no authority classification", value)
		}
	}
	for _, value := range agyModeValues {
		if !slices.Contains([]string{"accept-edits", "auto", "plan"}, value) {
			t.Errorf("agy mode %q has no authority classification", value)
		}
	}
	for _, value := range codexAskForApprovalValues {
		if value != "on-request" {
			t.Errorf("Codex approval policy %q has no authority classification", value)
		}
	}
	for _, value := range codexSandboxValues {
		if !slices.Contains([]string{"read-only", "workspace-write"}, value) {
			t.Errorf("Codex sandbox %q has no authority classification", value)
		}
	}
	overrides := map[string]struct{ authority, noAuthority []string }{
		"approvals_reviewer":                     {authority: []string{"auto_review", "guardian_subagent"}, noAuthority: []string{"user"}},
		"sandbox_workspace_write.network_access": {authority: []string{"true"}, noAuthority: []string{"false"}},
		"sandbox_workspace_write.writable_roots": {authority: []string{codexMailboxesToken}, noAuthority: []string{"[]"}},
		"check_for_update_on_startup":            {noAuthority: []string{"false"}},
		"model_reasoning_effort":                 {noAuthority: []string{"minimal", "low", "medium", "high", "xhigh"}},
	}
	for key, rule := range codexConfigOverrideValues {
		classification, ok := overrides[key]
		if !ok {
			t.Errorf("Codex override %q has no authority classification", key)
			continue
		}
		for value := range rule.values {
			if !slices.Contains(classification.authority, value) && !slices.Contains(classification.noAuthority, value) {
				t.Errorf("Codex override %s=%s has no authority classification", key, value)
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
		Command: []string{"claude", "--allowedTools", "Read\nBash"}, Wrapper: &Wrapper{Executable: "/tmp/a b\nwrapper", Args: []string{"-c", "echo\nnext", "\u0085", "\u009b", "\x7f"}}}
	lines := AuthorityLines(config, nil)
	if len(lines) != 2 || strings.Contains(lines[0], "\n") || strings.Contains(lines[1], "\n") {
		t.Fatalf("authority lines contain a raw newline: %q", lines)
	}
	for _, control := range []string{"\u0085", "\u009b", "\x7f"} {
		if strings.Contains(lines[0], control) {
			t.Fatalf("wrapper line contains terminal control %q: %q", control, lines[0])
		}
	}
}

func TestAuthorityLinesQuotesDaemonReviewer(t *testing.T) {
	config := ProjectAgentConfig{Handle: "coder", Adapter: CodexProvider, Command: []string{"codex"}}
	plan := &AgentPlan{Handle: "coder", ApprovalReviewer: "auto\nreview"}
	lines := AuthorityLines(config, plan)
	if len(lines) != 1 || strings.Contains(lines[0], "\n") || !strings.Contains(lines[0], `approvals_reviewer="auto\nreview"`) {
		t.Fatalf("daemon reviewer line is not quoted: %q", lines)
	}
}

// Review finding: authority lines are fail-closed for unknown providers.
func TestPlanAuthorityLinesRequiresProvider(t *testing.T) {
	for _, provider := range []string{"", "unknown"} {
		if _, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "coder", Provider: provider}}}); err == nil {
			t.Fatalf("provider %q produced an empty authority answer", provider)
		}
	}
}

// Review finding: authority lines disclose the committed input digest.
func TestPlanAuthorityLinesIncludesInitialInput(t *testing.T) {
	lines, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "coder", Provider: ClaudeProvider,
		InitialInput: &PlannedInitialInput{Kind: InitialInputArgument, SHA256: "sha256:initial"}}}})
	want := []string{"coder: supplies committed initial instructions to Claude Code (initial_input, sha256:initial)"}
	if err != nil || !reflect.DeepEqual(lines, want) {
		t.Fatalf("authority = %q, error = %v, want %q", lines, err, want)
	}
}

// Review finding: the ACP host wrapper is not shown as a seat wrapper.
func TestPlanAuthorityLinesOmitsACPHostWrapper(t *testing.T) {
	wrapper := acpHostWrapper("amq-acp")
	lines := AuthorityLines(ProjectAgentConfig{Handle: "agent", Adapter: ACPProvider, Wrapper: wrapper},
		&AgentPlan{Handle: "agent", Argv: []string{"amq-acp", "host", "--", "agent"}, Wrapper: wrapper})
	strict, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "agent", Provider: ACPProvider,
		Argv: []string{"amq-acp", "host", "--", "agent"}, Wrapper: wrapper}}})
	if err != nil || len(lines) != 0 || len(strict) != 0 {
		t.Fatalf("ACP host wrapper was presented as granted authority: declaration=%q plan=%q error=%v", lines, strict, err)
	}
}

// Regression (r5 should-fix 1): fresh and resume plans must label inputs by
// adapter source, not by ResumePolicy inference. RED on aebbd3359.
func TestAdapterInputSourceLabels(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(project, ClaudeProvider)
	initialSum := sha256.Sum256([]byte("initial-prompt"))
	resumeSum := sha256.Sum256([]byte("resume-prompt"))
	request.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "initial-prompt", SHA256: "sha256:" + hex.EncodeToString(initialSum[:])}
	request.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "resume-prompt", SHA256: "sha256:" + hex.EncodeToString(resumeSum[:])}

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Provider = ClaudeProvider
	freshLines, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{fresh}})
	if err != nil {
		t.Fatal(err)
	}
	freshText := strings.Join(freshLines, "\n")
	if !strings.Contains(freshText, "initial_input") || !strings.Contains(freshText, "sha256:"+hex.EncodeToString(initialSum[:])) {
		t.Fatalf("fresh plan missing initial input: %q", freshText)
	}
	if strings.Contains(freshText, "resume_input") {
		t.Fatalf("fresh plan showed resume input: %q", freshText)
	}

	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resume.Provider = ClaudeProvider
	resumeLines, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{resume}})
	if err != nil {
		t.Fatal(err)
	}
	resumeText := strings.Join(resumeLines, "\n")
	if !strings.Contains(resumeText, "resume_input") || !strings.Contains(resumeText, "sha256:"+hex.EncodeToString(resumeSum[:])) {
		t.Fatalf("resume plan missing resume input: %q", resumeText)
	}
	if strings.Contains(resumeText, "initial_input") {
		t.Fatalf("resume plan showed initial input: %q", resumeText)
	}
}
