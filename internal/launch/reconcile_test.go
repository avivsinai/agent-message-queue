package launch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestReconcileRejectsProjectProviderBeforeCapabilities(t *testing.T) {
	req := reconcileFixture(t, Commands{})
	provider, sentinel := writeProjectSideEffectingClaude(t, req.ProjectRoot)
	t.Setenv("PATH", filepath.Dir(provider)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AMQ_419_SENTINEL", sentinel)
	req.Adapters = map[string]HarnessAdapter{ClaudeProvider: NewClaudeAdapter(ClaudeProvider)}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || len(result.Agents) != 1 || !strings.Contains(result.Agents[0].Reason, "inside the project") {
		t.Fatalf("project provider result = %#v, want typed containment refusal", result)
	}
	if !strings.Contains(result.Agents[0].Reason, ProviderProjectContainedCode) {
		t.Fatalf("project provider reason = %q, want %s", result.Agents[0].Reason, ProviderProjectContainedCode)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("project provider capability probe ran side effect: %v", err)
	}
}

func writeProjectSideEffectingClaude(t *testing.T, project string) (string, string) {
	t.Helper()
	bin := filepath.Join(project, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(bin, ClaudeProvider)
	sentinel := filepath.Join(project, "capability-probe-ran")
	script := "#!/bin/sh\nprintf touched > \"$AMQ_419_SENTINEL\"\n"
	if err := os.WriteFile(provider, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return provider, sentinel
}

type reconcileAdapter struct {
	name               string
	capabilityProvider string
	mode               AdapterMode
	available          bool
	reason             string
	freshUnsupported   bool
	resumeUnsupported  bool
	captureUnsupported bool
	captureDegraded    bool
	preSpawnAcquire    bool
}

type piReconcileAdapter struct{ *PiAdapter }

func (piReconcileAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{Provider: PiProvider, Mode: AdapterModeMint, Available: true, ProviderVersion: piMinimumVersion, Fresh: true, Resume: true}
}

func (a reconcileAdapter) Name() string      { return a.name }
func (a reconcileAdapter) Mode() AdapterMode { return a.mode }
func (a reconcileAdapter) Capabilities(context.Context) AdapterCapabilities {
	provider := a.name
	if a.capabilityProvider != "" {
		provider = a.capabilityProvider
	}
	providerVersion := "test"
	if a.name == CodexProvider {
		providerVersion = codexCaptureMinimumVersion
	} else if a.name == AgyProvider {
		providerVersion = AgyAdoptionVerifiedVersion
	} else if a.preSpawnAcquire {
		providerVersion = cursorCaptureVersion
	}
	return AdapterCapabilities{
		Provider: provider, Mode: a.mode, Available: a.available,
		ProviderVersion: providerVersion, Fresh: a.available && !a.freshUnsupported,
		Resume:          a.available && !a.resumeUnsupported,
		Capture:         a.available && a.mode == AdapterModeCapture && !a.captureUnsupported,
		PreSpawnAcquire: a.available && a.preSpawnAcquire, Reason: a.reason,
	}
}

// Resume input validation failures must not be mistaken for a stale conversation.
func TestReconcileInvalidResumeInputRefusesFreshFallback(t *testing.T) {
	for _, test := range []struct {
		name        string
		resumeInput *InitialInputRequest
		saved       bool
	}{
		{name: "leading at sign", saved: true, resumeInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "@secret.txt", SHA256: initialInputDigest("@secret.txt")}},
		{name: "digest does not match edited text", saved: true, resumeInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "edited", SHA256: initialInputDigest("previous")}},
		{name: "no saved conversation", resumeInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "@secret.txt", SHA256: initialInputDigest("@secret.txt")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			_, executable := testExecutable(t, PiProvider)
			req.Config.Agents = []ProjectAgentConfig{{
				Handle: "pi", Adapter: executable, Command: []string{executable}, ResumePolicy: ResumeEnabled,
				InitialInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "mint prompt", SHA256: initialInputDigest("mint prompt")},
				ResumeInput:  test.resumeInput,
			}}
			req.Adapters = map[string]HarnessAdapter{executable: piReconcileAdapter{NewPiAdapter(executable)}}
			req.AllowFreshFallback = true
			if test.saved {
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: "pi", State: CaptureReady,
					Identity: ConversationIdentity{Provider: PiProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
				})
			}
			result, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			if result.AggregateCode != 6 || result.Agents[0].Reason != "invalid_resume_input" ||
				result.Agents[0].ConversationDisposition != DispositionActionRequired || backend.creates != 0 {
				t.Fatalf("invalid resume input result = %#v, creates = %d", result, backend.creates)
			}
		})
	}
}

func TestReconcileKeepsLivePiWithoutReinjectingInputs(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectPresent}
	req := reconcileFixture(t, backend)
	_, executable := testExecutable(t, PiProvider)
	req.Config.Agents = []ProjectAgentConfig{{
		Handle: "pi", Adapter: executable, Command: []string{executable}, ResumePolicy: ResumeEnabled,
		InitialInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "mint prompt", SHA256: initialInputDigest("mint prompt")},
		ResumeInput:  &InitialInputRequest{Kind: InitialInputArgument, Value: "resume prompt", SHA256: initialInputDigest("resume prompt")},
	}}
	req.Adapters = map[string]HarnessAdapter{executable: piReconcileAdapter{NewPiAdapter(executable)}}
	writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "pi", State: CaptureReady,
		Identity: ConversationIdentity{Provider: PiProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
	})
	for pass := 1; pass <= 2; pass++ {
		result, err := Reconcile(req)
		if err != nil || result.Outcome != OutcomeAttached || backend.creates != 0 {
			t.Fatalf("pass %d result = %#v, creates = %d, err = %v", pass, result, backend.creates, err)
		}
	}
}

func TestReconcileCursorPreSpawnLeavesPendingConversationForWrapper(t *testing.T) {
	backend := &reconcileBackend{name: "cursor-test"}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].Adapter = CursorProvider
	req.Config.Agents[0].Command = []string{CursorProvider}
	req.Adapters = map[string]HarnessAdapter{CursorProvider: reconcileAdapter{
		name: CursorProvider, mode: AdapterModeCapture, available: true, preSpawnAcquire: true,
	}}
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("Cursor reconcile = %#v, %v", result, err)
	}
	record, err := LoadConversation(req.Root, "claude")
	if err != nil || record.State != CapturePending || record.ExecutionEvidence != nil || record.ProviderVersion != cursorCaptureVersion {
		t.Fatalf("pending Cursor conversation = %#v, %v", record, err)
	}
	ticket, err := LoadExecutionTicket(req.Root, "claude")
	if err != nil || !ticket.PreSpawnAcquire || ticket.State != ExecutionPending || ticket.Backend != backend.name ||
		ticket.Profile != backend.Detect().Profile.Identity() || len(ticket.DynamicArgv) != 1 {
		t.Fatalf("pending Cursor ticket = %#v, %v", ticket, err)
	}
}

// Review finding on #2997: the ticket of a resumed Cursor seat had no backend, so
// the replacement that launch named always refused it.
func TestReconcileResumedCursorTicketMatchesItsBinding(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].Adapter = CursorProvider
	req.Config.Agents[0].Command = []string{CursorProvider}
	req.Adapters = map[string]HarnessAdapter{CursorProvider: reconcileAdapter{
		name: CursorProvider, mode: AdapterModeCapture, available: true, preSpawnAcquire: true,
	}}
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady,
		Identity: ConversationIdentity{Provider: CursorProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
	})
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated || result.Agents[0].ConversationDisposition != DispositionResumed {
		t.Fatalf("Cursor resume = %#v, %v", result, err)
	}
	ticket, err := LoadExecutionTicket(req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateSeatTicketForBinding(req.Root, binding, ResourceIdentity{OpaqueID: tmuxPaneResource("%1"), Agent: "claude"}, ticket); err != nil {
		t.Fatalf("replacement refuses the resumed seat: %v", err)
	}
}

