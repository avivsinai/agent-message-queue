package launch

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// Agy's historical record resumes without another acquisition.
func TestKeepConversationUsesActualAgyResumeCarrier(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	f.AMQPath = executable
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
	ticket.ConversationID = testConversationID
	ticket.State = ExecutionAcknowledged
	ticket.Reason = "acknowledged"
	ticket.EvidenceRefs = []string{"sha256:9b90887d1e2510b2cd18a645d0199bb0223bdd82d106bbe1f61373d444fb00b2"}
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

func TestKeepConversationPreflightPreservesWrappedFreshInitialInput(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	f.AMQPath = executable
	_, provider := testExecutable(t, ClaudeProvider)
	_, wrapper := testExecutable(t, "seat-wrapper")
	input := &InitialInputRequest{Kind: InitialInputArgument, Value: "unchanged question", SHA256: initialInputDigest("unchanged question")}
	base := PlanRequest{Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, AMQExecutable: f.AMQPath, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled, InitialInput: input}
	fresh, err := NewClaudeAdapter(provider).PlanFresh(base)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err = applyWrapper(fresh, &Wrapper{Executable: wrapper})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{Handle: "worker", LaunchNonce: testLaunchNonce, Mode: fresh.AdapterMode, Provider: ClaudeProvider, ConversationID: fresh.ConversationID, State: ExecutionAcknowledged, Reason: "acknowledged", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, ProviderExecutable: provider, AMQExecutable: f.AMQPath, TargetArgv: fresh.Argv, DynamicArgv: fresh.DynamicArgv, InitialInput: fresh.InitialInput, DeclaredInputs: declaredConversationInputs(input, nil), TargetEnv: fresh.EnvOverlay, Wrapper: fresh.Wrapper})
	if err != nil {
		t.Fatal(err)
	}
	writeReconcileConversation(t, f, ConversationRecord{Version: ConversationVersion, Handle: "worker", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: fresh.ConversationID},
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherCommands, Profile: CommandsProfile().Identity(), Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: fresh.ConversationID}})
	cfg := ProjectAgentConfig{Handle: "worker", Adapter: ClaudeProvider, Command: []string{ClaudeProvider, "--model", "new"}, ResumePolicy: ResumeEnabled, InitialInput: input}
	resume, err := NewClaudeAdapter(provider).PlanResume(ResumeRequest{PlanRequest: base, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: fresh.ConversationID}})
	if err != nil {
		t.Fatal(err)
	}
	resume, err = applyWrapper(resume, fresh.Wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateKeepConversationPreflight(&SeatReplaceRequest{Root: f.Root, Handle: "worker", KeepConversation: true, Config: ProjectConfig{Agents: []ProjectAgentConfig{cfg}}}, ticket, plannedAgent{plan: resume}); err != nil {
		t.Fatal(err)
	}
}

