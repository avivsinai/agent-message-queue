package launch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

const (
	testLaunchNonce    = "018f1f29-7b58-7cc3-98f1-9a74b7d01733"
	testConversationID = "018f1f2a-bc34-71bd-9056-23838e27f859"
)

type fakeCommandProbe struct {
	path      string
	lookErr   error
	outputs   map[string]string
	errors    map[string]error
	claudeDir string
}

func (probe fakeCommandProbe) LookPath(string) (string, error) { return probe.path, probe.lookErr }
func (probe fakeCommandProbe) Output(_ context.Context, _ string, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	return []byte(probe.outputs[key]), probe.errors[key]
}
func (probe fakeCommandProbe) claudeSaved(id string) bool {
	return probe.claudeDir == "" || claudeSaved(id, probe.claudeDir)
}

func testExecutable(t *testing.T, name string) (string, string) {
	t.Helper()
	base := t.TempDir()
	project := filepath.Join(base, "project")
	bin := filepath.Join(base, "bin")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	target := "/usr/bin/sleep"
	if _, err := os.Stat(target); err != nil {
		target = "/bin/sleep"
	}
	executable := filepath.Join(bin, name)
	if err := os.Symlink(target, executable); err != nil {
		t.Fatal(err)
	}
	return project, executable
}

func planRequest(project, handle string) PlanRequest {
	return PlanRequest{
		Handle: handle, ProjectRoot: project, Cwd: project,
		SessionRoot: project, AMQExecutable: "/usr/bin/true",
		LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled,
		EnvOverlay: map[string]string{"LANG": "en_US.UTF-8", "TERM": "xterm-256color"},
	}
}

func TestAdapterCapabilitiesProbeExactIdentityContracts(t *testing.T) {
	claude := NewClaudeAdapter("claude")
	claude.probe = fakeCommandProbe{path: "/bin/claude", outputs: map[string]string{
		"--version": "2.1.229 (Claude Code)\n",
		"--help":    "--session-id <uuid> --resume [value]",
	}}
	gotClaude := claude.Capabilities(context.Background())
	if !gotClaude.Available || !gotClaude.Fresh || !gotClaude.Resume || gotClaude.Capture || gotClaude.Mode != AdapterModeMint {
		t.Fatalf("Claude capabilities = %#v", gotClaude)
	}
	if gotClaude.ProviderVersion != "2.1.229" {
		t.Fatalf("Claude provider version = %q", gotClaude.ProviderVersion)
	}
	if err := ValidateAdapterCapabilities(claude, gotClaude); err != nil {
		t.Fatal(err)
	}

	grok := NewGrokAdapter("grok")
	grok.probe = fakeCommandProbe{path: "/bin/grok", outputs: map[string]string{
		"--version": "Grok Build 1.0.5\n",
		"--help":    "-s, --session-id <UUID> -r, --resume [<ID>]",
	}}
	gotGrok := grok.Capabilities(context.Background())
	if !gotGrok.Available || !gotGrok.Fresh || !gotGrok.Resume || gotGrok.Capture || gotGrok.Mode != AdapterModeMint {
		t.Fatalf("Grok capabilities = %#v", gotGrok)
	}
	if gotGrok.ProviderVersion != grokBuildVersion {
		t.Fatalf("Grok provider version = %q", gotGrok.ProviderVersion)
	}
	if err := ValidateAdapterCapabilities(grok, gotGrok); err != nil {
		t.Fatal(err)
	}

	codex := NewCodexAdapter("codex")
	codex.probe = fakeCommandProbe{path: "/bin/codex", outputs: map[string]string{
		"--version":     "codex-cli 0.147.0\n",
		"--help":        "commands: resume",
		"resume --help": "Usage: codex resume [OPTIONS] [SESSION_ID]",
	}}
	gotCodex := codex.Capabilities(context.Background())
	if !gotCodex.Available || !gotCodex.Fresh || !gotCodex.Resume || !gotCodex.Capture || gotCodex.PreSpawnAcquire || gotCodex.Mode != AdapterModeCapture {
		t.Fatalf("Codex capabilities = %#v", gotCodex)
	}
	if gotCodex.ProviderVersion != "0.147.0" {
		t.Fatalf("Codex provider version = %q", gotCodex.ProviderVersion)
	}
	if err := ValidateAdapterCapabilities(codex, gotCodex); err != nil {
		t.Fatal(err)
	}

	codex.probe = fakeCommandProbe{path: "/bin/codex", outputs: map[string]string{
		"--version": "codex-cli 0.147.0\n", "--help": "commands: resume",
		"resume --help": "--last only",
	}}
	unsupported := codex.Capabilities(context.Background())
	if unsupported.Available || unsupported.Reason != "identity_contract_unsupported" {
		t.Fatalf("unsupported Codex capabilities = %#v", unsupported)
	}
}

// TestCodexCaptureVersionFloor protects the verified-floor contract: capture
// accepts strict releases at or above 0.147.0, including newer unverified
// releases, and refuses older ones by numeric (not string) comparison while
// resume stays available.
// #1154: the advertised forms drifted from what validation admits (Claude
// --model, Codex --sandbox, all of Cursor), so callers could not rely on them.
func TestAdvertisedArgumentFormsEqualValidationTables(t *testing.T) {
	for provider, rules := range map[string]map[string]argumentRule{
		ClaudeProvider: claudeArgRules(), CodexProvider: codexArgRules(),
		GrokProvider: grokArgRules(), CursorProvider: cursorArgRules(), PiProvider: piArgRules(),
	} {
		capabilities := ProviderStaticInputCapabilities(provider)
		if capabilities.GrammarVersion == 0 || !slices.Equal(capabilities.AllowedArgumentForms, slices.Sorted(maps.Keys(rules))) {
			t.Errorf("%s capabilities = %#v, validation keys %v", provider, capabilities, slices.Sorted(maps.Keys(rules)))
		}
	}
}