func (a reconcileAdapter) PlanFresh(req PlanRequest) (AgentPlan, error) {
	if a.name == CodexProvider && a.mode == AdapterModeCapture {
		notify, err := codexNotifyOverride(req)
		if err != nil {
			return AgentPlan{}, err
		}
		plan := AgentPlan{
			Handle: req.Handle, Provider: a.name, Argv: []string{"/usr/bin/true", "-c", notify}, Cwd: req.Cwd,
			AdapterMode: a.mode, ResumePolicy: req.ResumePolicy, LaunchNonce: req.LaunchNonce,
		}
		return plan, plan.Validate()
	}
	if a.preSpawnAcquire {
		plan := AgentPlan{
			Handle: req.Handle, Provider: a.name, Argv: []string{"/usr/bin/true", "--resume", preSpawnConversationPlaceholder}, Cwd: req.Cwd,
			AdapterMode: a.mode, ResumePolicy: req.ResumePolicy, LaunchNonce: req.LaunchNonce, PreSpawnAcquire: true,
			DynamicArgv: []DynamicArg{{Index: 2, Kind: DynamicArgConversationID}},
		}
		return plan, plan.Validate()
	}
	plan := AgentPlan{
		Handle: req.Handle, Provider: a.name, Argv: []string{"/usr/bin/true", req.LaunchNonce}, Cwd: req.Cwd,
		AdapterMode: a.mode, ResumePolicy: req.ResumePolicy, LaunchNonce: req.LaunchNonce,
		DynamicArgv: []DynamicArg{{Index: 1, Kind: DynamicArgLaunchNonce}},
	}
	if a.mode == AdapterModeMint {
		plan.ConversationID = req.LaunchNonce
	}
	return plan, plan.Validate()
}
func (a reconcileAdapter) PlanResume(req ResumeRequest) (AgentPlan, error) {
	if a.name == CodexProvider && a.mode == AdapterModeCapture {
		notify, err := codexNotifyOverride(req.PlanRequest)
		if err != nil {
			return AgentPlan{}, err
		}
		plan := AgentPlan{
			Handle: req.Handle, Provider: a.name, Argv: []string{"/usr/bin/true", "resume", "-c", notify, req.Conversation.ID}, Cwd: req.Cwd,
			AdapterMode: a.mode, ResumePolicy: ResumeEnabled, LaunchNonce: req.LaunchNonce, ConversationID: req.Conversation.ID,
			DynamicArgv: []DynamicArg{{Index: 4, Kind: DynamicArgConversationID}},
		}
		return plan, plan.Validate()
	}
	plan := AgentPlan{
		Handle: req.Handle, Provider: a.name, Argv: []string{"/usr/bin/true", req.Conversation.ID}, Cwd: req.Cwd,
		AdapterMode: a.mode, ResumePolicy: ResumeEnabled, LaunchNonce: req.LaunchNonce,
		ConversationID: req.Conversation.ID,
		DynamicArgv:    []DynamicArg{{Index: 1, Kind: DynamicArgConversationID}},
	}
	return plan, plan.Validate()
}
func (a reconcileAdapter) CaptureIdentity(request CaptureRequest) CaptureResult {
	if a.mode == AdapterModeCapture {
		if a.captureDegraded {
			return CaptureResult{State: CaptureStale, Degraded: true, Reason: CaptureReasonEvidenceMissing}
		}
		return captureCodexIdentity(request)
	}
	return CaptureResult{State: CaptureUnsupported, Reason: CaptureReasonAdapterMintsIdentity}
}

type reconcileBackend struct {
	mu                        sync.Mutex
	name                      string
	inspect                   InspectStatus
	creates                   int
	closes                    int
	focuses                   int
	focusEvidence             string
	focusInteractive          bool
	focusITermTab             bool
	createGate                chan struct{}
	createStart               chan struct{}
	invalidBind               bool
	reclaims                  int
	resourceUp                bool
	reclaimAs                 ReclaimStatus
	reclaimList               []ResourceIdentity
	reclaimFlip               bool
	createErr                 error
	definiteErr               bool
	leaveJournalOnCreateError bool
	closeErr                  error
	focusErr                  error
	joined                    bool
	joinBindingSeen           bool
	planNonce                 string
	planHandles               []string
	persistCandidate          bool
	createCheck               func(CreateRequest) error
	afterCreate               func(CreateRequest)
}

func (b *reconcileBackend) Detect() DetectResult {
	profile := Profile{Backend: b.name, Platform: "test", VersionRange: "*", Version: 1, Capabilities: []Capability{CapCreate, CapInspect, CapClose, CapFocus, CapReclaim}}
	return DetectResult{
		Available: true, Profile: profile, Effective: profile.Capabilities,
		HostIdentity: "host:test", InstanceIdentity: "instance:test",
	}
}
func (b *reconcileBackend) Create(req CreateRequest) (CreateResult, error) {
	b.mu.Lock()
	b.creates++
	createErr, definiteErr, leaveJournal := b.createErr, b.definiteErr, b.leaveJournalOnCreateError
	b.joinBindingSeen = req.JoinBinding != nil
	if createErr != nil {
		b.mu.Unlock()
		if leaveJournal {
			if err := os.WriteFile(JournalPath(req.Root.Base()), []byte("join-create-error-sentinel"), 0o600); err != nil {
				return CreateResult{}, errors.Join(createErr, err)
			}
		}
		if definiteErr {
			return CreateResult{}, &DefinitePreCreateError{Err: createErr}
		}
		return CreateResult{}, createErr
	}
	if b.createCheck != nil {
		if err := b.createCheck(req); err != nil {
			b.mu.Unlock()
			return CreateResult{}, err
		}
	}
	b.resourceUp = true
	b.joined = req.JoinBinding != nil
	b.planHandles = make([]string, 0, len(req.Plan.Agents))
	for _, agent := range req.Plan.Agents {
		b.planHandles = append(b.planHandles, agent.Handle)
	}
	if len(req.Plan.Agents) > 0 {
		b.planNonce = req.Plan.Agents[0].LaunchNonce
	}
	b.mu.Unlock()
	if b.createStart != nil {
		select {
		case b.createStart <- struct{}{}:
		default:
		}
	}
	if b.createGate != nil {
		<-b.createGate
	}
	bindingNonce := req.Plan.Agents[0].LaunchNonce
	if req.JoinBinding != nil {
		bindingNonce = req.JoinBinding.LaunchNonce
	}
	result := CreateResult{Outcome: OutcomeCreated, Profile: b.Detect().Profile.Identity(), Binding: BindingRecord{
		Version: BindingVersion, Backend: b.name, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: b.Detect().Profile.Identity(), LaunchNonce: bindingNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: "resource:test"}}},
	}}
	if req.Placement != nil {
		result.Binding.Placement = PlacementPreview{Effective: *req.Placement}
	}
	if b.invalidBind {
		result.Binding.Resources.Version = 0
	}
	if b.persistCandidate && req.PersistCandidate != nil {
		if err := req.PersistCandidate(result.Binding); err != nil {
			return CreateResult{}, err
		}
	}
	if b.afterCreate != nil {
		b.afterCreate(req)
	}
	return result, nil
}
func (b *reconcileBackend) Inspect(InspectRequest) (InspectResult, error) {
	return InspectResult{Status: b.inspect, Evidence: "test evidence", ActionRequired: b.inspect == InspectUnknown}, nil
}
func (b *reconcileBackend) Close(CloseRequest) (CloseResult, error) {
	b.mu.Lock()
	b.closes++
	err := b.closeErr
	b.mu.Unlock()
	if err != nil {
		return CloseResult{}, err
	}
	return CloseResult{Outcome: Outcome("closed")}, nil
}
func (b *reconcileBackend) Focus(req FocusRequest) (FocusResult, error) {
	b.mu.Lock()
	b.focuses++
	b.focusInteractive = req.Interactive
	b.focusITermTab = req.ITermTab
	err := b.focusErr
	b.mu.Unlock()
	if err != nil {
		return FocusResult{}, err
	}
	return FocusResult{Outcome: OutcomeAttached, Evidence: b.focusEvidence}, nil
}
func (b *reconcileBackend) Reclaim(req ReclaimRequest) (ReclaimResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reclaims++
	if b.reclaimAs != "" && b.reclaimAs != ReclaimAdoptable {
		return ReclaimResult{
			Status: b.reclaimAs, Evidence: "test classified recovery",
			Resources: slices.Clone(b.reclaimList),
		}, nil
	}
	if !b.resourceUp {
		return ReclaimResult{Status: ReclaimAbsent, Evidence: "test resource absent"}, nil
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: b.name, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: b.Detect().Profile.Identity(), LaunchNonce: req.Journal.LaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: "resource:test"}}},
	}
	result := ReclaimResult{
		Status: ReclaimAdoptable, Evidence: "test name and nonce match", Binding: binding,
		Resources: slices.Clone(binding.Resources.Resources),
	}
	if b.reclaimFlip && b.reclaims > 1 {
		result.Binding.Resources.Resources[0].OpaqueID = "resource:replacement"
		result.Resources = slices.Clone(result.Binding.Resources.Resources)
	}
	return result, nil
}