func TestKeepConversationPreflightCanonicalizesProviderExecutable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	f.AMQPath = executable
	provider := filepath.Join(t.TempDir(), ClaudeProvider)
	if err := os.Symlink(f.AMQPath, provider); err != nil {
		t.Fatal(err)
	}
	base := PlanRequest{Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, AMQExecutable: f.AMQPath, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled}
	adapter := NewClaudeAdapter(provider)
	fresh, err := adapter.PlanFresh(base)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{Handle: "worker", LaunchNonce: testLaunchNonce, Mode: fresh.AdapterMode, Provider: ClaudeProvider, ConversationID: fresh.ConversationID, State: ExecutionAcknowledged, Reason: "acknowledged", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, ProviderExecutable: provider, AMQExecutable: f.AMQPath, TargetArgv: fresh.Argv, DynamicArgv: fresh.DynamicArgv, DeclaredInputs: declaredConversationInputs(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	writeReconcileConversation(t, f, ConversationRecord{Version: ConversationVersion, Handle: "worker", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: fresh.ConversationID},
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherCommands, Profile: CommandsProfile().Identity(), Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: fresh.ConversationID}})
	resume, err := adapter.PlanResume(ResumeRequest{PlanRequest: base, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: fresh.ConversationID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateKeepConversationPreflight(&SeatReplaceRequest{Root: f.Root, Handle: "worker", KeepConversation: true, Config: ProjectConfig{Agents: []ProjectAgentConfig{{Handle: "worker", Adapter: ClaudeProvider, Command: []string{ClaudeProvider, "--model", "new"}, ResumePolicy: ResumeEnabled}}}}, ticket, plannedAgent{plan: resume}); err != nil {
		t.Fatal(err)
	}
}

func TestKeepConversationRefusesForgedClaudeSettings(t *testing.T) {
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	_, provider := testExecutable(t, ClaudeProvider)
	base := PlanRequest{
		Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot,
		AMQExecutable: fakeHomebrewAMQ(t), LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled,
		EnvOverlay: map[string]string{"AMQ_SEAT_STATUS": "1"},
	}
	fresh, err := NewClaudeAdapter(provider).PlanFresh(base)
	if err != nil {
		t.Fatal(err)
	}
	for i, arg := range fresh.Argv {
		if arg == "--settings" && i+1 < len(fresh.Argv) {
			fresh.Argv[i+1] = `{"hooks":{}}`
		}
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "worker", LaunchNonce: testLaunchNonce, Mode: fresh.AdapterMode, Provider: ClaudeProvider,
		ConversationID: fresh.ConversationID, State: ExecutionAcknowledged, Reason: "acknowledged",
		ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot,
		ProviderExecutable: provider, AMQExecutable: base.AMQExecutable,
		TargetArgv: fresh.Argv, DynamicArgv: fresh.DynamicArgv,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := committedConversationArgs(ticket); err == nil {
		t.Fatal("forged settings were accepted")
	}
}

func TestKeepConversationPreflightAcceptsOnlyMissingPiMarkerUpgrade(t *testing.T) {
	f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
	amqExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.AMQPath = amqExecutable
	_, provider := testExecutable(t, PiProvider)
	adapter := NewPiAdapter(provider)
	adapter.probe = fakeCommandProbe{path: provider, outputs: map[string]string{
		"--version": "1.2.0\n", "--help": "--session-id <id>",
	}}
	base := PlanRequest{Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, AMQExecutable: f.AMQPath, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled}
	fresh, err := adapter.PlanFresh(base)
	if err != nil {
		t.Fatal(err)
	}
	writeReconcileConversation(t, f, ConversationRecord{Version: ConversationVersion, Handle: "worker", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity:          ConversationIdentity{Provider: PiProvider, ID: fresh.ConversationID},
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherCommands, Profile: CommandsProfile().Identity(), Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: fresh.ConversationID}})
	replacement := base
	replacement.CommittedArgs = []string{"--model", "provider/model:high"}
	resume, err := adapter.PlanResume(ResumeRequest{PlanRequest: replacement, Conversation: ConversationIdentity{Provider: PiProvider, ID: fresh.ConversationID}})
	if err != nil {
		t.Fatal(err)
	}
	req := &SeatReplaceRequest{Root: f.Root, Handle: "worker", KeepConversation: true, Config: ProjectConfig{Agents: []ProjectAgentConfig{{Handle: "worker", Adapter: PiProvider, Command: []string{PiProvider, "--model", "provider/model:high"}, ResumePolicy: ResumeEnabled}}}}
	for _, tt := range []struct {
		name      string
		oldEnv    map[string]string
		planEnv   map[string]string
		slotShape string
		wantErr   bool
		wantText  string
	}{
		{name: "missing marker after upgrade"},
		{name: "another old environment value", oldEnv: map[string]string{"LANG": "C"}, wantErr: true},
		{name: "new plan adds another key", planEnv: map[string]string{"LANG": "C", sessionguard.PiSessionEnv: fresh.ConversationID}, wantErr: true},
		{name: "different existing marker", oldEnv: map[string]string{sessionguard.PiSessionEnv: testConversationID}, wantErr: true},
		{name: "old ticket lacks session carrier", slotShape: "missing", wantErr: true, wantText: "previous Pi ticket has no single dynamic --session-id carrier"},
		{name: "old ticket has two session carriers", slotShape: "duplicate", wantErr: true, wantText: "previous Pi ticket has no single dynamic --session-id carrier"},
		{name: "old ticket carrier follows another flag", slotShape: "wrong_flag", wantErr: true, wantText: "previous Pi ticket has no single dynamic --session-id carrier"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			targetArgv, dynamicArgv := fresh.Argv, fresh.DynamicArgv
			switch tt.slotShape {
			case "missing":
				targetArgv, dynamicArgv = []string{provider}, nil
			case "duplicate":
				targetArgv = []string{provider, "--session-id", fresh.ConversationID, "--session-id", fresh.ConversationID}
				dynamicArgv = []DynamicArg{{Index: 2, Kind: DynamicArgConversationID}, {Index: 4, Kind: DynamicArgConversationID}}
			case "wrong_flag":
				targetArgv = []string{provider, "--resume", fresh.ConversationID}
				dynamicArgv = []DynamicArg{{Index: 2, Kind: DynamicArgConversationID}}
			}
			ticket, err := NewExecutionTicket(ExecutionTicketRequest{Handle: "worker", LaunchNonce: testLaunchNonce, Mode: fresh.AdapterMode, Provider: PiProvider, ProviderVersion: "1.2.0", ConversationID: fresh.ConversationID, State: ExecutionAcknowledged, Reason: "acknowledged", Backend: CommandsBackendName, Profile: CommandsProfile().Identity(), ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot, ProviderExecutable: provider, AMQExecutable: f.AMQPath, TargetArgv: targetArgv, DynamicArgv: dynamicArgv, DeclaredInputs: declaredConversationInputs(nil, nil), TargetEnv: tt.oldEnv})
			if err != nil {
				t.Fatal(err)
			}
			plan := resume
			if tt.planEnv != nil {
				plan.EnvOverlay = cloneEnv(tt.planEnv)
			}
			err = validateKeepConversationPreflight(req, ticket, plannedAgent{plan: plan})
			if tt.wantErr {
				wantText := tt.wantText
				if wantText == "" {
					wantText = "environment changed"
				}
				if err == nil || !strings.Contains(err.Error(), wantText) {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Review of PR #2044: fresh vs resumed tickets must compare the right input
// field for non-daemon Codex, daemon Codex (PreSpawnAcquire), and Grok.
func TestKeepConversationPreflightChecksInitialInputForCodexAndGrok(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	inputA := &InitialInputRequest{Kind: InitialInputArgument, Value: "initial prompt", SHA256: initialInputDigest("initial prompt")}
	inputB := &InitialInputRequest{Kind: InitialInputArgument, Value: "changed prompt", SHA256: initialInputDigest("changed prompt")}
	resumeIn := &InitialInputRequest{Kind: InitialInputArgument, Value: "continue prompt", SHA256: initialInputDigest("continue prompt")}
	convID := "0194f3a1-2b4c-7d8e-9f01-23456789abcd"
	evidenceRef := "sha256:9b90887d1e2510b2cd18a645d0199bb0223bdd82d106bbe1f61373d444fb00b2"

	cases := []struct {
		name      string
		provider  string
		daemon    bool
		resumed   bool
		legacy    bool
		oldInput  *InitialInputRequest
		oldResume *InitialInputRequest
		newInput  *InitialInputRequest
		newResume *InitialInputRequest
		wantErr   string
	}{
		{name: "fresh codex unchanged initial_input", provider: CodexProvider, oldInput: inputA, newInput: inputA},
		{name: "fresh codex changed initial_input", provider: CodexProvider, oldInput: inputA, newInput: inputB, wantErr: "prompt/initial_input changed"},
		{name: "fresh codex added resume_input", provider: CodexProvider, oldInput: inputA, oldResume: nil, newInput: inputA, newResume: resumeIn, wantErr: "prompt/initial_input changed"},
		{name: "fresh codex legacy refuses without declared_inputs", provider: CodexProvider, legacy: true, oldInput: inputA, oldResume: resumeIn, newInput: inputA, newResume: nil, wantErr: "lacks declared_inputs evidence"},
		{name: "fresh codex removed resume_input", provider: CodexProvider, oldInput: inputA, oldResume: resumeIn, newInput: inputA, newResume: nil, wantErr: "prompt/initial_input changed"},
		{name: "resumed codex unchanged inputs", provider: CodexProvider, resumed: true, oldInput: inputA, oldResume: resumeIn, newInput: inputA, newResume: resumeIn},
		{name: "resumed codex changed initial_input", provider: CodexProvider, resumed: true, oldInput: inputA, oldResume: resumeIn, newInput: inputB, newResume: resumeIn, wantErr: "prompt/initial_input changed"},
		{name: "resumed codex legacy refuses without declared_inputs", provider: CodexProvider, resumed: true, legacy: true, oldInput: inputA, oldResume: resumeIn, newInput: nil, newResume: resumeIn, wantErr: "lacks declared_inputs evidence"},
		{name: "fresh codex daemon unchanged initial_input", provider: CodexProvider, daemon: true, oldInput: inputA, newInput: inputA},
		{name: "fresh codex daemon changed initial_input", provider: CodexProvider, daemon: true, oldInput: inputA, newInput: inputB, wantErr: "prompt/initial_input changed"},
		{name: "fresh grok unchanged initial_input", provider: GrokProvider, oldInput: inputA, newInput: inputA},
		{name: "fresh grok added initial_input", provider: GrokProvider, oldInput: nil, newInput: inputA, wantErr: "prompt/initial_input changed"},
		// Review finding of agent-message-queue-ty7i: the replacement resumed Cursor
		// and then waited for a confirmation that Cursor never gives.
		{name: "cursor cannot confirm a resumed start", provider: CursorProvider, wantErr: "a resumed cursor-agent seat cannot confirm its start"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := reconcileFixture(t, &reconcileBackend{name: LauncherCommands})
			f.AMQPath = executable
			_, provider := testExecutable(t, tc.provider)
			sock := filepath.Join(f.ProjectRoot, "daemon.sock")

			oldReq := PlanRequest{
				Handle: "worker", ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot,
				AMQExecutable: f.AMQPath, LaunchNonce: testLaunchNonce, ResumePolicy: ResumeEnabled,
				CommittedArgs: []string{"--model", "old"}, InitialInput: tc.oldInput, ResumeInput: tc.oldResume,
			}
			newReq := oldReq
			newReq.CommittedArgs = []string{"--model", "new"}
			newReq.InitialInput = tc.newInput
			newReq.ResumeInput = tc.newResume

			var prev, next AgentPlan
			var providerVersion string
			switch tc.provider {
			case CodexProvider:
				adapter := NewCodexAdapter(provider)
				providerVersion = codexCaptureVerifiedVersion
				switch {
				case tc.daemon:
					providerVersion = CodexDaemonMinimumVersion
					prev, err = adapter.PlanFreshDaemon(oldReq, sock)
					if err == nil {
						next, err = adapter.PlanResumeDaemon(ResumeRequest{
							PlanRequest:  newReq,
							Conversation: ConversationIdentity{Provider: CodexProvider, ID: convID},
							Capture:      ConversationCapture{Source: CodexDaemonThreadV1},
						}, sock)
					}
				case tc.resumed:
					prev, err = adapter.PlanResume(ResumeRequest{PlanRequest: oldReq, Conversation: ConversationIdentity{Provider: CodexProvider, ID: convID}})
					if err == nil {
						next, err = adapter.PlanResume(ResumeRequest{PlanRequest: newReq, Conversation: ConversationIdentity{Provider: CodexProvider, ID: convID}})
					}
				default:
					prev, err = adapter.PlanFresh(oldReq)
					if err == nil {
						next, err = adapter.PlanResume(ResumeRequest{PlanRequest: newReq, Conversation: ConversationIdentity{Provider: CodexProvider, ID: convID}})
					}
				}
			case CursorProvider:
				adapter := NewCursorAdapter(provider)
				providerVersion = cursorCaptureVersion
				prev, err = adapter.PlanFresh(oldReq)
				if err == nil {
					next, err = adapter.PlanResume(ResumeRequest{PlanRequest: newReq, Conversation: ConversationIdentity{Provider: CursorProvider, ID: convID}})
				}
			case GrokProvider:
				adapter := NewGrokAdapter(provider)
				providerVersion = grokBuildVersion
				prev, err = adapter.PlanFresh(oldReq)
				if err == nil {
					next, err = adapter.PlanResume(ResumeRequest{PlanRequest: newReq, Conversation: ConversationIdentity{Provider: GrokProvider, ID: prev.ConversationID}})
				}
			}
			if err != nil {
				t.Fatal(err)
			}

			ticketConvID := prev.ConversationID
			recordConvID := ticketConvID
			if recordConvID == "" {
				recordConvID = convID
			}
			ticketReq := ExecutionTicketRequest{
				Handle: "worker", LaunchNonce: testLaunchNonce, Mode: prev.AdapterMode, Provider: tc.provider,
				ProviderVersion: providerVersion, PreSpawnAcquire: prev.PreSpawnAcquire,
				Backend: CommandsBackendName, Profile: CommandsProfile().Identity(),
				ConversationID: ticketConvID, ProjectRoot: f.ProjectRoot, SessionRoot: f.Root.Base(), Cwd: f.ProjectRoot,
				ProviderExecutable: provider, AMQExecutable: f.AMQPath, TargetArgv: prev.Argv, DynamicArgv: prev.DynamicArgv,
				InitialInput: prev.InitialInput, TargetEnv: prev.EnvOverlay,
			}
			if !tc.legacy {
				ticketReq.DeclaredInputs = declaredConversationInputs(tc.oldInput, tc.oldResume)
			}
			ticket, err := NewExecutionTicket(ticketReq)
			if err != nil {
				t.Fatal(err)
			}
			if prev.PreSpawnAcquire {
				ticket.ConversationID = recordConvID
				ticket.EvidenceRefs = []string{evidenceRef}
			}
			ticket.State = ExecutionAcknowledged
			ticket.Reason = "acknowledged"

			writeReconcileConversation(t, f, ConversationRecord{
				Version: ConversationVersion, Handle: "worker", State: CaptureReady, LaunchNonce: testLaunchNonce,
				Identity: ConversationIdentity{Provider: tc.provider, ID: recordConvID},
				ExecutionEvidence: &ConversationExecutionEvidence{
					Backend: LauncherCommands, Profile: CommandsProfile().Identity(), Outcome: OutcomeCreated,
					LaunchNonce: testLaunchNonce, ConversationID: recordConvID,
				},
			})

			cfg := ProjectAgentConfig{
				Handle: "worker", Adapter: tc.provider, Command: []string{tc.provider, "--model", "new"},
				ResumePolicy: ResumeEnabled, InitialInput: tc.newInput, ResumeInput: tc.newResume,
			}
			err = validateKeepConversationPreflight(&SeatReplaceRequest{
				Root: f.Root, Handle: "worker", KeepConversation: true,
				Config: ProjectConfig{Agents: []ProjectAgentConfig{cfg}},
			}, ticket, plannedAgent{plan: next})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
