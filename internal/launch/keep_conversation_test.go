package launch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Agy's historical record resumes without another acquisition.
func TestKeepConversationUsesActualAgyResumeCarrier(t *testing.T) {
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	path := filepath.Join(t.TempDir(), AgyProvider)
	if err := os.WriteFile(path, []byte("executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	ex := path
	adapter := NewAgyAdapter(ex)
	adapter.probe = fakeCommandProbe{path: ex, outputs: map[string]string{"--version": "1.5.20", "--help": "--conversation --input-format --output-format"}}
	base := PlanRequest{Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, AMQExecutable: ex, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled}
	fresh, err := adapter.PlanFresh(base)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{Handle: "worker", LaunchNonce: testLaunchNonce, Mode: AdapterModeCapture, Provider: AgyProvider, ProviderVersion: AgyInitVerifiedVersion, PreSpawnAcquire: true, Backend: CommandsBackendName, Profile: CommandsProfile().Identity(), ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, ProviderExecutable: ex, AMQExecutable: ex, TargetArgv: fresh.Argv, DynamicArgv: fresh.DynamicArgv})
	if err != nil {
		t.Fatal(err)
	}
	before, err := committedConversationArgs(ticket)
	if err != nil || len(before) != 0 {
		t.Fatalf("projection=%q err=%v", before, err)
	}
	resume, err := adapter.PlanResume(ResumeRequest{PlanRequest: base, Conversation: ConversationIdentity{Provider: AgyProvider, ID: testConversationID}})
	if err != nil || resume.PreSpawnAcquire {
		t.Fatalf("resume=%+v err=%v", resume, err)
	}
	record := ConversationRecord{Version: ConversationVersion, Handle: "worker", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity:          ConversationIdentity{Provider: AgyProvider, ID: testConversationID},
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherCommands, Profile: CommandsProfile().Identity(), Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: testConversationID}}
	writeReconcileConversation(t, f, record)
	req := &SeatReplaceRequest{Root: f.Root, KeepConversation: true, Config: ProjectConfig{Agents: []ProjectAgentConfig{{Handle: "worker", Adapter: AgyProvider, Command: []string{AgyProvider, "--effort", "high"}, ResumePolicy: ResumeEnabled}}}, Handle: "worker"}
	if err := validateKeepConversationPreflight(req, ticket, plannedAgent{plan: resume}); err != nil {
		t.Fatal(err)
	}
}

func TestCodexCarriersProjectOnlyCommittedArguments(t *testing.T) {
	f := newExecutionFixture(t)
	ticket, _ := seedPendingCodexDaemonExecution(t, f, testLaunchNonce)
	args, err := committedConversationArgs(ticket)
	if err != nil || len(args) != 0 {
		t.Fatalf("daemon args=%q err=%v", args, err)
	}
	provider := filepath.Join(t.TempDir(), CodexProvider)
	if err := os.WriteFile(provider, []byte("executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := PlanRequest{Handle: "codex", ProjectRoot: f.project, SessionRoot: f.session, Cwd: f.cwd, AMQExecutable: f.amq, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled, CommittedArgs: []string{"-c", `model_reasoning_effort="high"`, "-c", `sandbox_workspace_write.writable_roots=["__AMQ_MAILBOXES__"]`}, ResumeInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "follow up", SHA256: "sha256:9b90887d1e2510b2cd18a645d0199bb0223bdd82d106bbe1f61373d444fb00b2"}}
	for _, fresh := range []bool{true, false} {
		adapter := NewCodexAdapter(provider)
		var plan AgentPlan
		if fresh {
			plan, err = adapter.PlanFresh(base)
		} else {
			plan, err = adapter.PlanResume(ResumeRequest{PlanRequest: base, Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID}})
		}
		if err != nil {
			t.Fatal(err)
		}
		ticket, err = NewExecutionTicket(ExecutionTicketRequest{Handle: "codex", LaunchNonce: testLaunchNonce, Mode: plan.AdapterMode, Provider: CodexProvider, Backend: LauncherTMux, Profile: CommandsProfile().Identity(), ProviderVersion: "0.163.0", ConversationID: plan.ConversationID, ProjectRoot: f.project, SessionRoot: f.session, Cwd: f.cwd, AMQExecutable: f.amq, ProviderExecutable: provider, TargetArgv: plan.Argv, DynamicArgv: plan.DynamicArgv, InitialInput: plan.InitialInput, TargetEnv: plan.EnvOverlay})
		if err != nil {
			t.Fatal(err)
		}
		args, err = committedConversationArgs(ticket)
		if err != nil {
			t.Fatalf("fresh=%t: %v", fresh, err)
		}
		if !reflect.DeepEqual(args, base.CommittedArgs) {
			t.Fatalf("fresh=%t args=%q want=%q", fresh, args, base.CommittedArgs)
		}
	}
}