// agent-message-queue-8x8e / installed acceptance on 2026-12-09 reported an ended
// confirmation reader as an unreadable trust store.
func TestReconcileTrustConfirmationUnavailable(t *testing.T) {
	for _, test := range []struct {
		name       string
		unreadable bool
		want       string
	}{
		{name: "confirmation EOF", want: "trust_confirmation_unavailable"},
		{name: "trust store unreadable", unreadable: true, want: "trust_state_unreadable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := reconcileFixture(t, &reconcileBackend{name: "test", inspect: InspectAbsent})
			req.ConfirmTrust = func(Plan, string) (bool, error) {
				t.Fatal("confirmation was offered despite an unreadable trust store")
				return false, nil
			}
			if test.unreadable {
				if err := os.MkdirAll(req.TrustStore.dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(req.TrustStore.Path(), []byte("not json\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				req.ConfirmTrust = func(Plan, string) (bool, error) { return false, errors.New("read launch confirmation: EOF") }
			}
			result, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			if result.AggregateCode != 6 || len(result.Agents) != 1 || result.Agents[0].Reason != test.want {
				t.Fatalf("result = %#v, want per-seat reason %s", result, test.want)
			}
			if test.unreadable && result.Remedy != "" {
				t.Fatalf("unreadable remedy = %q", result.Remedy)
			}
			if !test.unreadable && !strings.Contains(result.Remedy, "from an owner terminal") {
				t.Fatalf("confirmation remedy = %q", result.Remedy)
			}
		})
	}
}

func reconcileFixture(t *testing.T, backend Backend) ReconcileRequest {
	t.Helper()
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, root := harnessRoot(t)
	store, err := OpenTrustStore(t.TempDir(), project)
	if err != nil {
		t.Fatal(err)
	}
	backendName := backend.Detect().Profile.Backend
	return ReconcileRequest{
		ProjectRoot: project, Session: "collab", Root: root,
		Config: ProjectConfig{Schema: ProjectConfigSchema, DefaultSession: "collab", Layout: LayoutIntent{Type: LayoutColumns}, Agents: []ProjectAgentConfig{
			{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		}},
		Launcher: backendName, Preferences: []string{backendName}, Backends: map[string]Backend{backendName: backend},
		Adapters:   map[string]HarnessAdapter{"claude": reconcileAdapter{name: "claude", mode: AdapterModeMint, available: true}},
		TrustStore: store, ConfirmTrust: func(Plan, string) (bool, error) { return true, nil }, HostIdentity: "host:test",
	}
}

func TestReconcileMapsDeclaredReservation(t *testing.T) {
	req := reconcileFixture(t, &reconcileBackend{name: "test"})
	basePath := filepath.Dir(req.Root.Base())
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		t.Fatal(err)
	}
	rootName := filepath.Base(req.Root.Base())
	if err := WriteDeclaredReservation(base, rootName); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	want := "session " + rootName + " is reserved by a declared team; launch into a new session"
	if result.Outcome != OutcomeActionRequired || result.Reason != want || result.AggregateCode != 6 {
		t.Fatalf("declared reservation Reconcile = %#v", result)
	}
	for _, agent := range result.Agents {
		if agent.Code != 6 || agent.Reason != "session_declared" {
			t.Fatalf("declared reservation agent = %#v", agent)
		}
	}
}

func writeReconcileBinding(t *testing.T, req ReconcileRequest, backend *reconcileBackend, profile string) {
	t.Helper()
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	record := BindingRecord{
		Version: BindingVersion, Backend: backend.name, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: profile, LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: "resource:test"}}},
	}
	if err := WriteBinding(req.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildReconcilePlanCarriesAndBackfillsLaunchFacts(t *testing.T) {
	for _, test := range []struct {
		name    string
		resumed bool
		role    string
		model   string
	}{
		{name: "fresh with role and model", role: "lead", model: "opus"},
		{name: "resume backfills facts without role or model", resumed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "test"}
			req := reconcileFixture(t, backend)
			if test.resumed {
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: "claude", State: CaptureReady, LaunchNonce: testLaunchNonce,
					Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
					ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
				})
			}
			req.Config.Agents[0].Role = test.role
			if test.model != "" {
				req.Config.Agents[0].Command = []string{"claude", "--model", test.model}
			}
			planned, err := buildReconcilePlan(req, testLaunchNonce, &ReconcileResult{})
			if err != nil {
				t.Fatal(err)
			}
			var want *agentidentity.LaunchFacts
			if test.role != "" || test.model != "" {
				want = &agentidentity.LaunchFacts{Role: test.role, Model: test.model}
			}
			if len(planned) != 1 || !reflect.DeepEqual(planned[0].launch, want) {
				t.Fatalf("planned launch facts = %+v, want %+v", planned, want)
			}
			if planned[0].plan.Cwd == "" {
				t.Fatalf("managed launch has no existing ticket cwd: %+v", planned[0].plan)
			}
			if test.resumed && (planned[0].write || planned[0].record.Identity.ID != testConversationID) {
				t.Fatalf("launch metadata changed resumed conversation handling: %+v", planned[0])
			}
			amqPath, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ticket, err := plannedExecutionTicket(req, planned[0], amqPath, backend.name, backend.Detect().Profile.Identity())
			if err != nil || !reflect.DeepEqual(ticket.Launch, want) {
				t.Fatalf("execution ticket launch = %+v, err = %v", ticket.Launch, err)
			}
			journal := LaunchJournal{
				Plan:          Plan{Agents: []AgentPlan{planned[0].plan}},
				Agents:        []AgentReconcileResult{{Handle: "claude", ConversationDisposition: DispositionFresh}},
				Conversations: []ConversationRecord{planned[0].record},
			}
			replayed, err := plannedFromJournal(req, journal, &ReconcileResult{})
			if err != nil || len(replayed) != 1 || !reflect.DeepEqual(replayed[0].launch, want) {
				t.Fatalf("journal replay launch = %+v, want %+v, err = %v", replayed, want, err)
			}
		})
	}
}

func writeReconcileConversation(t *testing.T, req ReconcileRequest, record ConversationRecord) {
	t.Helper()
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(record.Handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(req.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func reconcileExecutionEvidence(backend *reconcileBackend, nonce string) *ConversationExecutionEvidence {
	return &ConversationExecutionEvidence{
		Backend: backend.name, Profile: backend.Detect().Profile.Identity(), Outcome: OutcomeCreated,
		LaunchNonce: nonce, ConversationID: testConversationID,
	}
}

func TestReconcileInspectUnknownMakesZeroBackendMutations(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectUnknown}
	req := reconcileFixture(t, backend)
	writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || result.Reason != "inspect_unknown" || backend.creates != 0 || backend.closes != 0 {
		t.Fatalf("result=%#v creates=%d closes=%d", result, backend.creates, backend.closes)
	}
}

func TestReconcilePiResumeInputRequiresSavedConversation(t *testing.T) {
	for _, test := range []struct {
		name      string
		saved     bool
		want      string
		wantStart ConversationDisposition
	}{
		{name: "mint uses initial input", want: "mint prompt", wantStart: DispositionFresh},
		{name: "saved conversation uses resume input", saved: true, want: "resume prompt", wantStart: DispositionResumed},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			_, executable := testExecutable(t, PiProvider)
			req.Config.Agents = []ProjectAgentConfig{{
				Handle: "pi", Adapter: executable, Command: []string{executable}, ResumePolicy: ResumeEnabled,
				InitialInput: &InitialInputRequest{Kind: InitialInputArgument, Value: "mint prompt", SHA256: initialInputDigest("mint prompt")},
				ResumeInput:  &InitialInputRequest{Kind: InitialInputArgument, Value: "resume prompt", SHA256: initialInputDigest("resume prompt")},
			}}
			req.Adapters = map[string]HarnessAdapter{executable: piReconcileAdapter{NewPiAdapter(executable)}}
			if test.saved {
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: "pi", State: CaptureReady,
					Identity: ConversationIdentity{Provider: PiProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
				})
			}
			result, err := Reconcile(req)
			if err != nil || result.AggregateCode != 0 || result.Plan == nil || len(result.Plan.Agents) != 1 {
				t.Fatalf("reconcile = %#v, %v", result, err)
			}
			row := result.Agents[0]
			plan := result.Plan.Agents[0]
			if row.ConversationDisposition != test.wantStart {
				t.Fatalf("start mode = %q, want %q", row.ConversationDisposition, test.wantStart)
			}
			if test.saved && plan.ConversationID != testConversationID || !test.saved && plan.ConversationID == testConversationID {
				t.Fatalf("conversation ID = %q, saved = %t", plan.ConversationID, test.saved)
			}
			if len(plan.Argv) == 0 || plan.Argv[len(plan.Argv)-1] != test.want {
				t.Fatalf("argv = %q, want final input %q", plan.Argv, test.want)
			}
		})
	}
}

func TestReconcilePresentCompatibleAttachesWithoutCreate(t *testing.T) {
	// A run shares one terminal fact and the tab opt-in; the CLI owns them and every backend Focus receives them.
	for _, on := range []bool{false, true} {
		backend := &reconcileBackend{name: "test", inspect: InspectPresent, focusEvidence: "focus guidance"}
		req := reconcileFixture(t, backend)
		writeReconcileConversation(t, req, ConversationRecord{
			Version: ConversationVersion, Handle: "claude", State: CaptureReady,
			Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
			ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
		})
		writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
		req.Interactive, req.ITermTab = on, on
		result, err := Reconcile(req)
		if err != nil {
			t.Fatal(err)
		}
		if result.AggregateCode != 0 || result.Outcome != OutcomeAttached || backend.creates != 0 || backend.closes != 0 || backend.focuses != 1 || backend.focusInteractive != on || backend.focusITermTab != on || result.Evidence != "focus guidance" {
			t.Fatalf("on=%t result=%#v creates=%d closes=%d focuses=%d", on, result, backend.creates, backend.closes, backend.focuses)
		}
	}
}

