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
			if got := AuthorityLines(config); !reflect.DeepEqual(got, []string{test.want}) {
				t.Fatalf("AuthorityLines = %q, want %q", got, test.want)
			}
		})
	}
}

func codexMailboxesTokenWithPrefix() string {
	return codexMailboxesArgPrefix + codexMailboxesToken
}

func TestPlanAuthorityLinesUsesFinalPlan(t *testing.T) {
	wrapper := &Wrapper{Executable: "/bin/sh", Args: []string{"--yolo"}}
	plan := AgentPlan{Handle: "coder", Provider: CodexProvider, Argv: []string{"/bin/sh", "--yolo", "codex", "--search"}, Wrapper: wrapper, ApprovalReviewer: "guardian_subagent"}
	want := []string{
		`coder: runs through wrapper /bin/sh with args ["--yolo"]`,
		"coder: enables Codex web search (--search)",
		"coder: lets an automatic reviewer decide Codex approval requests (approvals_reviewer=guardian_subagent)",
	}
	got, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{plan}})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("PlanAuthorityLines = %q, error=%v; want %q", got, err, want)
	}
}

func TestPlanAuthorityLinesPiFinalApproval(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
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
			want := []string{"pi: grants Pi project-code approval (--approve)"}
			if !approved {
				want = nil
			}
			plan.Provider = PiProvider
			got, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{plan}})
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("PlanAuthorityLines = %q, error=%v; want %q; argv=%v", got, err, want, plan.Argv)
			}
		})
	}
}

func TestAuthorityLinesWrapperWithoutArgs(t *testing.T) {
	config := ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}, Wrapper: &Wrapper{Executable: "/bin/sh"}}
	want := []string{"coder: runs through wrapper /bin/sh"}
	if got := AuthorityLines(config); !reflect.DeepEqual(got, want) {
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
	if got := AuthorityLines(config); !reflect.DeepEqual(got, want) {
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
		if got := AuthorityLines(config); len(got) != 0 {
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
		PiProvider:       {authority: setOf(), noAuthority: setOf("--model", "--no-approve", "-na")},
		ACPProvider:      {authority: setOf(), noAuthority: setOf()},
		OpenCodeProvider: {authority: setOf(), noAuthority: setOf()},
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
	lines := AuthorityLines(config)
	if len(lines) != 2 || strings.Contains(lines[0], "\n") || strings.Contains(lines[1], "\n") {
		t.Fatalf("authority lines contain a raw newline: %q", lines)
	}
	for _, control := range []string{"\u0085", "\u009b", "\x7f"} {
		if strings.Contains(lines[0], control) {
			t.Fatalf("wrapper line contains terminal control %q: %q", control, lines[0])
		}
	}
}

func TestPlanAuthorityLinesQuotesDaemonReviewer(t *testing.T) {
	plan := Plan{Agents: []AgentPlan{{Handle: "coder", Provider: CodexProvider, ApprovalReviewer: "auto\nreview"}}}
	lines, err := PlanAuthorityLines(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || strings.Contains(lines[0], "\n") || !strings.Contains(lines[0], `approvals_reviewer="auto\nreview"`) {
		t.Fatalf("daemon reviewer line is not quoted: %q", lines)
	}
}

func TestPlanAuthorityLinesRequiresProvider(t *testing.T) {
	for _, provider := range []string{"", "unknown"} {
		if _, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "coder", Provider: provider}}}); err == nil {
			t.Fatalf("provider %q produced an empty authority answer", provider)
		}
	}
}

func TestPlanAuthorityLinesIncludesInitialInput(t *testing.T) {
	lines, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "coder", Provider: ClaudeProvider,
		InitialInput: &PlannedInitialInput{Kind: InitialInputArgument, SHA256: "sha256:initial"}}}})
	want := []string{"coder: supplies committed initial instructions to Claude Code (initial_input, sha256:initial)"}
	if err != nil || !reflect.DeepEqual(lines, want) {
		t.Fatalf("authority = %q, error = %v, want %q", lines, err, want)
	}
}