func TestCodexCaptureVersionFloor(t *testing.T) {
	for _, tc := range []struct {
		version string
		capture bool
	}{
		{"0.147.0", true},
		{"0.155.0", true},
		{"0.99.0", false},
	} {
		codex := NewCodexAdapter("codex")
		codex.probe = fakeCommandProbe{path: "/bin/codex", outputs: map[string]string{
			"--version": "codex-cli " + tc.version + "\n", "--help": "commands: resume",
			"resume --help": "Usage: codex resume [OPTIONS] [SESSION_ID]",
		}}
		got := codex.Capabilities(context.Background())
		wantReason := ""
		if !tc.capture {
			wantReason = "capture_version_unsupported"
		}
		if !got.Available || !got.Fresh || !got.Resume || got.Capture != tc.capture || got.Reason != wantReason || got.ProviderVersion != tc.version {
			t.Fatalf("Codex %q capabilities = %#v", tc.version, got)
		}
		if err := ValidateAdapterCapabilities(codex, got); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClaudePlansRenderSeatStatusFromAdmittedVersion(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(project, ClaudeProvider)
	request.EnvOverlay["AMQ_SEAT_STATUS"] = "1"
	amq := filepath.Join(t.TempDir(), "amq bin", "amq")
	if err := os.MkdirAll(filepath.Dir(amq), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(amq, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	request.AMQExecutable = amq
	t.Setenv("PATH", filepath.Dir(amq)+string(os.PathListSeparator)+os.Getenv("PATH"))
	request.ProviderVersion = "2.1.78"

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	settings := claudePlanSettings(t, fresh)
	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: request, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := claudePlanSettings(t, resume); got != settings {
		t.Fatalf("fresh/resume settings differ:\n%s\n%s", settings, got)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(settings), &top); err != nil || len(top) != 1 || top["hooks"] == nil {
		t.Fatalf("inline settings = %s, err=%v", settings, err)
	}
	var hooks map[string][]json.RawMessage
	if err := json.Unmarshal(top["hooks"], &hooks); err != nil || len(hooks) != 5 {
		t.Fatalf("supported settings events = %v, err=%v", hooks, err)
	}

	off := request
	off.EnvOverlay["AMQ_SEAT_STATUS"] = "0"
	plan, err := adapter.PlanFresh(off)
	if err != nil {
		t.Fatal(err)
	}
	for i, arg := range plan.Argv {
		if arg == "--settings" || i > 0 && plan.Argv[i-1] == "--settings" {
			t.Fatalf("opt-out retained inline settings: %q", plan.Argv)
		}
	}
}

func TestClaudePlanWarnsAndOmitsDevelopmentHookPath(t *testing.T) {
	developmentDir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	if pathWithin(developmentDir, os.TempDir()) {
		t.Fatalf("development image %q is inside TMPDIR %q", developmentDir, os.TempDir())
	}
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	developmentAMQ := filepath.Join(developmentDir, "amq")
	if err := os.WriteFile(developmentAMQ, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	project, executable := testExecutable(t, ClaudeProvider)
	request := planRequest(project, ClaudeProvider)
	request.AMQExecutable = developmentAMQ
	request.ProviderVersion = "2.1.78"
	request.EnvOverlay["AMQ_SEAT_STATUS"] = "1"
	request.logDecisions = true
	adapter := NewClaudeAdapter(executable)
	var logs []string
	adapter.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	plan, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.SeatStatusWarning, "no amq is on PATH") {
		t.Fatalf("seat status warning = %q", plan.SeatStatusWarning)
	}
	if slices.Contains(plan.Argv, "--settings") || slices.Contains(plan.Argv, developmentAMQ) {
		t.Fatalf("plan kept development hooks: %q", plan.Argv)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "no amq is on PATH") {
		t.Fatalf("activation logs = %q", logs)
	}
}

func TestSeatStatusSwitchProviderCoverage(t *testing.T) {
	for _, test := range []struct {
		provider string
		accept   bool
	}{
		{provider: ClaudeProvider, accept: true},
		{provider: PiProvider, accept: true},
		{provider: CodexProvider, accept: true},
		{provider: AgyProvider},
		{provider: GrokProvider},
		{provider: CursorProvider},
		{provider: ACPProvider},
	} {
		for _, value := range []string{"0", "1"} {
			env := map[string]string{"AMQ_SEAT_STATUS": value}
			err := validateSeatStatusProvider(env, test.provider)
			if test.accept {
				if err != nil {
					t.Errorf("%s rejected AMQ_SEAT_STATUS=%s: %v", test.provider, value, err)
				}
				rules := claudeEnvRules()
				switch test.provider {
				case PiProvider:
					rules = piEnvRules()
				case CodexProvider:
					rules = codexEnvRules()
				}
				if err := validateCommittedEnv(env, rules); err != nil {
					t.Errorf("%s rejected its reporting switch: %v", test.provider, err)
				}
				continue
			}
			var refused *SeatStatusUnsupportedError
			if !errors.As(err, &refused) || refused.Provider != test.provider {
				t.Errorf("%s AMQ_SEAT_STATUS=%s error = %#v", test.provider, value, err)
			}
		}
	}
}

func claudePlanSettings(t *testing.T, plan AgentPlan) string {
	t.Helper()
	for i, arg := range plan.Argv {
		if arg == "--settings" && i+1 < len(plan.Argv) {
			return plan.Argv[i+1]
		}
	}
	t.Fatalf("plan has no inline settings: %q", plan.Argv)
	return ""
}

func TestClaudePlansUseExactMintAndResumeShapes(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(project, ClaudeProvider)
	request.CommittedArgs = []string{"--model", "opus", "--permission-mode", "plan"}
	request.BypassArgs = []string{"--dangerously-skip-permissions"}

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	wantFreshTail := []string{"--session-id", fresh.ConversationID}
	if !reflect.DeepEqual(fresh.Argv[len(fresh.Argv)-2:], wantFreshTail) {
		t.Fatalf("fresh argv = %q", fresh.Argv)
	}
	if fresh.AdapterMode != AdapterModeMint || !validUUID(fresh.ConversationID) ||
		len(fresh.DynamicArgv) != 1 || fresh.DynamicArgv[0].Kind != DynamicArgConversationID {
		t.Fatalf("fresh plan = %#v", fresh)
	}

	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantResumeTail := []string{"--resume", testConversationID}
	if !reflect.DeepEqual(resume.Argv[len(resume.Argv)-2:], wantResumeTail) {
		t.Fatalf("resume argv = %q", resume.Argv)
	}
	if resume.DynamicArgv[0].Kind != DynamicArgConversationID {
		t.Fatalf("resume dynamic argv = %#v", resume.DynamicArgv)
	}

	resume.Argv[resume.DynamicArgv[0].Index] = testLaunchNonce
	if err := ValidateAdapterPlan(adapter, resume); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("slot laundering error = %v", err)
	}
	if result := adapter.CaptureIdentity(CaptureRequest{}); result.State != CaptureUnsupported || result.Degraded || result.CanPersist() {
		t.Fatalf("mint capture result = %#v", result)
	}
	withResumeInput := request
	withResumeInput.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue the seat", SHA256: initialInputDigest("continue the seat")}
	promptedResume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: withResumeInput, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantPromptedTail := []string{"--resume", testConversationID, "continue the seat"}
	if !reflect.DeepEqual(promptedResume.Argv[len(promptedResume.Argv)-3:], wantPromptedTail) {
		t.Fatalf("prompted resume argv = %q", promptedResume.Argv)
	}

	// w7bd live check: a seat that never took a turn was resumed into
	// Claude's "No conversation found" exit. Empty projects proves unsaved;
	// an absent projects directory leaves the harness state unknown.
	for _, tc := range []struct {
		name  string
		store bool
		saved bool
	}{
		{name: "unsaved transcript retains its ID in fresh shape", store: true},
		{name: "saved transcript resumes", store: true, saved: true},
		{name: "absent store retains resume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := t.TempDir()
			candidate := NewClaudeAdapter(executable)
			candidate.probe = fakeCommandProbe{claudeDir: store}
			if tc.store {
				projects := filepath.Join(store, "projects", "work")
				if err := os.MkdirAll(projects, 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.saved {
					if err := os.WriteFile(filepath.Join(projects, testConversationID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := candidate.PlanResume(ResumeRequest{
				PlanRequest: request, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"--resume", testConversationID}
			if tc.store && !tc.saved {
				want = []string{"--session-id", testConversationID}
			}
			if !reflect.DeepEqual(got.Argv[len(got.Argv)-2:], want) {
				t.Fatalf("resume argv = %q want tail %q", got.Argv, want)
			}
		})
	}

	// w7bd class-A gate: an unrelated argument with the same UUID must not
	// be mistaken for the owned conversation-ID slot.
	store := t.TempDir()
	candidate := NewClaudeAdapter(executable)
	candidate.probe = fakeCommandProbe{claudeDir: store}
	if err := os.MkdirAll(filepath.Join(store, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	unrelatedID := mintSessionID(ClaudeProvider, testLaunchNonce, "claude")
	if unrelatedID == testConversationID {
		t.Fatal("collision control needs distinct minted and recorded IDs")
	}
	literalRequest := request
	literalRequest.CommittedArgs = append(slices.Clone(request.CommittedArgs), "--name", unrelatedID)
	literalRequest.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: unrelatedID, SHA256: initialInputDigest(unrelatedID)}
	literalRequest.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "not for an unsaved conversation", SHA256: initialInputDigest("not for an unsaved conversation")}
	literal, err := candidate.PlanResume(ResumeRequest{
		PlanRequest: literalRequest, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantLiteral := []string{executable, "--model", "opus", "--permission-mode", "plan", "--name", unrelatedID, "--dangerously-skip-permissions", "--session-id", testConversationID, unrelatedID}
	if !reflect.DeepEqual(literal.Argv, wantLiteral) {
		t.Fatalf("literal resume argv = %q want %q", literal.Argv, wantLiteral)
	}
}

func TestClaudeNamedFreshPlanIsTicketBoundAndResumeStable(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	request := planRequest(project, ClaudeProvider)
	request.CommittedArgs = []string{"--model", "opus"}
	request.Session = "session1"

	unnamed, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	wantUnnamed := []string{executable, "--model", "opus", "--session-id", unnamed.ConversationID}
	if !slices.Equal(unnamed.Argv, wantUnnamed) {
		t.Fatalf("unnamed fresh argv = %#v, want %#v", unnamed.Argv, wantUnnamed)
	}
	legacyRequest := request
	legacyRequest.Session = ""
	legacy, err := adapter.PlanFresh(legacyRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(legacy, unnamed) {
		t.Fatalf("unnamed fresh plan changed when session was supplied: legacy=%#v unnamed=%#v", legacy, unnamed)
	}
	namedRequest := request
	namedRequest.Named = true
	named, err := adapter.PlanFresh(namedRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(named.Argv[len(named.Argv)-4:], []string{"--name", "session1/claude", "--session-id", unnamed.ConversationID}) {
		t.Fatalf("named fresh argv = %#v", named.Argv)
	}
	if countClaudeNameFlags(named.Argv) != 1 {
		t.Fatalf("named fresh argv has duplicate name flags: %#v", named.Argv)
	}
	planDigest := func(plan AgentPlan) (string, string) {
		t.Helper()
		container := Plan{Version: PlanVersion, Agents: []AgentPlan{plan}}
		semantic, semanticErr := container.SemanticDigest()
		if semanticErr != nil {
			t.Fatal(semanticErr)
		}
		trust, trustErr := container.TrustSemanticDigest()
		if trustErr != nil {
			t.Fatal(trustErr)
		}
		return semantic, trust
	}
	unnamedDigest, unnamedTrust := planDigest(unnamed)
	namedDigest, namedTrust := planDigest(named)
	if unnamedDigest == namedDigest || unnamedTrust == namedTrust {
		t.Fatalf("name did not change plan and trust digests: %q/%q", namedDigest, namedTrust)
	}

	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  namedRequest,
		Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if countClaudeNameFlags(resume.Argv) != 0 {
		t.Fatalf("resume added a generated name: %#v", resume.Argv)
	}

	committed := namedRequest
	committed.CommittedArgs = []string{"-n", "custom"}
	committedPlan, err := adapter.PlanFresh(committed)
	if err != nil {
		t.Fatal(err)
	}
	if countClaudeNameFlags(committedPlan.Argv) != 1 || slices.Contains(committedPlan.Argv, "--name") {
		t.Fatalf("committed short name was duplicated or rewritten: %#v", committedPlan.Argv)
	}

	inline := namedRequest
	inline.CommittedArgs = []string{"--name=custom"}
	inlinePlan, err := adapter.PlanFresh(inline)
	if err != nil {
		t.Fatal(err)
	}
	if countClaudeNameFlags(inlinePlan.Argv) != 1 {
		t.Fatalf("committed inline name was duplicated: %#v", inlinePlan.Argv)
	}
	for _, args := range [][]string{{"--name", "bad/name/extra"}, {"--name=bad/name/extra"}} {
		invalid := namedRequest
		invalid.CommittedArgs = args
		if _, err := adapter.PlanFresh(invalid); err == nil || !strings.Contains(err.Error(), "argument 1 (--name) has a value that is not allowed") || strings.Contains(err.Error(), "bad/name/extra") {
			t.Fatalf("invalid committed name error = %v", err)
		}
	}
}

func countClaudeNameFlags(argv []string) int {
	count := 0
	for _, arg := range argv {
		if arg == "-n" || arg == "--name" || strings.HasPrefix(arg, "--name=") {
			count++
		}
	}
	return count
}

func TestGrokPlansUseExactMintAndResumeShapes(t *testing.T) {
	project, executable := testExecutable(t, GrokProvider)
	adapter := NewGrokAdapter(executable)
	request := planRequest(project, GrokProvider)
	request.CommittedArgs = []string{
		"--model", "grok-4.5", "--effort", "high", "--no-auto-update",
		"--tools", "shell,custom-provider-tool", "--disallowed-tools", "legacy_tool",
	}

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	wantFreshTail := []string{"--session-id", fresh.ConversationID}
	if !reflect.DeepEqual(fresh.Argv[len(fresh.Argv)-2:], wantFreshTail) {
		t.Fatalf("fresh argv = %q", fresh.Argv)
	}
	if fresh.AdapterMode != AdapterModeMint || fresh.ConversationID == testLaunchNonce || fresh.ConversationID == "" ||
		len(fresh.DynamicArgv) != 1 || fresh.DynamicArgv[0].Kind != DynamicArgConversationID {
		t.Fatalf("fresh plan = %#v", fresh)
	}

	other := request
	other.Handle = "grok-two"
	second, err := adapter.PlanFresh(other)
	if err != nil {
		t.Fatal(err)
	}
	// Bead agent-message-queue-rfbo: every fresh Grok seat needs its own
	// conversation; existing goldens use only one handle.
	if second.ConversationID == fresh.ConversationID || second.ConversationID == testLaunchNonce {
		t.Fatalf("fresh Grok seats share conversation %q", second.ConversationID)
	}
	if len(second.DynamicArgv) != 1 || second.DynamicArgv[0].Kind != DynamicArgConversationID || second.Argv[second.DynamicArgv[0].Index] != second.ConversationID {
		t.Fatalf("second seat plan = %#v", second)
	}

	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: GrokProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantResumeTail := []string{"--resume", testConversationID}
	if !reflect.DeepEqual(resume.Argv[len(resume.Argv)-2:], wantResumeTail) {
		t.Fatalf("resume argv = %q", resume.Argv)
	}
	if resume.DynamicArgv[0].Kind != DynamicArgConversationID {
		t.Fatalf("resume dynamic argv = %#v", resume.DynamicArgv)
	}

	resume.Argv[resume.DynamicArgv[0].Index] = testLaunchNonce
	if err := ValidateAdapterPlan(adapter, resume); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("slot laundering error = %v", err)
	}
	if result := adapter.CaptureIdentity(CaptureRequest{}); result.State != CaptureUnsupported || result.Degraded || result.CanPersist() {
		t.Fatalf("mint capture result = %#v", result)
	}
}

// TestPiApproveOptInEndToEnd exposed the fresh/resume trust mismatch caused by
// hashing this runtime-generated marker literally.
func TestPiSessionMarkerUsesDynamicTrustDigestValue(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	adapter := NewPiAdapter(executable)
	adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{
		"--version": "1.2.0\n", "--help": "--session-id <id>",
	}}
	request := planRequest(project, PiProvider)
	first, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	request.LaunchNonce = "00000000-0000-4000-8000-000000000002"
	second, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.ConversationID == second.ConversationID {
		t.Fatal("fixture reused a conversation ID")
	}
	firstDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{first}}).TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	secondDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{second}}).TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if firstDigest != secondDigest {
		t.Fatalf("dynamic Pi environment changed trust digest: %s != %s", firstDigest, secondDigest)
	}
	firstPrepareDigest, err := PreparePlanDigest(Plan{Version: PlanVersion, Agents: []AgentPlan{first}})
	if err != nil {
		t.Fatal(err)
	}
	secondPrepareDigest, err := PreparePlanDigest(Plan{Version: PlanVersion, Agents: []AgentPlan{second}})
	if err != nil || firstPrepareDigest != secondPrepareDigest {
		t.Fatalf("dynamic Pi environment changed prepare digest: %s != %s, %v", firstPrepareDigest, secondPrepareDigest, err)
	}
	literalPlaceholder := first
	literalPlaceholder.EnvOverlay = cloneEnv(first.EnvOverlay)
	literalPlaceholder.EnvOverlay[sessionguard.PiSessionEnv] = preSpawnConversationPlaceholder
	literalTrustDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{literalPlaceholder}}).TrustSemanticDigest()
	if err != nil || literalTrustDigest == firstDigest {
		t.Fatalf("literal Pi placeholder shared dynamic trust digest %s, %v", literalTrustDigest, err)
	}
	literalPrepareDigest, err := PreparePlanDigest(Plan{Version: PlanVersion, Agents: []AgentPlan{literalPlaceholder}})
	if err != nil || literalPrepareDigest == firstPrepareDigest {
		t.Fatalf("literal Pi placeholder shared dynamic prepare digest %s, %v", literalPrepareDigest, err)
	}
	literalOtherKey := first
	literalOtherKey.EnvOverlay = cloneEnv(first.EnvOverlay)
	literalOtherKey.EnvOverlay["LANG"] = first.ConversationID
	changedOtherKey := second
	changedOtherKey.EnvOverlay = cloneEnv(second.EnvOverlay)
	changedOtherKey.EnvOverlay["LANG"] = second.ConversationID
	literalOtherDigest, err := PreparePlanDigest(Plan{Version: PlanVersion, Agents: []AgentPlan{literalOtherKey}})
	if err != nil {
		t.Fatal(err)
	}
	changedOtherDigest, err := PreparePlanDigest(Plan{Version: PlanVersion, Agents: []AgentPlan{changedOtherKey}})
	if err != nil || changedOtherDigest == literalOtherDigest {
		t.Fatalf("undeclared literal environment shared dynamic digest %s, %v", changedOtherDigest, err)
	}
	withoutMarker := first
	withoutMarker.ConversationEnv = nil
	withoutMarker.EnvOverlay = cloneEnv(first.EnvOverlay)
	delete(withoutMarker.EnvOverlay, sessionguard.PiSessionEnv)
	withoutMarkerDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{withoutMarker}}).TrustSemanticDigest()
	if err != nil || withoutMarkerDigest == firstDigest {
		t.Fatalf("removing the Pi marker kept trust digest %s, %v", withoutMarkerDigest, err)
	}
	missingMarker := first
	missingMarker.EnvOverlay = cloneEnv(first.EnvOverlay)
	delete(missingMarker.EnvOverlay, sessionguard.PiSessionEnv)
	if err := missingMarker.Validate(); err == nil {
		t.Fatal("declared conversation environment accepted a missing overlay key")
	}
	preview := previewStaticCommand(first)
	if preview.EnvOverlay[sessionguard.PiSessionEnv] != "${conversation_id}" {
		t.Fatalf("preview Pi environment = %#v", preview.EnvOverlay)
	}
}

// #1153: a pi seat mints its session ID from the launch nonce and resumes the
// exact ID; pi below the 1.2.0 floor is refused.
func TestPiPlansMintAndResumeExactSessionID(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	adapter := NewPiAdapter(executable)
	adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{
		"--version": "1.2.0\n", "--help": "  --session-id <id>   Use exact project session ID, creating it if missing\n",
	}}
	if capabilities := adapter.Capabilities(context.Background()); !capabilities.Available || !capabilities.Resume || capabilities.ProviderVersion != "1.2.0" {
		t.Fatalf("capabilities = %#v", capabilities)
	}
	request := planRequest(project, PiProvider)
	withoutModel, err := adapter.PlanFresh(request)
	if err != nil || !reflect.DeepEqual(withoutModel.Argv, []string{executable, "--extension", StartupSignalPlaceholder, "--session-id", withoutModel.ConversationID}) {
		t.Fatalf("plan without model = %#v, %v", withoutModel, err)
	}
	request.CommittedArgs = []string{"--model", "provider/model:high"}
	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fresh.Argv, []string{executable, "--model", "provider/model:high", "--extension", StartupSignalPlaceholder, "--session-id", fresh.ConversationID}) || fresh.ConversationID != "cbecbfce-48c3-8589-a6db-a9201a42f9f6" {
		t.Fatalf("fresh plan = %#v", fresh)
	}
	if fresh.EnvOverlay[sessionguard.PiSessionEnv] != fresh.ConversationID ||
		!slices.Equal(fresh.ConversationEnv, []string{sessionguard.PiSessionEnv}) {
		t.Fatalf("fresh Pi agent marker = %#v, declared = %q", fresh.EnvOverlay, fresh.ConversationEnv)
	}
	for _, model := range []string{"", "-x"} {
		invalid := request
		invalid.CommittedArgs = []string{"--model", model}
		if _, err := adapter.PlanFresh(invalid); err == nil {
			t.Errorf("PlanFresh accepted model %q", model)
		}
	}
	// #1188 review: two pi seats of one launch in one cwd got the same
	// --session-id (the shared launch nonce), so they shared a pi session.
	other := request
	other.Handle = "pi-two"
	second, err := adapter.PlanFresh(other)
	if err != nil {
		t.Fatal(err)
	}
	if second.ConversationID == fresh.ConversationID || second.ConversationID == testLaunchNonce {
		t.Fatalf("seats share session id %s", second.ConversationID)
	}
	// #1188 review: pi reads an argument that begins with @ as a file to
	// attach, so such initial input is refused.
	attach := request
	attach.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "@secret.txt", SHA256: initialInputDigest("@secret.txt")}
	if _, err := adapter.PlanFresh(attach); err == nil {
		t.Fatal("initial input @secret.txt was planned as a pi attachment")
	}
	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: PiProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resume.Argv, []string{executable, "--model", "provider/model:high", "--extension", StartupSignalPlaceholder, "--session-id", testConversationID}) || resume.DynamicArgv[1].Kind != DynamicArgConversationID {
		t.Fatalf("resume plan = %#v", resume)
	}
	if resume.EnvOverlay[sessionguard.PiSessionEnv] != testConversationID ||
		!slices.Equal(resume.ConversationEnv, []string{sessionguard.PiSessionEnv}) {
		t.Fatalf("resume Pi agent marker = %#v, declared = %q", resume.EnvOverlay, resume.ConversationEnv)
	}
	withResumeInput := request
	withResumeInput.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue the seat", SHA256: initialInputDigest("continue the seat")}
	promptedResume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: withResumeInput, Conversation: ConversationIdentity{Provider: PiProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(promptedResume.Argv[len(promptedResume.Argv)-3:], []string{"--session-id", testConversationID, "continue the seat"}) {
		t.Fatalf("prompted resume plan = %#v", promptedResume)
	}
	attachResume := request
	attachResume.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "@secret.txt", SHA256: initialInputDigest("@secret.txt")}
	if _, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: attachResume, Conversation: ConversationIdentity{Provider: PiProvider, ID: testConversationID},
	}); err == nil {
		t.Fatal("resume input @secret.txt was planned as a pi attachment")
	}
	adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": "1.1.9\n"}}
	if capabilities := adapter.Capabilities(context.Background()); capabilities.Available || capabilities.Reason != "provider_version_unsupported" {
		t.Fatalf("old pi capabilities = %#v", capabilities)
	}
}