// Review finding on #2997: after a failed replacement was settled, its seat had no
// terminal, and launch still attached and called it resumed.
func TestReconcileDoesNotAttachWithoutSettledSeat(t *testing.T) {
	for _, test := range []struct {
		name, backend, want string
		ended               map[string]programEnd
	}{
		{name: "layout takes a new seat", backend: LauncherTMux, want: "the running layout has no seat for codex; to keep its live seats and open the missing ones, run amq launch --session collab --on-live keep"},
		{name: "layout takes no new seat", backend: LauncherCMux, want: "the running layout has no seat for codex and cannot open it next to its live seats; end the other agents of the session, then run amq launch close --session collab && amq launch --session collab --launcher cmux"},
		// Review finding: beside an ended seat the settled one was still called resumed.
		{name: "another seat ended", backend: LauncherTMux, want: "correct the cause; claude starts with its saved conversation; then run cd PROJECT && amq launch close --session collab && amq launch --session collab --launcher tmux",
			ended: map[string]programEnd{tmuxPaneResource("%1"): {cause: "pane %1 is gone"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := endedProgramBackend{&reconcileBackend{name: test.backend, inspect: InspectPresent}, test.ended}
			req := reconcileFixture(t, backend)
			req.TrustDeclaration = true
			req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
			for _, agent := range req.Config.Agents {
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: agent.Handle, State: CaptureReady,
					Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(backend.reconcileBackend, testLaunchNonce),
				})
			}
			lease, err := AcquireLease(req.Root, testLaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteBinding(req.Root, lease, BindingRecord{
				Version: BindingVersion, Backend: test.backend, HostIdentity: "host:test", InstanceIdentity: "instance:test",
				Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
				Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: tmuxPaneResource("%1"), Agent: "claude"}}},
			}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			preview := req
			preview.DryRun = true
			for _, request := range []ReconcileRequest{req, preview} {
				result, err := Reconcile(request)
				if err != nil {
					t.Fatal(err)
				}
				if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || backend.focuses != 0 ||
					result.Remedy != strings.ReplaceAll(test.want, "PROJECT", shellQuote(req.ProjectRoot)) || result.Agents[1].ConversationDisposition != DispositionNotAttempted {
					t.Errorf("dry-run %v = %+v, focuses=%d", request.DryRun, result, backend.focuses)
				}
			}
		})
	}
}

func TestReconcileOnLiveKeepJoinWritesTicketsUnderLeaseNonce(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectPresent}
	req := reconcileFixture(t, backend)
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{
		Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh,
	})
	req.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: "resource:claude", Agent: "claude"},
		}},
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	held, err := AcquireLease(req.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	req.HeldLease = held
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("join result=%#v", result)
	}
	if backend.creates != 1 || !backend.joined {
		t.Fatalf("join create=%d joined=%v", backend.creates, backend.joined)
	}
	if backend.planNonce != held.LaunchNonce() {
		t.Fatalf("join plan nonce=%s lease=%s", backend.planNonce, held.LaunchNonce())
	}
	ticket, err := LoadExecutionTicket(req.Root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.LaunchNonce != held.LaunchNonce() {
		t.Fatalf("created ticket nonce=%s lease=%s", ticket.LaunchNonce, held.LaunchNonce())
	}
	if _, err := LoadExecutionTicket(req.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kept seat wrote an execution ticket: %v", err)
	}
	published, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if published.LaunchNonce != testLaunchNonce {
		t.Fatalf("join rebound generation to %s", published.LaunchNonce)
	}
	// Regression: observed on a live tmux server, close and the seat commands
	// refused the joined seat because its ticket named only its own launch.
	joined := ResourceIdentity{OpaqueID: tmuxPaneResource("%2"), Agent: "codex"}
	target := LayoutCloseTarget{Handle: "codex", Resource: joined.OpaqueID}
	if reason, err := (LayoutCloseRequest{Root: req.Root}).checkSeat(published, target, false); err != nil {
		t.Fatalf("close joined seat = %s, %v", reason, err)
	}
	if err := validateSeatTicketForBinding(req.Root, published, joined, ticket); err != nil {
		t.Fatalf("seat command on joined seat = %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
}

// Review finding: a join called a kept seat resumed and exited 0, although the
// program of that seat had ended.
func TestReconcileJoinReportsEndedKeptSeat(t *testing.T) {
	pane := tmuxPaneResource("%1")
	backend := endedProgramBackend{&reconcileBackend{name: LauncherTMux, inspect: InspectPresent}, map[string]programEnd{pane: {cause: "the program in pane %1 ended"}}}
	req := reconcileFixture(t, backend)
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh})
	req.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(req.Root, lease, BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: pane, Agent: "claude"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	preview := req
	preview.DryRun = true
	untrusted, err := Reconcile(preview)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.TrustStore.Replace(TrustRecord{SemanticDigest: untrusted.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	previewed, err := Reconcile(preview)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(joined.ExecutionReport.Seats, func(seat ExecutionSeat) bool { return seat.Handle == "claude" && seat.ended.cause != "" }) {
		t.Errorf("report = %+v, want the end of claude", joined.ExecutionReport.Seats)
	}
	if len(joined.Seats) != 2 || joined.Seats[0].Decision != SeatRefused || joined.Seats[1].Decision != SeatCreated {
		t.Errorf("seats = %+v, want claude refused and codex created", joined.Seats)
	}
	if previewed.AggregateCode != 6 || previewed.Outcome != OutcomeWouldCreate || previewed.Restart == nil || !slices.Equal(previewed.Restart.Handles, []string{"claude"}) {
		t.Errorf("preview = %+v, want exit 6 and the command for claude", previewed)
	}
}

func TestReconcileUncertainCloseAndFocusActionRequired(t *testing.T) {
	for _, operation := range []string{"close", "focus"} {
		t.Run(operation, func(t *testing.T) {
			old := &reconcileBackend{name: "old", inspect: InspectPresent}
			backend := &reconcileBackend{name: "new", inspect: InspectPresent}
			req := reconcileFixture(t, backend)
			req.Backends["old"] = old
			req.Launcher = backend.name
			writeReconcileBinding(t, req, old, old.Detect().Profile.Identity())
			failure := errors.New(operation + " reply lost")
			result := ReconcileResult{Session: req.Session, Agents: []AgentReconcileResult{{Handle: "claude", ConversationDisposition: DispositionFresh}}}
			var err error
			if operation == "close" {
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: "claude", State: CaptureReady,
					Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(old, testLaunchNonce),
				})
				result, err = Reconcile(func() ReconcileRequest {
					req.Rebind = true
					req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindClose, true, nil }
					old.closeErr = failure
					return req
				}())
			} else {
				// The direct focus result used to come back as a general Go error,
				// leaving the CLI to disclose an exit 1 on an uncertain reply.
				old.focusErr = failure
				req.Launcher = "old"
				plan := AgentPlan{Handle: "claude", LaunchNonce: testLaunchNonce, Argv: []string{"provider"}}
				binding, loadErr := LoadBinding(req.Root)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				_, _, _, _, err = chooseReconcileBackend(&req, nil, []plannedAgent{{plan: plan, write: true, index: 0}}, binding, true, false, true, &result, new(bool))
			}
			if operation == "focus" && err != nil {
				t.Fatalf("focus returned general error instead of structured action required: %v", err)
			}
			if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || result.Reason != failure.Error() || result.Agents[0].Reason != "backend_reconciliation_failed" || result.Agents[0].Code != 6 {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			if operation == "focus" {
				// The focus was asked to change the backend. Its failure retains the
				// planned conversation disposition, unlike a pre-mutation refusal.
				writeReconcileConversation(t, req, ConversationRecord{
					Version: ConversationVersion, Handle: "claude", State: CaptureReady,
					Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
					ExecutionEvidence: reconcileExecutionEvidence(old, testLaunchNonce),
				})
				result, err = Reconcile(req)
				if err != nil || len(result.Agents) != 1 || result.Agents[0].ConversationDisposition != DispositionResumed {
					t.Fatalf("focused failure rows=%#v err=%v", result.Agents, err)
				}
			}
			wantFocus := 1
			if operation == "focus" {
				wantFocus = 2
			}
			binding, err := LoadBinding(req.Root)
			if err != nil || binding.Backend != "old" || binding.LaunchNonce != testLaunchNonce || backend.creates != 0 || (operation == "close" && old.closes != 1) || (operation == "focus" && old.focuses != wantFocus) {
				t.Fatalf("binding=%#v creates=%d old closes=%d focuses=%d err=%v", binding, backend.creates, old.closes, old.focuses, err)
			}
		})
	}
}

func TestReconcileForeignBindingRequiresLeaveRebind(t *testing.T) {
	old := &reconcileBackend{name: "old", inspect: InspectPresent}
	newBackend := &reconcileBackend{name: "new", inspect: InspectAbsent}
	req := reconcileFixture(t, newBackend)
	req.Backends["old"] = old
	req.Launcher = "new"
	writeReconcileBinding(t, req, old, old.Detect().Profile.Identity())
	record, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	record.HostIdentity = "host:foreign"
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(req.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	_ = lease.Release()
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || newBackend.creates != 0 || old.closes != 0 {
		t.Fatalf("blocked foreign result=%#v", result)
	}
	req.Rebind = true
	req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindLeave, true, nil }
	result, err = Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 || newBackend.creates != 1 || old.closes != 0 {
		t.Fatalf("leave rebind result=%#v creates=%d closes=%d", result, newBackend.creates, old.closes)
	}
}

// agent-message-queue-knmm / gate review of PR 1879:
// refused foreign rows must not claim a resume was attempted.
func TestReconcileForeignBindingReportsBothResumableSeatsNotAttempted(t *testing.T) {
	old := &reconcileBackend{name: "old", inspect: InspectPresent}
	newBackend := &reconcileBackend{name: "new", inspect: InspectAbsent}
	req := twoClaudeSeats(t)
	req.Backends = map[string]Backend{old.name: old, newBackend.name: newBackend}
	req.Launcher = newBackend.name
	writeReconcileBinding(t, req, old, old.Detect().Profile.Identity())
	for i, handle := range []string{"lead", "ops"} {
		conversationID := testConversationID
		if i == 1 {
			conversationID = "127111e6-636d-4ed0-b2c0-ed04a024c821"
		}
		writeReconcileConversation(t, req, ConversationRecord{
			Version: ConversationVersion, Handle: handle, State: CaptureReady,
			Identity: ConversationIdentity{Provider: ClaudeProvider, ID: conversationID}, LaunchNonce: testLaunchNonce,
			ExecutionEvidence: func() *ConversationExecutionEvidence {
				evidence := reconcileExecutionEvidence(old, testLaunchNonce)
				evidence.ConversationID = conversationID
				return evidence
			}(),
		})
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding.InstanceIdentity = "instance:foreign"
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || result.Reason != "foreign_binding" || len(result.Agents) != 2 {
		t.Fatalf("foreign refusal=%#v", result)
	}
	for _, agent := range result.Agents {
		if agent.Code != 6 || agent.Reason != "foreign_binding" || agent.ConversationDisposition != DispositionNotAttempted {
			t.Errorf("unattempted foreign-binding row=%#v", agent)
		}
	}
	// agent-message-queue-cxgm.4: only the terminal server differs here.
	if !strings.Contains(result.Remedy, `the old server of this session was restarted or replaced on this host (recorded as "instance:foreign", now `) || strings.Contains(result.Remedy, "another host") ||
		!strings.HasSuffix(result.Remedy, "amq launch --session collab --launcher new --rebind --resume-only") {
		t.Fatalf("foreign remedy = %q, want the restarted or replaced server and the way back", result.Remedy)
	}
	preview := req
	preview.DryRun = true
	dry, err := Reconcile(preview)
	if err != nil || dry.Reason != "backend_identity_changed" || dry.Remedy != result.Remedy {
		t.Fatalf("dry run = %s, remedy %q, err %v; apply remedy %q", dry.Reason, dry.Remedy, err, result.Remedy)
	}
	if old.creates != 0 || newBackend.creates != 0 || old.closes != 0 {
		t.Fatalf("foreign refusal mutated backend: old creates=%d new creates=%d closes=%d", old.creates, newBackend.creates, old.closes)
	}
}

func TestReconcileAutoInsideCmuxPrependsCmux(t *testing.T) {
	tmux := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	cmux := &reconcileBackend{name: LauncherCMux, inspect: InspectAbsent}
	req := reconcileFixture(t, tmux)
	req.Backends[LauncherCMux] = cmux
	req.Launcher = LauncherAuto
	req.Preferences = []string{LauncherTMux, LauncherCommands}
	t.Setenv("CMUX_SURFACE_ID", "F901D722-6789-4BBB-9818-C4E97F20BEB3")
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Backend != LauncherCMux || cmux.creates != 1 || tmux.creates != 0 {
		t.Fatalf("inside-cmux selected %#v tmux=%d cmux=%d", result, tmux.creates, cmux.creates)
	}
}

func TestReconcileStaleHandleFailsClosedWhilePeerContinues(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.ResumeOnly = true
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{
		Handle: "peer", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled,
	})
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureStale,
		LaunchNonce: testLaunchNonce, Reason: CaptureReasonEvidenceMissing,
	})
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "peer", State: CaptureReady,
		Identity:          ConversationIdentity{Provider: "claude", ID: testConversationID},
		LaunchNonce:       testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
	})
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || result.Reason != ReasonStaleConversation || backend.creates != 1 || result.Plan == nil || len(result.Plan.Agents) != 1 || result.Plan.Agents[0].Handle != "peer" {
		t.Fatalf("partial stale result=%#v creates=%d", result, backend.creates)
	}
	if result.Agents[0].Reason != "stale_conversation" || result.Agents[1].ConversationDisposition != DispositionResumed {
		t.Fatalf("agent results=%#v", result.Agents)
	}
	// agent-message-queue-5485: live5 exited-before-first-turn refusal omitted the next step.
	command := "cd " + shellQuote(req.ProjectRoot) + " && amq launch --session " + shellQuote(req.Session) + " --launcher test --allow-fresh-fallback"
	want := "seat(s) claude have no saved conversation to resume; if this session's window is open, let the other seats finish their turns and close it; then run " + command + " from a separate terminal: saved seats resume and claude start a new conversation"
	if result.Remedy != want {
		t.Fatalf("remedy=%q want %q", result.Remedy, want)
	}
	// agent-message-queue-5485 gate finding 2: an unbound default-auto all-stale
	// session must not lose the remedy or invent a --launcher argument.
	backend = &reconcileBackend{name: "test", inspect: InspectAbsent}
	autoReq := reconcileFixture(t, backend)
	autoReq.Launcher = LauncherAuto
	autoReq.Config.Agents[0].Adapter = CodexProvider
	autoReq.Config.Agents[0].Command = []string{CodexProvider}
	autoReq.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
	writeReconcileConversation(t, autoReq, ConversationRecord{Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: testLaunchNonce, ProviderVersion: codexCaptureMinimumVersion})
	auto, err := Reconcile(autoReq)
	if err != nil || auto.AggregateCode != 6 || auto.Remedy == "" || strings.Contains(auto.Remedy, "--launcher") {
		t.Fatalf("unbound auto remedy = %q result=%+v err=%v", auto.Remedy, auto, err)
	}
	autoReq.AllowFreshFallback = true
	followed, err := Reconcile(autoReq)
	if err != nil || followed.AggregateCode != 0 || followed.Outcome != OutcomeCreated {
		t.Fatalf("followed auto remedy = %+v err=%v", followed, err)
	}
}