func TestPlanAuthorityLinesOmitsACPHostWrapper(t *testing.T) {
	wrapper := acpHostWrapper("amq-acp")
	lines := AuthorityLines(ProjectAgentConfig{Handle: "agent", Adapter: ACPProvider, Wrapper: wrapper})
	strict, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "agent", Provider: ACPProvider,
		Argv: []string{"amq-acp", "host", "--", "agent"}, Wrapper: wrapper}}})
	if err != nil || len(lines) != 0 || len(strict) != 0 {
		t.Fatalf("ACP host wrapper was presented as granted authority: declaration=%q plan=%q error=%v", lines, strict, err)
	}
}

// Input authority comes from the input the adapter actually appended, not
// from a policy or digest match.
func TestAdapterInputSourceLabels(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(project, ClaudeProvider)
	request.AMQExecutable = executable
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

	claudeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects", "project"), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter.probe = fakeCommandProbe{claudeDir: claudeDir}
	fallback, err := adapter.PlanResume(ResumeRequest{PlanRequest: request,
		Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd"}})
	if err != nil {
		t.Fatal(err)
	}
	if fallback.InitialInput == nil || fallback.InitialInput.Source != InputSourceInitial {
		t.Fatalf("Claude --session-id fallback source = %+v", fallback.InitialInput)
	}

	codexProject, codexExecutable := testExecutable(t, CodexProvider)
	codex := NewCodexAdapter(codexExecutable)
	codex.probe = fakeCommandProbe{path: codexExecutable, outputs: map[string]string{
		"--version": "codex-cli 0.147.0\n", "--help": "commands: resume",
		"resume --help": "Usage: codex resume [OPTIONS] [SESSION_ID]",
	}}
	codexRequest := request
	codexRequest.Handle = CodexProvider
	codexRequest.ProjectRoot, codexRequest.Cwd = codexProject, codexProject
	codexRequest.SessionRoot, codexRequest.AMQExecutable = codexProject, codexExecutable
	for _, test := range []struct {
		name   string
		plan   func() (AgentPlan, error)
		source InputSource
	}{
		{name: "Codex fresh", plan: func() (AgentPlan, error) { return codex.PlanFresh(codexRequest) }, source: InputSourceInitial},
		{name: "Codex resume", plan: func() (AgentPlan, error) {
			return codex.PlanResume(ResumeRequest{PlanRequest: codexRequest,
				Conversation: ConversationIdentity{Provider: CodexProvider, ID: "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd"}})
		}, source: InputSourceResume},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, err := test.plan()
			if err != nil || plan.InitialInput == nil || plan.InitialInput.Source != test.source {
				t.Fatalf("plan source = %+v, error=%v; want %q", plan.InitialInput, err, test.source)
			}
		})
	}
}

func TestPlanInputSourceCompatibilityAndDecode(t *testing.T) {
	for _, test := range []struct {
		policy ResumePolicy
		want   string
	}{{ResumeEnabled, "resume_input"}, {ResumeFresh, "resume_input"}, {ResumeDisabled, "initial_input"}} {
		lines, err := PlanAuthorityLines(Plan{Agents: []AgentPlan{{Handle: "coder", Provider: ClaudeProvider,
			ResumePolicy: test.policy, InitialInput: &PlannedInitialInput{Kind: InitialInputArgument, SHA256: "sha256:legacy"}}}})
		if err != nil || len(lines) != 1 || !strings.Contains(lines[0], test.want) {
			t.Fatalf("legacy policy %q authority = %q, error=%v", test.policy, lines, err)
		}
	}
	plan := validPlan()
	plan.Agents[0].InitialInput = &PlannedInitialInput{Kind: InitialInputArgument, Source: "unknown", ArgvIndex: 2,
		SHA256: "sha256:" + fmt.Sprintf("%x", sha256.Sum256([]byte(plan.Agents[0].Argv[2])))}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Plan
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err == nil || !strings.Contains(err.Error(), "unknown input source") {
		t.Fatalf("decoded plan accepted unknown Source: %v", err)
	}
}