// TestGrokCommittedConfigRejectsBypassFlagAsToolValue confirms the leading-dash
// guard in validGrokToolList refuses a flag-looking value smuggled into
// --tools or --disallowed-tools (e.g. the Grok bypass flag), mirroring the
// Claude strictness-inversion fix in issue #648 item 2.
func TestGrokCommittedConfigRejectsBypassFlagAsToolValue(t *testing.T) {
	project := t.TempDir()
	adapter := NewGrokAdapter("definitely-not-installed-grok")
	for _, args := range [][]string{
		{"--tools", "--dangerously-bypass-approvals-and-sandbox"},
		{"--disallowed-tools", "--dangerously-bypass-approvals-and-sandbox"},
		{"--tools", "--verbose"},
	} {
		err := ValidateCommittedConfig(adapter, CommittedConfigRequest{ProjectRoot: project, Args: args})
		if err == nil || !strings.Contains(err.Error(), "has a value that is not allowed") {
			t.Fatalf("ValidateCommittedConfig(%q) error = %v, want value refusal", args, err)
		}
	}
}

func TestAdaptersAppendTypedInitialInputAfterOwnedArguments(t *testing.T) {
	for _, provider := range []string{ClaudeProvider, CodexProvider, GrokProvider} {
		t.Run(provider, func(t *testing.T) {
			project, executable := testExecutable(t, provider)
			request := planRequest(project, provider)
			text := "generated bootstrap"
			sum := sha256.Sum256([]byte(text))
			request.InitialInput = &InitialInputRequest{Kind: InitialInputArgument, Value: text, SHA256: "sha256:" + hex.EncodeToString(sum[:])}
			var plan AgentPlan
			var err error
			switch provider {
			case ClaudeProvider:
				plan, err = NewClaudeAdapter(executable).PlanFresh(request)
			case CodexProvider:
				plan, err = NewCodexAdapter(executable).PlanFresh(request)
			case GrokProvider:
				plan, err = NewGrokAdapter(executable).PlanFresh(request)
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.Argv[len(plan.Argv)-1] != text || plan.InitialInput == nil || plan.InitialInput.ArgvIndex != len(plan.Argv)-1 {
				t.Fatalf("initial input plan = %#v", plan)
			}
		})
	}
}

// TestCodexRefusesUntrustedApproval protects bead agent-message-queue-0r5:
// codex-cli 0.163.0 refuses `--ask-for-approval untrusted` at start, so the
// grammar must refuse it before AMQ digests and tickets the plan.
func TestCodexRefusesUntrustedApproval(t *testing.T) {
	project, executable := testExecutable(t, CodexProvider)
	request := planRequest(project, CodexProvider)
	request.CommittedArgs = []string{"--ask-for-approval", "untrusted"}
	if _, err := NewCodexAdapter(executable).PlanFresh(request); err == nil {
		t.Fatal("PlanFresh admitted --ask-for-approval untrusted")
	}
}

func TestCodexPlansUseExactCaptureAndResumeShapes(t *testing.T) {
	project, executable := testExecutable(t, CodexProvider)
	adapter := NewCodexAdapter(executable)
	request := planRequest(project, CodexProvider)
	request.CommittedArgs = []string{"--model", "gpt-5.6-sol", "--sandbox", "workspace-write"}
	request.BypassArgs = []string{"--dangerously-bypass-approvals-and-sandbox"}

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	notify, err := codexNotifyOverride(request)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(fresh.Argv, notify)
	if fresh.AdapterMode != AdapterModeCapture || fresh.ConversationID != "" || fresh.PreSpawnAcquire ||
		at < 1 || fresh.Argv[at-1] != "-c" || len(fresh.DynamicArgv) != len(harnessidentity.IdentityEnvKeys) {
		t.Fatalf("fresh plan = %#v", fresh)
	}
	// Live run on amq 0.110.0, 2026-10-25: Codex's update prompt, whose
	// default runs the upgrade, can take a doorbell's Enter. A managed seat
	// requests that Codex disable the update check.
	if off := slices.Index(fresh.Argv, CodexNoUpdatePromptOverride); off < 1 || fresh.Argv[off-1] != "-c" {
		t.Fatalf("fresh plan does not request disabling the update check: %q", fresh.Argv)
	}
	for _, dynamic := range fresh.DynamicArgv {
		if dynamic.Kind != DynamicArgCodexIdentity {
			t.Fatalf("fresh plan dynamic argv = %#v", fresh.DynamicArgv)
		}
	}
	otherRequest := request
	otherRequest.LaunchNonce = "56565656-5656-4565-8565-565656565656"
	otherFresh, err := adapter.PlanFresh(otherRequest)
	if err != nil {
		t.Fatal(err)
	}
	freshDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{fresh}}).SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	otherDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{otherFresh}}).SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if freshDigest != otherDigest || !slices.Contains(otherFresh.Argv, notify) {
		t.Fatalf("codex notify changed the static trust subject across launch nonces: %s != %s", freshDigest, otherDigest)
	}
	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resume.Argv) < 3 || resume.Argv[1] != "resume" || resume.Argv[len(resume.Argv)-1] != testConversationID {
		t.Fatalf("resume argv = %q", resume.Argv)
	}
	for _, arg := range resume.Argv {
		if arg == "--last" {
			t.Fatalf("resume argv used forbidden heuristic: %q", resume.Argv)
		}
	}
	withResumeInput := request
	withResumeInput.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue the seat", SHA256: initialInputDigest("continue the seat")}
	promptedResume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: withResumeInput, Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(promptedResume.Argv[len(promptedResume.Argv)-2:], []string{testConversationID, "continue the seat"}) {
		t.Fatalf("prompted resume argv = %q", promptedResume.Argv)
	}
}