// agent-message-queue-5485: live5/6 fallback with the old window still present had no next step.
func TestNoSavedConversationRemedyMatchesRecoveryMode(t *testing.T) {
	result := ReconcileResult{AggregateCode: 6, Agents: []AgentReconcileResult{{Handle: "codex", ConversationDisposition: DispositionFreshAfterStale, Reason: ReasonStaleConversation}}}
	setNoSavedConversationResultRemedy(&result, t.TempDir(), "collab", LauncherTMux, true)
	if result.Remedy != "amq launch seat replace --session collab --handle codex" {
		t.Fatalf("recovery remedy = %q", result.Remedy)
	}
	result.Remedy = ""
	setNoSavedConversationResultRemedy(&result, t.TempDir(), "collab", LauncherTMux, false)
	if !strings.Contains(result.Remedy, "--allow-fresh-fallback") {
		t.Fatalf("ordinary remedy = %q", result.Remedy)
	}
}

func TestReconcileCreateStaleSeatUsesRelaunchRemedy(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.ResumeOnly = true
	req.Config.RecoverExitedSeats = true
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "peer", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled})
	writeReconcileConversation(t, req, ConversationRecord{Version: ConversationVersion, Handle: "claude", State: CaptureStale, LaunchNonce: testLaunchNonce, Reason: CaptureReasonEvidenceMissing})
	writeReconcileConversation(t, req, ConversationRecord{Version: ConversationVersion, Handle: "peer", State: CaptureReady,
		Identity: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce, ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce)})
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated || result.AggregateCode != 6 || result.Plan == nil || len(result.Plan.Agents) != 1 {
		t.Fatalf("create with stale seat = %+v, %v", result, err)
	}
	if !strings.Contains(result.Remedy, "--allow-fresh-fallback") || strings.Contains(result.Remedy, "seat replace") {
		t.Fatalf("absent-layout remedy = %q", result.Remedy)
	}
}

func TestReconcileCreateAllStaleSeatsUseRelaunchRemedy(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.ResumeOnly = true
	req.Config.RecoverExitedSeats = true
	writeReconcileConversation(t, req, ConversationRecord{Version: ConversationVersion, Handle: "claude", State: CaptureStale, LaunchNonce: testLaunchNonce, Reason: CaptureReasonEvidenceMissing})
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeActionRequired || result.AggregateCode != 6 {
		t.Fatalf("create with all seats stale = %+v, %v", result, err)
	}
	if !strings.Contains(result.Remedy, "--allow-fresh-fallback") || strings.Contains(result.Remedy, "seat replace") {
		t.Fatalf("all-stale absent-layout remedy = %q", result.Remedy)
	}
}

func TestGhosttyReconcileReportsExitedNoTurnCodexRemedy(t *testing.T) {
	pendingFixture := func(t *testing.T) *ghosttyRecoveryFixture {
		f := newGhosttyRecoveryFixture(t, "first", "codex")
		f.request.Config.Agents[1].Adapter = CodexProvider
		f.request.Config.Agents[1].Command = []string{CodexProvider}
		f.request.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
		before, err := LoadConversation(f.request.Root, "codex")
		if err != nil {
			t.Fatal(err)
		}
		writeReconcileConversation(t, f.request, ConversationRecord{Version: ConversationVersion, Handle: "codex", State: CapturePending, LaunchNonce: before.LaunchNonce, ProviderVersion: before.ProviderVersion})
		return f
	}
	f := pendingFixture(t)
	// Preserve the live5 route: the departed provider's terminal is still
	// present even though its saved identity never became resumable. Disabling
	// recovery avoids changing that scenario into the separate live6 candidate.
	f.request.Config.RecoverExitedSeats = false
	attached, err := Reconcile(f.request)
	if err != nil || attached.Outcome != OutcomeAttached || attached.AggregateCode != 6 {
		t.Fatalf("attached stale result = %+v, %v", attached, err)
	}
	if attached.Agents[0].ConversationDisposition != DispositionResumed || attached.Agents[1].Reason != ReasonStaleConversation {
		t.Fatalf("stale rows changed: %+v", attached.Agents)
	}
	command := "cd " + shellQuote(f.request.ProjectRoot) + " && amq launch --session " + shellQuote(f.request.Session) + " --launcher ghostty --allow-fresh-fallback"
	want := "seat(s) codex have no saved conversation to resume; if this session's window is open, let the other seats finish their turns and close it; then run " + command + " from a separate terminal: saved seats resume and codex start a new conversation"
	if attached.Remedy != want {
		t.Fatalf("attached remedy=%q want %q", attached.Remedy, want)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("dispatched before site 3: %v", f.dispatched)
	}

	// The sibling tmux case proved absent after its pane died. Fresh fallback
	// must use the present form, and must not turn this refusal into global fresh.
	f.request.AllowFreshFallback = true
	refused, err := Reconcile(f.request)
	if err != nil || refused.AggregateCode != 6 || refused.Reason != "binding_present_without_resumable_conversation" {
		t.Fatalf("fallback refusal = %+v, %v", refused, err)
	}
	if len(refused.Agents) != 2 || refused.Agents[0].ConversationDisposition != DispositionNotAttempted || refused.Agents[1].ConversationDisposition != DispositionNotAttempted {
		t.Fatalf("fallback rows changed: %+v", refused.Agents)
	}
	if refused.Remedy != want {
		t.Fatalf("present fallback remedy=%q want %q", refused.Remedy, want)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("fallback sent provider input: %v", f.dispatched)
	}

	// A valid saved neighbor admits the recovery path, then the inner
	// complete-fleet rebuild hits the same pre-turn record. Row/reason remain
	// exactly as live6; only the retry remedy must change.
	innerFixture := pendingFixture(t)
	innerFixture.closeSeatTerminal(t, "codex")
	inner, err := Reconcile(innerFixture.request)
	if err != nil || inner.AggregateCode != 6 || inner.Reason != "inspect_unknown" || inner.Evidence != "ghostty recovery requires the complete declared fleet" {
		t.Fatalf("inner refusal = %+v, %v", inner, err)
	}
	expectedRows := []AgentReconcileResult{{
		Handle: "first", Code: 0, ConversationDisposition: DispositionNotAttempted,
	}, {
		Handle: "codex", Code: 6, ConversationDisposition: DispositionActionRequired,
		Reason: "inspect_unknown", DebugDetail: "ghostty recovery requires the complete declared fleet",
	}}
	if !reflect.DeepEqual(inner.Agents, expectedRows) {
		t.Fatalf("live6 rows or unchanged error changed: got %+v; want %+v", inner.Agents, expectedRows)
	}
	innerWant := "amq launch seat replace --session collab --handle codex"
	if inner.Remedy != innerWant {
		t.Fatalf("inner remedy=%q want %q", inner.Remedy, innerWant)
	}
	if len(innerFixture.dispatched) != 0 {
		t.Fatalf("inner refusal dispatched to Ghostty: %v", innerFixture.dispatched)
	}
}

func TestReconcileStaleAllowsExplicitFreshFallback(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.ResumeOnly = true
	req.AllowFreshFallback = true
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureStale,
		LaunchNonce: testLaunchNonce, Reason: CaptureReasonEvidenceMissing,
	})
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 || result.Agents[0].ConversationDisposition != DispositionFreshAfterStale || backend.creates != 1 {
		t.Fatalf("fallback result=%#v", result)
	}
}

func TestReconcileMintStaysPendingUntilAcknowledgedThenResumesExactIdentity(t *testing.T) {
	commands := Commands{}
	req := reconcileFixture(t, commands)
	first, err := Reconcile(req)
	if err != nil || first.Plan == nil {
		t.Fatalf("first result=%#v err=%v", first, err)
	}
	firstID := first.Plan.Agents[0].ConversationID

	managed := &reconcileBackend{name: "managed", inspect: InspectAbsent}
	req.Launcher = managed.name
	req.Preferences = []string{managed.name}
	req.Backends = map[string]Backend{managed.name: managed}
	second, err := Reconcile(req)
	if err != nil || second.AggregateCode != 0 || second.Plan == nil {
		t.Fatalf("second result=%#v err=%v", second, err)
	}
	readyID := second.Plan.Agents[0].ConversationID
	if readyID == firstID || second.Agents[0].Reason != ReasonPriorLaunchNotExecuted || second.Agents[0].ConversationDisposition != DispositionFresh {
		t.Fatalf("second result=%#v, first ID=%q ready ID=%q", second, firstID, readyID)
	}
	record, err := LoadConversation(req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if record.State != CapturePending || record.Identity.ID != "" || record.ExecutionEvidence != nil {
		t.Fatalf("backend creation made conversation resumable: %#v", record)
	}
	ticket, err := LoadExecutionTicket(req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.State != ExecutionPending || ticket.LaunchNonce != readyID {
		t.Fatalf("execution ticket=%#v, want pending generation %q", ticket, readyID)
	}
	if _, err := PrepareExecution(req.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
		ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	}); err != nil {
		t.Fatal(err)
	}
	record, err = LoadConversation(req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	// #1158: the record names the backend that created the pane.
	if record.State != CaptureReady || record.Identity.ID != readyID || record.ExecutionEvidence == nil || record.ExecutionEvidence.Backend != managed.name {
		t.Fatalf("acknowledged record=%#v", record)
	}

	third, err := Reconcile(req)
	if err != nil || third.AggregateCode != 0 || third.Plan == nil {
		t.Fatalf("third result=%#v err=%v", third, err)
	}
	if third.Agents[0].ConversationDisposition != DispositionResumed || third.Plan.Agents[0].ConversationID != readyID {
		t.Fatalf("third result=%#v, want resumed ID %q", third, readyID)
	}
}

func twoClaudeSeats(t *testing.T) ReconcileRequest {
	t.Helper()
	req := reconcileFixture(t, &reconcileBackend{name: "managed", inspect: InspectAbsent})
	_, exe := testExecutable(t, "claude")
	adapter := NewClaudeAdapter(exe)
	adapter.probe = fakeCommandProbe{path: exe, outputs: map[string]string{
		"--version": "2.1.229 (Claude Code)", "--help": "--session-id <uuid> --resume [value]",
	}}
	req.Adapters = map[string]HarnessAdapter{exe: adapter}
	req.Config.Agents = nil
	for _, handle := range []string{"lead", "ops"} {
		req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: handle, Adapter: exe, Command: []string{exe}, Env: map[string]string{"AMQ_SEAT_STATUS": "1"}, ResumePolicy: ResumeEnabled})
	}
	return req
}

// Two Claude seats used the shared launch nonce as their session ID (agent-message-queue-3x9b).
func TestReconcileClaudeSeatsKeepTheirOwnConversation(t *testing.T) {
	req := twoClaudeSeats(t)
	req.AMQPath = fakeHomebrewAMQ(t)
	result, err := Reconcile(req)
	if err != nil || result.Plan == nil || len(result.Plan.Agents) != 2 {
		t.Fatalf("fresh plan: %+v, %v", result, err)
	}
	seats := result.Plan.Agents
	if seats[0].ConversationID == seats[1].ConversationID {
		t.Fatalf("lead and ops share Claude session ID %s", seats[0].ConversationID)
	}
	retry, err := buildReconcilePlan(req, seats[0].LaunchNonce, &ReconcileResult{})
	if err != nil || len(retry) != len(seats) {
		t.Fatalf("retry: %+v, %v", retry, err)
	}
	for i, seat := range seats {
		id := seat.ConversationID
		if !validUUID(id) || retry[i].plan.ConversationID != id || !slices.Equal(seat.Argv[len(seat.Argv)-2:], []string{"--session-id", id}) {
			t.Fatalf("seat %s: argv=%q id=%q retry=%q", seat.Handle, seat.Argv, id, retry[i].plan.ConversationID)
		}
		settings := claudePlanSettings(t, seat)
		if !strings.Contains(settings, `"Notification"`) || claudePlanSettings(t, retry[i].plan) != settings {
			t.Fatalf("seat %s lost the admitted-version settings on retry", seat.Handle)
		}
		ticket, err := LoadExecutionTicket(req.Root, seat.Handle)
		if err != nil || ticket.ConversationID != id || !ticket.IsFreshClaudeLaunch() {
			t.Fatalf("ticket for %s: %+v, %v", seat.Handle, ticket, err)
		}
		_, err = PrepareExecution(req.Root, seat.Handle, ticket.LaunchNonce, ExecutionEnvelope{
			Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
			ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: []string{"AMQ_SEAT_STATUS=1"}, Execution: ticket.Execution,
		})
		if err != nil {
			t.Fatal(err)
		}
		record, err := LoadConversation(req.Root, seat.Handle)
		if err != nil || record.Identity.ID != id || record.State != CaptureReady {
			t.Fatalf("conversation for %s: %+v, %v", seat.Handle, record, err)
		}
	}
}