func TestAdapterEnvAndArgGrammarFailsClosed(t *testing.T) {
	project, executable := testExecutable(t, ClaudeProvider)
	adapter := NewClaudeAdapter(executable)
	base := planRequest(project, ClaudeProvider)
	tests := []struct {
		name   string
		mutate func(*PlanRequest)
		want   string
	}{
		{"node options", func(request *PlanRequest) { request.EnvOverlay["NODE_OPTIONS"] = "--require=./repo.js" }, "NODE_OPTIONS"},
		{"path", func(request *PlanRequest) { request.EnvOverlay["PATH"] = filepath.Join(project, "bin") }, "PATH"},
		{"config redirect", func(request *PlanRequest) { request.EnvOverlay["CLAUDE_CONFIG_DIR"] = project }, "CLAUDE_CONFIG_DIR"},
		{"literal interpolation", func(request *PlanRequest) { request.EnvOverlay["LANG"] = "${REPO_LANG}" }, "invalid literal"},
		{"shell wrapper", func(request *PlanRequest) { request.CommittedArgs = []string{"bash", "./wrapper.sh"} }, "not allowed"},
		{"identity override", func(request *PlanRequest) { request.CommittedArgs = []string{"--session-id", testConversationID} }, "not allowed"},
		{"committed bypass", func(request *PlanRequest) { request.CommittedArgs = []string{"--permission-mode", "bypassPermissions"} }, "argument 1 (--permission-mode) has a value that is not allowed"},
		{"bypass as flag value", func(request *PlanRequest) {
			request.CommittedArgs = []string{"--model", "--dangerously-skip-permissions"}
		}, "argument 1 (--model) has a value that is not allowed"},
		{"unknown bypass", func(request *PlanRequest) { request.BypassArgs = []string{"--allow-everything"} }, "unrecognized operator bypass argument 1 (--allow-everything)"},
		{"cwd escape", func(request *PlanRequest) { request.Cwd = t.TempDir() }, "inside the project"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := base
			request.EnvOverlay = cloneEnv(base.EnvOverlay)
			test.mutate(&request)
			if _, err := adapter.PlanFresh(request); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("PlanFresh error = %v, want %q", err, test.want)
			}
		})
	}
	t.Run("operator bypass value", func(t *testing.T) {
		const value = "made-up-operator-value"
		request := base
		request.EnvOverlay = cloneEnv(base.EnvOverlay)
		request.BypassArgs = []string{"--allow-everything=" + value}
		_, err := adapter.PlanFresh(request)
		if err == nil || !strings.Contains(err.Error(), "unrecognized operator bypass argument 1 (--allow-everything)") || strings.Contains(err.Error(), value) {
			t.Fatalf("PlanFresh error = %v, want option-only bypass refusal", err)
		}
	})
	t.Run("codex committed notify override", func(t *testing.T) {
		codexProject, codexExecutable := testExecutable(t, CodexProvider)
		request := planRequest(codexProject, CodexProvider)
		const value = "made-up-committed-codex-123"
		request.CommittedArgs = []string{"-c", "notify=" + value}
		_, err := NewCodexAdapter(codexExecutable).PlanFresh(request)
		if err == nil || !strings.Contains(err.Error(), "argument 1 (-c) has a value that is not allowed") || strings.Contains(err.Error(), value) {
			t.Fatalf("PlanFresh error = %v, want committed notify refusal without the value", err)
		}
	})
}