// A shared legacy Claude ID also blocked an explicit fresh start (3x9b review).
func TestReconcileFreshReplacesSharedClaudeConversations(t *testing.T) {
	req := twoClaudeSeats(t)
	for _, cfg := range req.Config.Agents {
		rec := ConversationRecord{
			Version: ConversationVersion, Handle: cfg.Handle, State: CaptureReady, LaunchNonce: testLaunchNonce,
			Identity: ConversationIdentity{Provider: ClaudeProvider, ID: testLaunchNonce},
			ExecutionEvidence: &ConversationExecutionEvidence{Backend: "managed", Profile: "managed/test/v1",
				Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: testLaunchNonce},
		}
		writeReconcileConversation(t, req, rec)
		// Keep the old inode accessible after the active record is atomically replaced.
		path := filepath.Join(req.Root.Base(), conversationDir, cfg.Handle+".json")
		link := filepath.Join(t.TempDir(), "old.json")
		if err := os.Link(path, link); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(link)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			after, err := os.ReadFile(link)
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("old record for %s changed: %v", cfg.Handle, err)
			}
		})
	}
	req.Fresh = true
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Plan == nil || len(result.Plan.Agents) != 2 {
		t.Fatalf("fresh launch with shared saved ID: agents=%+v err=%v", result.Agents, err)
	}
	first, second := result.Plan.Agents[0], result.Plan.Agents[1]
	if first.ConversationID == testLaunchNonce || second.ConversationID == testLaunchNonce || first.ConversationID == second.ConversationID {
		t.Fatalf("fresh IDs = %s, %s", first.ConversationID, second.ConversationID)
	}
}

func TestReconcileConcurrentLaunchCreatesOnce(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent, createGate: make(chan struct{}), createStart: make(chan struct{}, 1)}
	req := reconcileFixture(t, backend)
	firstDone := make(chan ReconcileResult, 1)
	go func() {
		result, _ := Reconcile(req)
		firstDone <- result
	}()
	<-backend.createStart
	second, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if second.AggregateCode != 6 || backend.creates != 1 {
		t.Fatalf("concurrent result=%#v creates=%d", second, backend.creates)
	}
	close(backend.createGate)
	first := <-firstDone
	if first.AggregateCode != 0 || backend.creates != 1 {
		t.Fatalf("first result=%#v creates=%d", first, backend.creates)
	}
}

func TestReconcileUntrustedAndRosterDriftAreStructured(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.ConfirmTrust = nil
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 6 || backend.creates != 0 {
		t.Fatalf("untrusted result=%#v", result)
	}
	// Keep the documented machine cause in reason; tell a person how to decide in remedy.
	// Review finding: a plain first launch must not recommend --resume-only.
	if result.Reason != "untrusted_config_digest" || result.Remedy != "the launch plan requires the owner's trust confirmation: run amq launch from an owner terminal outside an agent session and confirm it, or pass a trust_exact_subject decision with --apply from that terminal" {
		t.Fatalf("untrusted result=%#v", result)
	}
	req.Adapters["claude"] = reconcileAdapter{name: "claude", mode: AdapterModeMint, reason: "executable_not_found"}
	result, err = Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 0 || result.Outcome != OutcomeNoAction ||
		result.Agents[0].ConversationDisposition != DispositionUnsupported || backend.creates != 0 {
		t.Fatalf("roster drift result=%#v", result)
	}
	req.Adapters["claude"] = reconcileAdapter{
		name: "claude", capabilityProvider: "wrong-provider", mode: AdapterModeMint, available: true,
	}
	result, err = Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.AggregateCode != 1 || result.Outcome == OutcomeNoAction ||
		result.Agents[0].ConversationDisposition != DispositionDegraded || backend.creates != 0 {
		t.Fatalf("degraded result=%#v", result)
	}
}

func TestReconcileManagedCreateCrashMatrixConvergesWithoutDuplicateSpawn(t *testing.T) {
	for _, stage := range []string{
		"journal_written", "backend_created", "journal_created",
		"conversations_written", "binding_written", "journal_cleared",
	} {
		t.Run(stage, func(t *testing.T) {
			backend := &reconcileBackend{name: "test", inspect: InspectPresent}
			req := reconcileFixture(t, backend)
			crash := errors.New("injected crash")
			fired := false
			req.CrashHook = func(got string) error {
				if got == stage && !fired {
					fired = true
					return crash
				}
				return nil
			}
			if _, err := Reconcile(req); !errors.Is(err, crash) {
				t.Fatalf("crash error = %v", err)
			}
			inspection, err := inspectLease(req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if inspection.State != LeaseMissing {
				t.Fatalf("lease after crash = %#v", inspection)
			}

			req.CrashHook = nil
			result, err := Reconcile(req)
			wantCode := 0
			if stage == "journal_cleared" {
				// The binding and pending conversation are durable, but the
				// provider was never acknowledged. Do not expose a resumable
				// conversation or silently start a duplicate.
				wantCode = 6
			}
			if err != nil || result.AggregateCode != wantCode {
				t.Fatalf("recovery result=%#v err=%v", result, err)
			}
			if backend.creates != 1 {
				t.Fatalf("backend creates=%d, want exactly one", backend.creates)
			}
			if _, err := LoadJournal(req.Root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal after recovery: %v", err)
			}
			if _, err := LoadBinding(req.Root); err != nil {
				t.Fatalf("binding after recovery: %v", err)
			}
			record, err := LoadConversation(req.Root, "claude")
			if err != nil || record.State != CapturePending || record.Identity.ID != "" || record.ExecutionEvidence != nil {
				t.Fatalf("conversation after recovery=%#v err=%v, want pending until execution acknowledgement", record, err)
			}
		})
	}
}

func TestReconcileJournalRequiresClassifiedReclaimAndPreservesInventory(t *testing.T) {
	for _, test := range []struct {
		name       string
		wrap       bool
		status     ReclaimStatus
		wantReason string
	}{
		{name: "no_reclaim", wrap: true, wantReason: "launch_recovery_not_supported"},
		{name: "incomplete", status: ReclaimIncomplete, wantReason: "launch_recovery_incomplete"},
		{name: "unknown", status: ReclaimUnknown, wantReason: "launch_recovery_unknown"},
		{name: "foreign", status: ReclaimForeign, wantReason: "launch_recovery_foreign"},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{
				name: "test", inspect: InspectAbsent, reclaimAs: test.status,
				reclaimList: []ResourceIdentity{{OpaqueID: "resource:partial", Agent: "claude"}},
			}
			var selected Backend = backend
			if test.wrap {
				selected = noReclaimBackend{Backend: backend}
			}
			req := reconcileFixture(t, selected)
			crash := errors.New("injected crash")
			req.CrashHook = func(stage string) error {
				if stage == "backend_created" {
					return crash
				}
				return nil
			}
			if _, err := Reconcile(req); !errors.Is(err, crash) {
				t.Fatalf("crash error = %v", err)
			}
			req.CrashHook = nil
			result, err := Reconcile(req)
			if err != nil || result.AggregateCode != 6 || result.Reason != test.wantReason || backend.creates != 1 {
				t.Fatalf("result=%#v creates=%d err=%v", result, backend.creates, err)
			}
			if test.status != "" && (result.Recovery == nil || !slices.Equal(result.Recovery.Resources, backend.reclaimList)) {
				t.Fatalf("recovery report=%#v, want exact inventory %#v", result.Recovery, backend.reclaimList)
			}
			if test.wrap && (len(result.Agents) != 1 || result.Agents[0].ConversationDisposition != DispositionNotAttempted) {
				t.Fatalf("pre-reclaim refusal rows=%#v", result.Agents)
			}
			if _, err := LoadJournal(req.Root); err != nil {
				t.Fatalf("journal was not preserved: %v", err)
			}
			if _, err := LoadBinding(req.Root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery published binding: %v", err)
			}
		})
	}
}

type noReclaimBackend struct{ Backend }

// #1157 live run: `amq launch` resumes a captured Codex seat under a new
// launch nonce and keeps the record's capture nonce, so the receiver reported
// an identity conflict on every resumed turn and never forwarded the notify.
func TestReconcileResumedCodexSeatNotifyIsAlreadyCaptured(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].Adapter = "codex"
	req.Config.Agents[0].Command = []string{"codex"}
	req.Adapters = map[string]HarnessAdapter{"codex": reconcileAdapter{name: "codex", mode: AdapterModeCapture, available: true}}
	codexHome := t.TempDir()
	launchAndNotify := func() CodexNotifyResult {
		t.Helper()
		if result, err := Reconcile(req); err != nil || result.AggregateCode != 0 {
			t.Fatalf("result=%#v err=%v", result, err)
		}
		ticket, err := LoadExecutionTicket(req.Root, "claude")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareExecution(req.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
			Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
			ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
		}); err != nil {
			t.Fatal(err)
		}
		writeCodexRollout(t, codexHome, testConversationID, ticket.Cwd)
		notify, err := RecordCodexNotify(req.Root, "claude", ticket.AMQExecutable, codexHome, codexNotifyTestPayload(testConversationID, ticket.Cwd))
		if err != nil {
			t.Fatalf("notify = %#v, %v", notify, err)
		}
		return notify
	}
	if first := launchAndNotify(); first.ConversationID != testConversationID || first.AlreadyReady {
		t.Fatalf("first notify = %#v", first)
	}
	backend.resourceUp = false
	if resumed := launchAndNotify(); !resumed.AlreadyReady {
		t.Fatalf("resumed notify = %#v", resumed)
	}
}

// #1174 review: a crash after the pending conversation is written leaves the
// journal at created with no binding. The notify can promote the seat before
// recovery runs, and the recovery write must not demote it to pending.
func TestReconcileRecoveryKeepsCodexSeatPromotedAfterCrash(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].Adapter = "codex"
	req.Config.Agents[0].Command = []string{"codex"}
	req.Adapters = map[string]HarnessAdapter{"codex": reconcileAdapter{name: "codex", mode: AdapterModeCapture, available: true}}
	crash := errors.New("injected crash")
	req.CrashHook = func(stage string) error {
		if stage == "conversations_written" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(req); !errors.Is(err, crash) {
		t.Fatalf("crash error = %v", err)
	}
	ticket, err := LoadExecutionTicket(req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareExecution(req.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
		ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	}); err != nil {
		t.Fatal(err)
	}
	codexHome := t.TempDir()
	writeCodexRollout(t, codexHome, testConversationID, ticket.Cwd)
	if _, err := RecordCodexNotify(req.Root, "claude", ticket.AMQExecutable, codexHome, codexNotifyTestPayload(testConversationID, ticket.Cwd)); err != nil {
		t.Fatal(err)
	}
	req.CrashHook = nil
	if result, err := Reconcile(req); err != nil || result.AggregateCode != 0 || backend.creates != 1 {
		t.Fatalf("recovery result=%#v creates=%d err=%v", result, backend.creates, err)
	}
	record, err := LoadConversation(req.Root, "claude")
	if err != nil || record.State != CaptureReady || record.Identity.ID != testConversationID {
		t.Fatalf("record after recovery = %#v, %v", record, err)
	}
}

func TestReconcileCreateFailureClassificationControlsJournalClear(t *testing.T) {
	for _, definite := range []bool{true, false} {
		t.Run(map[bool]string{true: "definite", false: "uncertain"}[definite], func(t *testing.T) {
			backend := &reconcileBackend{name: "test", inspect: InspectAbsent, createErr: errors.New("create failed"), definiteErr: definite}
			req := reconcileFixture(t, backend)
			result, err := Reconcile(req)
			if err != nil {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			if definite {
				// The proven no-resource path remains exactly the general error it was.
				if result.AggregateCode != 1 || result.Outcome != "" || result.Reason != (&DefinitePreCreateError{Err: backend.createErr}).Error() {
					t.Fatalf("definite result=%#v", result)
				}
			} else if result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || result.Reason != "create failed" || result.Agents[0].Reason != "backend_create_failed" {
				t.Fatalf("uncertain result=%#v", result)
			}
			wantDisposition := DispositionFresh
			if definite {
				wantDisposition = DispositionNotAttempted
			}
			if len(result.Agents) != 1 || result.Agents[0].ConversationDisposition != wantDisposition {
				t.Fatalf("create failure rows=%#v, want %q", result.Agents, wantDisposition)
			}
			_, journalErr := LoadJournal(req.Root)
			if definite && !errors.Is(journalErr, os.ErrNotExist) {
				t.Fatalf("definite pre-create failure retained journal: %v", journalErr)
			}
			if !definite && journalErr != nil {
				t.Fatalf("uncertain create failure lost journal: %v", journalErr)
			}
			_, ticketErr := LoadExecutionTicket(req.Root, "claude")
			if definite && !errors.Is(ticketErr, os.ErrNotExist) {
				t.Fatalf("definite pre-create failure retained execution ticket: %v", ticketErr)
			}
			if !definite && ticketErr != nil {
				t.Fatalf("uncertain create failure lost execution ticket: %v", ticketErr)
			}
		})
	}
}

// seedJoinJournal leaves the state a journaled tmux join reaches once its
// intent is durable: claude is a kept seat on a published tmux binding and
// codex is the seat the join adds.
func seedJoinJournal(t *testing.T, nativeID string) (ReconcileRequest, *reconcileBackend, ConversationRecord) {
	t.Helper()
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectPresent}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].ResumePolicy = ResumeFresh
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{
		Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh,
		AdoptConversation: nativeID,
	})
	if nativeID != "" {
		req.Config.Agents[1].ResumePolicy = ResumeEnabled
		req.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: &recordingNativeInspector{}}
	}
	crash := errors.New("injected crash")
	req.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(req); !errors.Is(err, crash) {
		t.Fatalf("seed crash = %v", err)
	}
	req.CrashHook = nil
	journal, err := LoadJournal(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	sessionName, err := tmuxSessionName(journal.ProjectIdentity, journal.Session)
	if err != nil {
		t.Fatal(err)
	}
	join := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: journal.Profile, LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: tmuxSessionResource("$1", sessionName)},
			{OpaqueID: tmuxPaneResource("%1"), Agent: "claude"},
		}},
	}
	journal.JoinBinding, journal.JoinKept = &join, []string{"claude"}
	kept := ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CapturePending,
		LaunchNonce: "0192a3c4-0000-7000-8000-000000000001",
	}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	for _, write := range []error{
		WriteBinding(req.Root, lease, join), WriteJournal(req.Root, lease, journal), WriteConversation(req.Root, lease, kept),
	} {
		if write != nil {
			t.Fatal(write)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return req, backend, kept
}

// A replayed tmux join leaves the seats it kept untouched: no new execution
// ticket and no overwritten conversation record (audit 2026-11-10).
// agent-message-queue-knmm / gate review of PR 1879: committing a
// journaled create retains the fresh and degraded rows already recorded.
func TestReconcileJournalCommitRetainsRecordedDispositions(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0].Handle = "lead"
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{
		Handle: "ops", Adapter: CodexProvider, Command: []string{CodexProvider}, ResumePolicy: ResumeEnabled,
	})
	req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true, captureDegraded: true}
	req.CrashHook = func(stage string) error {
		if stage == "binding_written" {
			return errors.New("injected crash after journal binding")
		}
		return nil
	}
	if _, err := Reconcile(req); err == nil {
		t.Fatal("first launch did not crash after writing the binding")
	}
	req.CrashHook = nil
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != OutcomeCreated || result.AggregateCode != 6 || len(result.Agents) != 2 {
		t.Fatalf("journal commit=%#v", result)
	}
	if result.Agents[0].ConversationDisposition != DispositionFresh || result.Agents[1].ConversationDisposition != DispositionDegraded {
		t.Fatalf("journal commit clobbered rows=%#v", result.Agents)
	}
}

func TestReconcileJoinReplayLeavesKeptSeatUntouched(t *testing.T) {
	req, backend, kept := seedJoinJournal(t, "")
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("replay result=%#v err=%v", result, err)
	}
	if !backend.joined || !slices.Equal(backend.planHandles, []string{"codex"}) {
		t.Fatalf("replay created %v joined=%v, want only codex", backend.planHandles, backend.joined)
	}
	if _, err := LoadExecutionTicket(req.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kept seat got an execution ticket: %v", err)
	}
	record, err := LoadConversation(req.Root, "claude")
	if err != nil || !reflect.DeepEqual(record, kept) {
		t.Fatalf("kept seat conversation = %#v err=%v, want %#v", record, err, kept)
	}
}

// A crash after the join's binding is written must not wedge the next launch
// with launch_journal_binding_conflict (audit 2026-11-10).
func TestReconcileJoinCrashAfterBindingWrittenRecovers(t *testing.T) {
	req, backend, kept := seedJoinJournal(t, "")
	crash := errors.New("injected crash")
	req.CrashHook = func(stage string) error {
		if stage == "binding_written" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(req); !errors.Is(err, crash) {
		t.Fatalf("crash error = %v", err)
	}
	req.CrashHook = nil
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated || result.Reason != "" {
		t.Fatalf("recovery result=%#v err=%v", result, err)
	}
	if backend.creates != 1 {
		t.Fatalf("backend creates=%d, want exactly one", backend.creates)
	}
	if _, err := LoadJournal(req.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal after recovery: %v", err)
	}
	if record, err := LoadConversation(req.Root, "claude"); err != nil || !reflect.DeepEqual(record, kept) {
		t.Fatalf("kept seat conversation = %#v err=%v", record, err)
	}
}

// on_live keep with a bound session that no longer exists relaunches like any
// other absent binding instead of refusing a seat that is not live (audit 2026-11-10).
func TestReconcileOnLiveKeepRelaunchesAbsentBoundSession(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.OnLive = map[string]string{"claude": OnLiveKeep}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: "resource:claude", Agent: "claude"},
		}},
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated || backend.creates != 1 {
		t.Fatalf("result=%#v err=%v creates=%d, want a relaunch", result, err, backend.creates)
	}
}

// An absent binding owned by another host is not ours to relaunch over: on_live
// keep still refuses (audit 2026-11-10).
func TestReconcileOnLiveKeepRefusesAbsentForeignBinding(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.OnLive = map[string]string{"claude": OnLiveKeep}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:other", InstanceIdentity: "instance:test",
		Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: "resource:claude", Agent: "claude"},
		}},
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(req)
	if err != nil || result.Reason != ReasonLiveParticipantRefused || backend.creates != 0 {
		t.Fatalf("result=%#v err=%v creates=%d, want live_participant_refused", result, err, backend.creates)
	}
}