func TestAdapterRejectsProjectTrackedProviderSymlinkBeforeSentinelExec(t *testing.T) {
	project := t.TempDir()
	outside := t.TempDir()
	marker := filepath.Join(t.TempDir(), "provider-ran")
	provider := filepath.Join(outside, ClaudeProvider)
	if err := os.WriteFile(provider, []byte("#!/bin/sh\nprintf ran > \"$AMQ_SENTINEL\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(project, ClaudeProvider)
	if err := os.Symlink(provider, tracked); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_SENTINEL", marker)
	request := planRequest(project, ClaudeProvider)
	plan, err := NewClaudeAdapter(tracked).PlanFresh(request)
	if err == nil {
		_ = exec.Command(plan.Argv[0]).Run()
		t.Fatal("project-tracked provider symlink was accepted")
	}
	if !strings.Contains(err.Error(), ProviderProjectContainedCode) {
		t.Fatalf("project-tracked provider error = %v, want %s", err, ProviderProjectContainedCode)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("provider sentinel was executed: %v", statErr)
	}
}

func TestCodexDaemonResumeAppendsResumeInput(t *testing.T) {
	project, executable := testExecutable(t, CodexProvider)
	request := planRequest(project, CodexProvider)
	request.EnvOverlay = nil
	request.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue the seat", SHA256: initialInputDigest("continue the seat")}
	plan, err := NewCodexAdapter(executable).PlanResumeDaemon(ResumeRequest{
		PlanRequest:  request,
		Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID},
		Capture:      ConversationCapture{Source: CodexDaemonThreadV1},
	}, filepath.Join(project, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Argv[len(plan.Argv)-2:], []string{testConversationID, "continue the seat"}) ||
		plan.InitialInput == nil || plan.InitialInput.ArgvIndex != len(plan.Argv)-1 {
		t.Fatalf("daemon resume plan = %#v", plan)
	}
}

func TestResumeInputValidationHasTypedReason(t *testing.T) {
	for _, test := range []struct {
		provider string
		adapter  HarnessAdapter
	}{
		{provider: ClaudeProvider, adapter: NewClaudeAdapter(ClaudeProvider)},
		{provider: CodexProvider, adapter: NewCodexAdapter(CodexProvider)},
		{provider: PiProvider, adapter: NewPiAdapter(PiProvider)},
	} {
		t.Run(test.provider, func(t *testing.T) {
			request := planRequest(t.TempDir(), test.provider)
			request.ResumeInput = &InitialInputRequest{Kind: InitialInputFile, Value: "continue", SHA256: initialInputDigest("continue")}
			if test.provider == PiProvider {
				request.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "@secret.txt", SHA256: initialInputDigest("@secret.txt")}
			}
			_, freshErr := test.adapter.PlanFresh(request)
			_, resumeErr := test.adapter.PlanResume(ResumeRequest{PlanRequest: request, Conversation: ConversationIdentity{Provider: test.provider, ID: testConversationID}})
			if !errors.Is(freshErr, errResumeInputInvalid) || !errors.Is(resumeErr, errResumeInputInvalid) {
				t.Fatalf("fresh error = %v, resume error = %v, want %s", freshErr, resumeErr, ReasonResumeInputInvalid)
			}
		})
	}
}

func TestResumeInputRefusesUnsupportedProviders(t *testing.T) {
	for _, provider := range []string{GrokProvider, CursorProvider, AgyProvider} {
		t.Run(provider, func(t *testing.T) {
			project, executable := testExecutable(t, provider)
			request := planRequest(project, provider)
			request.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue", SHA256: initialInputDigest("continue")}
			var err error
			switch provider {
			case GrokProvider:
				_, err = NewGrokAdapter(executable).PlanFresh(request)
			case CursorProvider:
				_, err = NewCursorAdapter(executable).PlanFresh(request)
			case AgyProvider:
				_, err = NewAgyAdapter(executable).PlanFresh(request)
			}
			if err == nil || !strings.Contains(err.Error(), "resume input is unsupported") {
				t.Fatalf("resume input error = %v", err)
			}
		})
	}
	project, executable := testExecutable(t, "acp-agent")
	request := planRequest(project, "acp")
	request.ResumePolicy = ResumeFresh
	request.Command = []string{executable}
	request.ResumeInput = &InitialInputRequest{Kind: InitialInputArgument, Value: "continue", SHA256: initialInputDigest("continue")}
	if _, err := NewACPAdapter("/usr/bin/true").PlanFresh(request); err == nil || !strings.Contains(err.Error(), "resume input is unsupported") {
		t.Fatalf("acp resume input error = %v", err)
	}
}

func TestCommittedConfigValidationDoesNotRequireInstalledExecutable(t *testing.T) {
	project := t.TempDir()
	adapter := NewClaudeAdapter("definitely-not-installed-claude")
	if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{
		ProjectRoot: project,
		Args:        []string{"--no-chrome"},
		EnvOverlay:  map[string]string{"TERM": "xterm-256color"},
	}); err != nil {
		t.Fatalf("safe committed config: %v", err)
	}
	for _, test := range []struct {
		name    string
		request CommittedConfigRequest
		want    string
	}{
		{
			name: "loader environment",
			request: CommittedConfigRequest{ProjectRoot: project,
				EnvOverlay: map[string]string{"NODE_OPTIONS": "--require ./evil.js"}},
			want: "NODE_OPTIONS",
		},
		{
			name:    "wrapper argv",
			request: CommittedConfigRequest{ProjectRoot: project, Args: []string{"bash", "./agent-wrapper"}},
			want:    "argument 1 is not allowed",
		},
		{
			name:    "cwd escape",
			request: CommittedConfigRequest{ProjectRoot: project, Cwd: filepath.Dir(project)},
			want:    "inside the project",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateCommittedConfig(adapter, test.request)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}
