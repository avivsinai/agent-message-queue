package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Round seven Codex finding: post-mutation plan identity must not accompany
// the old authorized subject in an action-required result.
func TestApplyReconciledResultKeepsAuthorizedIdentity(t *testing.T) {
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	authorized := PrepareResult{SubjectSchema: SubjectSchemaV2, SubjectDigest: digest("a"), PlanDigest: digest("b"), TrustDigest: digest("c"), Backend: "authorized", Profile: "before"}
	observed := PrepareResult{PlanDigest: digest("d"), TrustDigest: digest("e"), Backend: "after", Profile: "after", Observations: []PrepareObservation{{Handle: "seat", Mailbox: "present"}}}
	request := ApplyRequest{SubjectDigest: authorized.SubjectDigest}
	result := applyReconciledResult(authorized, observed, request, ReconcileResult{})
	if result.TrustDigest != authorized.TrustDigest || result.Backend != authorized.Backend || result.PlanDigest != authorized.PlanDigest || result.SubjectDigest != authorized.SubjectDigest {
		t.Fatalf("uncomputed reconciliation changed authorized identity: %#v", result)
	}
	if result.Observations[0] != observed.Observations[0] || result.Profile != observed.Profile {
		t.Fatalf("current observations/profile lost: %#v", result)
	}
	actual := applyReconciledResult(authorized, observed, request, ReconcileResult{Backend: "executed", SemanticDigest: digest("f")})
	if actual.TrustDigest != digest("f") || actual.Backend != "executed" || actual.PlanDigest != authorized.PlanDigest {
		t.Fatalf("actual reconciliation identity lost: %#v", actual)
	}
}

// PR #2907 R2: existing-session Apply must use its caller's admission.
func TestExistingApplyBorrowsOuterAdmissionDuringClosing(t *testing.T) {
	_, base := registeredLeaseRoot(t)
	project := t.TempDir()
	amqrc, _ := json.Marshal(map[string]string{"root": base})
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), amqrc, 0o600); err != nil {
		t.Fatal(err)
	}
	prepReq := PrepareRequest{
		Target:       PrepareTarget{ProjectRoot: project, BaseRoot: base, SessionRoot: filepath.Join(base, "collab"), Session: "collab"},
		IntentDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Participants: []PrepareParticipant{{Handle: "alice"}},
	}
	prep, err := Prepare(context.Background(), prepReq, PrepareDependencies{})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	outer, err := zapgate.Admit(base)
	if err != nil {
		t.Fatal(err)
	}
	paused := make(chan error, 1)
	go func() { paused <- zapgate.Pause(base) }()
	marker, _, _ := zapgate.LoadMarker(base)
	closing := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if state, readErr := zapgate.ReadGate(marker.Control); readErr == nil && state.State == zapgate.StateClosing {
			closing = true
			break
		}
	}
	if !closing {
		outer.Release()
		<-paused
		t.Fatal("Pause did not publish the closing gate")
	}
	res, err := Apply(context.Background(), ApplyRequest{
		Prepare:       prepReq,
		SubjectDigest: prep.SubjectDigest,
		Admission:     outer,
	}, ApplyDependencies{})
	outer.Release()
	<-paused
	if err != nil {
		t.Fatalf("Apply err: %v", err)
	}
	if res.ReasonCode == "launch_lease_unavailable" {
		t.Fatalf("Apply on existing session returned Outcome=%q ReasonCode=%q despite valid ApplyRequest.Admission", res.Outcome, res.ReasonCode)
	}
}

func TestApplyPostPrepareAuthorityDriftKeepsAuthorizedIdentity(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	base := filepath.Join(root, "mail")
	for _, path := range []string{project, base} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:        PrepareTarget{ProjectRoot: project, SessionRoot: filepath.Join(base, "collab"), Session: "collab"},
		SubjectSchema: SubjectSchemaV2, Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'b'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends:     map[string]Backend{LauncherCommands: &prepareTestBackend{}},
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	beforeApplySessionPublishForTest = func() {
		if err := os.Rename(project, project+"-original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(project, 0o700); err != nil {
			t.Fatalf("create racing session: %v", err)
		}
	}
	t.Cleanup(func() { beforeApplySessionPublishForTest = nil })

	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "subject_changed" {
		t.Fatalf("racing Apply result = %#v", result)
	}
	if result.SubjectSchema != prepared.SubjectSchema || result.SubjectDigest != prepared.SubjectDigest || result.PlanDigest != prepared.PlanDigest {
		t.Fatalf("after authorization got schema=%d subject=%q plan=%q, want schema %d and preserved prepared identity", result.SubjectSchema, result.SubjectDigest, result.PlanDigest, prepared.SubjectSchema)
	}
}

func installGoneProviderProcessObservation(t *testing.T) *atomic.Bool {
	t.Helper()
	oldInspect, oldHolder := inspectProcess, executionProcessHolder
	t.Cleanup(func() { inspectProcess, executionProcessHolder = oldInspect, oldHolder })
	var acknowledged atomic.Bool
	live := oldInspect(os.Getpid())
	bootID := live.BootID
	executionPID := os.Getpid() + 1
	if executionPID == 1 {
		executionPID++
	}
	inspectProcess = func(pid int) processInfo {
		if pid == executionPID {
			if acknowledged.Load() {
				return processInfo{PID: pid, Running: false}
			}
			return processInfo{PID: pid, Running: true, StartToken: "acknowledging-child", BootID: bootID}
		}
		return oldInspect(pid)
	}
	executionProcessHolder = func(int) (HolderIdentity, error) {
		return HolderOf(executionPID)
	}
	return &acknowledged
}

// Board-style Prepare/Apply must produce real holder evidence.
func TestApplyRecoveryRecordsSpawnHolder(t *testing.T) {
	root := t.TempDir()
	acknowledged := installGoneProviderProcessObservation(t)
	project := filepath.Join(root, "project")
	for _, path := range []string{project, filepath.Join(root, "mail")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, executable := testExecutable(t, ClaudeProvider)
	backend := &reconcileBackend{name: LauncherGhostty, inspect: InspectAbsent}
	_ = attachApplyChildAcknowledgement(t, backend, false, acknowledged)
	store, err := OpenTrustStore(filepath.Join(root, "state"), project)
	if err != nil {
		t.Fatal(err)
	}
	prepare := PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: filepath.Join(root, "mail", "collab"), Session: "collab"},
		Launcher: LauncherGhostty, RecoverExitedSeats: true, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Participants: []PrepareParticipant{{Handle: "claude", Provider: ClaudeProvider, Executable: executable, Runnable: true, Cwd: project, ResumePolicy: ResumeEnabled}},
	}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{LauncherGhostty: backend}, Preferences: []string{LauncherGhostty}, TrustStore: store,
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return reconcileAdapter{name: provider, mode: AdapterModeMint, available: true}
		},
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: prepare, SubjectDigest: prepared.SubjectDigest}
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "execution_unconfirmed" {
		t.Fatalf("Apply = %#v, %v", result, err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(prepare.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(prepare.Target.SessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	ticket, err := LoadExecutionTicket(deliveryRoot, "claude")
	if err != nil || ticket.GhosttySeat == nil {
		t.Fatalf("recovery Apply ticket = %+v, %v; want Ghostty seat evidence", ticket, err)
	}
	if err != nil || ticket.GhosttySeat.Holder == nil || ticket.GhosttySeat.Holder.PID != os.Getpid() || ticket.GhosttySeat.Holder.BootID == "" {
		t.Fatalf("spawn holder = %+v, %v", ticket.GhosttySeat.Holder, err)
	}
}

func TestApplyRestartsAfterBaseCreationBeforeSessionPublication(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project")
	configuredRoot := filepath.Join(root, "configured")
	for _, path := range []string{project, configuredRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configBytes, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), append(configBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	profileRoot := filepath.Join(configuredRoot, "profile-a")
	sessionRoot := filepath.Join(profileRoot, "collab")
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, BaseRoot: profileRoot, SessionRoot: sessionRoot, Session: "collab"},
		Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'e'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{LauncherCommands: &prepareTestBackend{}},
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return prepareTestAdapter{provider: provider}
		},
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	request.Decisions = []ApplyDecision{}
	crash := errors.New("crash after base creation")
	afterApplyBaseRootCreatedForTest = func() error { return crash }
	_, err = Apply(context.Background(), request, dependencies)
	if !errors.Is(err, crash) {
		t.Fatalf("Apply crash error = %v", err)
	}
	afterApplyBaseRootCreatedForTest = nil
	t.Cleanup(func() { afterApplyBaseRootCreatedForTest = nil })
	if info, err := os.Stat(profileRoot); err != nil || !info.IsDir() {
		t.Fatalf("base root not committed before crash: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(sessionRoot); !os.IsNotExist(err) {
		t.Fatalf("session published before injected crash: %v", err)
	}

	reprepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	if len(reprepared.PlannedWrites) != 0 {
		t.Fatalf("restart still planned existing base root: %#v", reprepared.PlannedWrites)
	}
	request.SubjectDigest = reprepared.SubjectDigest
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeProvisionedNoRunnable {
		t.Fatalf("restart Apply result = %#v", result)
	}
	if info, err := os.Stat(sessionRoot); err != nil || !info.IsDir() {
		t.Fatalf("restart did not publish session: info=%v err=%v", info, err)
	}
}

// o5vq: missing-base initialization releases its creation lock before outcome reporting.
func TestApplyMissingBaseExecutionOutcomeReportingReleasesCreationLock(t *testing.T) {
	request, dependencies, backend, _ := committedRunnableApplyFixture(t)
	acknowledged := installGoneProviderProcessObservation(t)
	_ = attachApplyChildAcknowledgement(t, backend, false, acknowledged)
	configuredRoot := filepath.Join(filepath.Dir(request.Prepare.Target.SessionRoot), "configured")
	if err := os.Mkdir(configuredRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	configBytes, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(request.Prepare.Target.ProjectRoot, ".amqrc"), append(configBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(configuredRoot, "profile-a")
	request.Prepare.Target.BaseRoot = basePath
	request.Prepare.Target.SessionRoot = filepath.Join(basePath, "collab")
	oldCollect := collectApplyEvidenceRefs
	t.Cleanup(func() { collectApplyEvidenceRefs = oldCollect })
	collectApplyEvidenceRefs = func(root *fsq.DeliveryRoot, handles []string) ([]EvidenceRef, error) {
		identity, err := fsq.SnapshotDeliveryRoot(basePath)
		if err != nil {
			return nil, err
		}
		base, err := fsq.OpenDeliveryRoot(basePath, identity)
		if err != nil {
			return nil, err
		}
		defer func() { _ = base.Close() }()
		file, err := openAdvisoryLock(base, applyCreationLockPath(request.Prepare.Target.Session))
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		locked, err := lock.TryLock(file)
		if err != nil || !locked {
			return nil, fmt.Errorf("missing-base creation lock remained held during outcome reporting: locked=%v err=%v", locked, err)
		}
		if err := lock.Unlock(file); err != nil {
			return nil, err
		}
		return oldCollect(root, handles)
	}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest, request.Decisions = prepared.SubjectDigest, nil
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "execution_unconfirmed" {
		t.Fatalf("missing-base Apply = %#v, %v", result, err)
	}
}

func TestApplyRefusesReservationCreatedWithMissingBase(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project")
	configuredRoot := filepath.Join(root, "configured")
	for _, path := range []string{project, configuredRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configBytes, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), append(configBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	profileRoot := filepath.Join(configuredRoot, "profile-a")
	sessionRoot := filepath.Join(profileRoot, "collab")
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, BaseRoot: profileRoot, SessionRoot: sessionRoot, Session: "collab"},
		Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'f'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{LauncherCommands: &prepareTestBackend{}},
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return prepareTestAdapter{provider: provider}
		},
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	afterApplyBaseRootCreatedForTest = func() error {
		identity, err := fsq.SnapshotDeliveryRoot(profileRoot)
		if err != nil {
			return err
		}
		base, err := fsq.OpenDeliveryRoot(profileRoot, identity)
		if err != nil {
			return err
		}
		defer func() { _ = base.Close() }()
		return WriteDeclaredReservation(base, "collab")
	}
	t.Cleanup(func() { afterApplyBaseRootCreatedForTest = nil })
	result, err := Apply(context.Background(), request, dependencies)
	afterApplyBaseRootCreatedForTest = nil
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "session_declared" || result.Disposition != MutationNotApplied {
		t.Fatalf("missing-base reservation Apply = %#v", result)
	}
	if _, err := os.Stat(sessionRoot); !os.IsNotExist(err) {
		t.Fatalf("reserved session was published: %v", err)
	}
}

func TestApplyMapsLateDeclaredReservation(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	base := filepath.Join(root, "mail")
	sessionRoot := filepath.Join(base, "collab")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(sessionRoot); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "operator"); err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: sessionRoot, Session: "collab"},
		Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{LauncherCommands: &prepareTestBackend{}},
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return prepareTestAdapter{provider: provider}
		},
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	beforeAcquireExistingApplyLeaseForTest = func() error {
		identity, err := fsq.SnapshotDeliveryRoot(base)
		if err != nil {
			return err
		}
		baseRoot, err := fsq.OpenDeliveryRoot(base, identity)
		if err != nil {
			return err
		}
		defer func() { _ = baseRoot.Close() }()
		return WriteDeclaredReservation(baseRoot, "collab")
	}
	t.Cleanup(func() { beforeAcquireExistingApplyLeaseForTest = nil })
	result, err := Apply(context.Background(), request, dependencies)
	beforeAcquireExistingApplyLeaseForTest = nil
	if err != nil {
		t.Fatal(err)
	}
	want := "session collab is reserved by a declared team; launch into a new session"
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "session_declared" || result.FailureDetail != want || result.Disposition != MutationNotApplied {
		t.Fatalf("late reservation Apply = %#v", result)
	}
	for _, name := range []string{"binding.json", "journal.json", "lease.json"} {
		if _, err := os.Stat(filepath.Join(sessionRoot, "meta", "launch", name)); !os.IsNotExist(err) {
			t.Fatalf("late reservation published %s: %v", name, err)
		}
	}
}

type applyUnsupportedNoCreateBackend struct{ reconcileBackend }

func (backend *applyUnsupportedNoCreateBackend) Detect() DetectResult {
	profile := Profile{Backend: backend.name, Platform: "test", VersionRange: "*", Version: 1, Capabilities: []Capability{CapInspect}}
	return DetectResult{Available: true, Profile: profile, Effective: slices.Clone(profile.Capabilities), HostIdentity: "host:test", InstanceIdentity: "instance:test"}
}

func (backend *applyUnsupportedNoCreateBackend) Create(CreateRequest) (CreateResult, error) {
	backend.creates++
	return CreateResult{Outcome: OutcomeUnsupported, Reason: "test backend unsupported"}, nil
}

func applyWithLauncher(t *testing.T, launcher, name string, backend Backend) ApplyResult {
	t.Helper()
	providerBin := t.TempDir()
	providerPath := filepath.Join(providerBin, "claude")
	if err := os.WriteFile(providerPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", providerBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	fixture := newInternalPrepareFixture(t)
	fixture.request.Launcher = launcher
	store, err := OpenTrustStore(t.TempDir(), fixture.projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends:     map[string]Backend{name: backend},
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: "host:test", TrustStore: store,
	}}
	prepared, err := Prepare(context.Background(), fixture.request, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: fixture.request, SubjectDigest: prepared.SubjectDigest}
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Regression for 47w4: Apply lost the default command fallback after Prepare.
func TestApplyAutoUsesPreparedLauncher(t *testing.T) {
	result := applyWithLauncher(t, LauncherAuto, LauncherCommands, Commands{})
	if result.Backend != LauncherCommands || len(result.Commands) != 1 {
		t.Fatalf("auto launch: backend=%q commands=%d reason=%q", result.Backend, len(result.Commands), result.ReasonCode)
	}
}

func TestApplyMapsUnsupportedCreateToActionRequiredAndSupportedCreateToApplied(t *testing.T) {
	unsupported := &applyUnsupportedNoCreateBackend{reconcileBackend: reconcileBackend{name: "test", inspect: InspectAbsent}}
	unsupportedResult := applyWithLauncher(t, "test", "test", unsupported)
	if unsupportedResult.Outcome != ApplyOutcomeActionRequired || unsupportedResult.ReasonCode != "test backend unsupported" {
		t.Fatalf("unsupported Apply result = %#v, want action_required", unsupportedResult)
	}
	if unsupportedResult.Outcome == ApplyOutcomeApplied {
		t.Fatal("unsupported Create was promoted to Applied")
	}

	supported := &applyExecReuseBackend{reconcileBackend: reconcileBackend{name: "test", inspect: InspectAbsent}}
	children := attachApplyChildAcknowledgement(t, &supported.reconcileBackend, true)
	supportedResult := applyWithLauncher(t, "test", "test", supported)
	children.Wait()
	if supportedResult.Outcome != ApplyOutcomeApplied {
		t.Fatalf("supported Apply result = %#v, want applied", supportedResult)
	}
}

func TestApplyNeverReplacesUncooperativeRacingSession(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	base := filepath.Join(root, "mail")
	for _, path := range []string{project, base} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: filepath.Join(base, "collab"), Session: "collab"},
		Launcher: LauncherCommands, IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'b'}, 64)),
		Participants: []PrepareParticipant{{Handle: "operator", Runnable: false}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends:     map[string]Backend{LauncherCommands: &prepareTestBackend{}},
		AdapterFor:   func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	beforeApplySessionPublishForTest = func() {
		if err := os.Mkdir(request.Prepare.Target.SessionRoot, 0o711); err != nil {
			t.Fatalf("create racing session: %v", err)
		}
	}
	t.Cleanup(func() { beforeApplySessionPublishForTest = nil })

	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "subject_changed" {
		t.Fatalf("racing Apply result = %#v", result)
	}
	info, err := os.Stat(request.Prepare.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o711 {
		t.Fatalf("racing session mode = %04o, want untouched 0711", info.Mode().Perm())
	}
	entries, err := os.ReadDir(request.Prepare.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("racing session was merged or replaced: %v", entries)
	}
}

func TestApplyReconcileCrashAfterJournalWrittenWithoutBindingIsUncertain(t *testing.T) {
	request, dependencies, _, _ := committedRunnableApplyFixture(t)
	crash := errors.New("crash after journal write")
	dependencies.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return crash
		}
		return nil
	}

	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.Disposition != MutationUncertain || result.BindingGeneration == "" {
		t.Fatalf("journal-written crash result = %#v", result)
	}
}

func committedRunnableApplyFixture(t *testing.T) (ApplyRequest, ApplyDependencies, *reconcileBackend, <-chan error) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	base := filepath.Join(root, "mail")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	_, executable := testExecutable(t, ClaudeProvider)
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	var providerPath atomic.Pointer[string]
	path, _, err := canonicalFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	providerPath.Store(&path)
	installApplyExecutableObservation(t, &providerPath, false)
	done := make(chan error, 1)
	backend.afterCreate = func(created CreateRequest) {
		backend.mu.Lock()
		backend.inspect = InspectPresent
		backend.mu.Unlock()
		bindingNonce := created.Plan.Agents[0].LaunchNonce
		if created.JoinBinding != nil {
			bindingNonce = created.JoinBinding.LaunchNonce
		}
		go func() {
			done <- acknowledgeApplyChildren(created.Root.Base(), bindingNonce, created.Plan.Agents, &providerPath, false)
		}()
	}
	store, err := OpenTrustStore(filepath.Join(root, "state"), project)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: filepath.Join(base, "collab"), Session: "collab"},
		Launcher: "test", IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Participants: []PrepareParticipant{{Handle: "claude", Provider: ClaudeProvider, Executable: executable, Runnable: true, Cwd: project, ResumePolicy: ResumeDisabled}},
	}}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{"test": backend}, Preferences: []string{"test"}, TrustStore: store,
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return reconcileAdapter{name: provider, mode: AdapterModeMint, available: true}
		},
		HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	return request, dependencies, backend, done
}

func attachApplyChildAcknowledgement(t *testing.T, backend *reconcileBackend, execProvider bool, observed ...*atomic.Bool) *sync.WaitGroup {
	t.Helper()
	var providerPath atomic.Pointer[string]
	installApplyExecutableObservation(t, &providerPath, execProvider)
	var children sync.WaitGroup
	backend.afterCreate = func(created CreateRequest) {
		if execProvider {
			backend.mu.Lock()
			backend.inspect = InspectPresent
			backend.mu.Unlock()
		}
		bindingNonce := created.Plan.Agents[0].LaunchNonce
		if created.JoinBinding != nil {
			bindingNonce = created.JoinBinding.LaunchNonce
		}
		children.Add(1)
		go func() {
			defer children.Done()
			if err := acknowledgeApplyChildren(created.Root.Base(), bindingNonce, created.Plan.Agents, &providerPath, execProvider); err != nil {
				t.Errorf("fake child acknowledgement: %v", err)
			}
			for _, observation := range observed {
				observation.Store(true)
			}
		}()
	}
	t.Cleanup(children.Wait)
	return &children
}

type applyExecReuseBackend struct{ reconcileBackend }

func (backend *applyExecReuseBackend) Create(request CreateRequest) (CreateResult, error) {
	backend.mu.Lock()
	present := backend.inspect == InspectPresent
	backend.mu.Unlock()
	if present {
		backend.creates++
		return CreateResult{Outcome: OutcomeNoAction}, nil
	}
	return backend.reconcileBackend.Create(request)
}

func installApplyExecutableObservation(t *testing.T, providerPath *atomic.Pointer[string], providerExec bool) {
	t.Helper()
	launcher, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readProcessExecutable = func(int) (string, error) {
		if path := providerPath.Load(); providerExec && path != nil {
			return *path, nil
		}
		return launcher, nil
	}
}

func acknowledgeApplyChildren(sessionRoot, bindingNonce string, agents []AgentPlan, providerPath *atomic.Pointer[string], providerExec bool) error {
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		return fmt.Errorf("fake child snapshot: %w", err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		return fmt.Errorf("fake child open root: %w", err)
	}
	defer func() { _ = root.Close() }()
	if len(agents) == 0 {
		return nil
	}
	if err := AwaitParentLaunch(root, bindingNonce); err != nil {
		return fmt.Errorf("fake child await parent: %w", err)
	}
	for _, agent := range agents {
		ticket, err := LoadExecutionTicket(root, agent.Handle)
		if providerExec && err == nil {
			path, _, identityErr := canonicalFile(ticket.ProviderExecutable)
			if identityErr != nil {
				return fmt.Errorf("fake child provider identity: %w", identityErr)
			}
			providerPath.Store(&path)
		}
		if err == nil {
			environment := make([]string, 0, len(ticket.TargetEnv))
			for key, value := range ticket.TargetEnv {
				environment = append(environment, key+"="+value)
			}
			ticket, err = PrepareExecution(root, agent.Handle, ticket.LaunchNonce, ExecutionEnvelope{
				Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
				ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: environment, Execution: ticket.Execution,
			})
		}
		if err != nil {
			return fmt.Errorf("fake child acknowledge %s: %w", agent.Handle, err)
		}
	}
	return nil
}

// #1157: no backend reports Codex identity at create, so Apply must leave the
// seat pending for its notify receiver instead of finalizing it stale. The
// receiver then binds the seat's thread although codex-tui 0.163.0 also sends
// notify, before or after it, for a title-generation thread that writes no
// rollout, and a later Apply resumes that thread.
func TestApplyCodexSeatIsCapturedByNotifyAndResumes(t *testing.T) {
	const titleThread = "018f1f2a-bc35-7000-8000-000000000002"
	titleNotify := func(cwd string) []byte {
		return []byte(fmt.Sprintf(`{"type":"agent-turn-complete","thread-id":%q,"turn-id":"turn-title","cwd":%q,"client":"codex-tui","input-messages":["Generate a concise, single-line task title of at most 36 characters.\n\nUser prompt:\nreply with ok"],"last-assistant-message":"{\"title\":\"Reply ok\"}"}`, titleThread, cwd))
	}
	root := t.TempDir()
	project := filepath.Join(root, "project")
	for _, path := range []string{project, filepath.Join(root, "mail")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, executable := testExecutable(t, CodexProvider)
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	children := attachApplyChildAcknowledgement(t, backend, true)
	store, err := OpenTrustStore(filepath.Join(root, "state"), project)
	if err != nil {
		t.Fatal(err)
	}
	prepare := PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: filepath.Join(root, "mail", "collab"), Session: "collab"},
		Launcher: "test", IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Participants: []PrepareParticipant{{Handle: "codex", Provider: CodexProvider, Executable: executable, Runnable: true, Cwd: project, ResumePolicy: ResumeEnabled}},
	}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{"test": backend}, Preferences: []string{"test"}, TrustStore: store,
		AdapterFor: func(provider, executable string) HarnessAdapter {
			return reconcileAdapter{name: provider, mode: AdapterModeCapture, available: true}
		},
		HostIdentity: "host:test",
	}}
	apply := func() (ApplyResult, *fsq.DeliveryRoot, ExecutionTicket) {
		t.Helper()
		prepared, err := Prepare(context.Background(), prepare, dependencies.PrepareDependencies)
		if err != nil {
			t.Fatal(err)
		}
		request := ApplyRequest{Prepare: prepare, SubjectDigest: prepared.SubjectDigest}
		for _, action := range prepared.RequiredActions {
			request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
		}
		result, err := Apply(context.Background(), request, dependencies)
		children.Wait()
		if err != nil || result.Outcome != ApplyOutcomeApplied {
			t.Fatalf("Apply = %#v, %v", result, err)
		}
		sessionRoot := prepare.Target.SessionRoot
		identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
		if err != nil {
			t.Fatal(err)
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = deliveryRoot.Close() })
		ticket, err := LoadExecutionTicket(deliveryRoot, "codex")
		if err != nil {
			t.Fatal(err)
		}
		return result, deliveryRoot, ticket
	}

	_, deliveryRoot, ticket := apply()
	record, err := LoadConversation(deliveryRoot, "codex")
	if err != nil || record.State != CapturePending || record.Reason != "" {
		t.Fatalf("record after Apply = %#v, %v", record, err)
	}
	codexHome := t.TempDir()
	writeCodexRollout(t, codexHome, testConversationID, ticket.Cwd)
	for _, raw := range [][]byte{titleNotify(ticket.Cwd), codexNotifyTestPayload(testConversationID, ticket.Cwd), titleNotify(ticket.Cwd)} {
		if _, err := RecordCodexNotify(deliveryRoot, "codex", ticket.AMQExecutable, codexHome, raw); err != nil {
			t.Fatalf("notify %s: %v", raw, err)
		}
	}
	record, err = LoadConversation(deliveryRoot, "codex")
	if err != nil || record.State != CaptureReady || record.Identity != (ConversationIdentity{Provider: CodexProvider, ID: testConversationID}) ||
		record.ExecutionEvidence == nil || record.ExecutionEvidence.Backend != backend.name {
		t.Fatalf("record after notify = %#v, %v", record, err)
	}

	backend.resourceUp = false
	backend.inspect = InspectAbsent
	_, deliveryRoot, ticket = apply()
	if ticket.ConversationID != testConversationID {
		t.Fatalf("relaunch ticket = %#v, want resume of %s", ticket, testConversationID)
	}
	again, err := RecordCodexNotify(deliveryRoot, "codex", ticket.AMQExecutable, codexHome, codexNotifyTestPayload(testConversationID, ticket.Cwd))
	if err != nil || !again.AlreadyReady {
		t.Fatalf("resumed notify = %#v, %v", again, err)
	}
}

func TestOnLiveOmittedMatchesV061Apply(t *testing.T) {
	// Apply-path guard: omit matches explicit refuse (v0.61 whole-binding
	// refusal). Digest stability is TestPrepareV2SubjectDigestIncludesOnLiveKeepOnly.
	omitted := applyMixedLiveMissing(t, "")
	refused := applyMixedLiveMissing(t, OnLiveRefuse)
	if omitted.Outcome != ApplyOutcomeActionRequired || omitted.ReasonCode != "binding_present_without_resumable_conversation" {
		t.Fatalf("omitted on_live Apply = %#v, want v0.61 whole-binding refusal", omitted)
	}
	if omitted.Outcome != refused.Outcome || omitted.ReasonCode != refused.ReasonCode {
		t.Fatalf("omitted Apply diverged from explicit refuse: omit=%#v refuse=%#v", omitted, refused)
	}
	for _, result := range []ApplyResult{omitted, refused} {
		for _, observation := range result.Observations {
			if observation.Disposition == SeatKept || observation.Disposition == SeatCreated {
				t.Fatalf("omitted/refuse stamped keep-or-create: %#v", result.Observations)
			}
		}
	}
	kept := applyMixedLiveMissing(t, OnLiveKeep)
	if kept.ReasonCode == omitted.ReasonCode {
		t.Fatalf("on_live keep used the v0.61 refusal path: %#v", kept)
	}
}

func applyMixedLiveMissing(t *testing.T, onLive string) ApplyResult {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	base := filepath.Join(root, "mail")
	session := filepath.Join(base, "collab")
	for _, path := range []string{project, base} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, "claude"); err != nil {
		t.Fatal(err)
	}
	writePrepareBinding(t, session, prepareBinding("host:test", "instance:test", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"))
	store, err := OpenTrustStore(t.TempDir(), project)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequest{Prepare: PrepareRequest{
		Target:   PrepareTarget{ProjectRoot: project, SessionRoot: session, Session: "collab"},
		Launcher: "test", IntentDigest: "sha256:" + string(bytes.Repeat([]byte{'a'}, 64)),
		Participants: []PrepareParticipant{
			{
				Handle: "claude", Provider: ClaudeProvider, Executable: "claude", Runnable: true,
				Cwd: project, ResumePolicy: ResumeEnabled, OnLive: onLive,
			},
			{
				Handle: "codex", Provider: CodexProvider, Executable: "codex", Runnable: true,
				Cwd: project, ResumePolicy: ResumeFresh, OnLive: onLive,
			},
		},
	}}
	backend := &prepareTestBackend{}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{"test": backend}, Preferences: []string{"test"},
		AdapterFor: func(provider, executable string) HarnessAdapter { return prepareTestAdapter{provider: provider} },
		TrustStore: store, HostIdentity: "host:test",
	}}
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	request.SubjectDigest = prepared.SubjectDigest
	for _, action := range prepared.RequiredActions {
		request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if backend.creates != 0 {
		t.Fatalf("on_live %q created backend resources: %d result=%#v", onLive, backend.creates, result)
	}
	return result
}

func TestApplyAcknowledgedWithoutExecIsUnconfirmed(t *testing.T) {
	request, dependencies, backend, done := committedRunnableApplyFixture(t)
	acknowledged := installGoneProviderProcessObservation(t)
	afterCreate := backend.afterCreate
	var observation sync.WaitGroup
	backend.afterCreate = func(created CreateRequest) {
		afterCreate(created)
		observation.Add(1)
		go func() {
			defer observation.Done()
			if err := <-done; err != nil {
				t.Errorf("fake child acknowledgement: %v", err)
			}
			acknowledged.Store(true)
		}()
	}
	t.Cleanup(observation.Wait)
	result, err := Apply(context.Background(), request, dependencies)
	observation.Wait()
	if err != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "execution_unconfirmed" {
		t.Fatalf("Apply with pre-exec acknowledgement = %#v, %v", result, err)
	}
	if len(result.Observations) != 1 || result.Observations[0].ReasonCode != "execution_unconfirmed" {
		t.Fatalf("pre-exec observations = %#v", result.Observations)
	}
}

// o5vq: outcome waiting must not retain the session creation lock.
func TestApplyExecutionOutcomeReportingReleasesCreationLock(t *testing.T) {
	request, dependencies, backend, done := committedRunnableApplyFixture(t)
	acknowledged := installGoneProviderProcessObservation(t)
	_ = attachApplyChildAcknowledgement(t, backend, false, acknowledged)
	oldCollect := collectApplyEvidenceRefs
	t.Cleanup(func() { collectApplyEvidenceRefs = oldCollect })
	collectApplyEvidenceRefs = func(root *fsq.DeliveryRoot, handles []string) ([]EvidenceRef, error) {
		basePath := filepath.Dir(root.Base())
		identity, err := fsq.SnapshotDeliveryRoot(basePath)
		if err != nil {
			return nil, err
		}
		base, err := fsq.OpenDeliveryRoot(basePath, identity)
		if err != nil {
			return nil, err
		}
		defer func() { _ = base.Close() }()
		file, err := openAdvisoryLock(base, applyCreationLockPath(request.Prepare.Target.Session))
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		locked, err := lock.TryLock(file)
		if err != nil || !locked {
			return nil, fmt.Errorf("creation lock remained held during outcome reporting: locked=%v err=%v", locked, err)
		}
		if err := lock.Unlock(file); err != nil {
			return nil, err
		}
		return oldCollect(root, handles)
	}
	result, err := Apply(context.Background(), request, dependencies)
	if err != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "execution_unconfirmed" {
		t.Fatalf("Apply = %#v, %v", result, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	default:
	}
}

// The post-release Apply reporting step stamps existing participant
// observations from a real spawn_failed ticket and preserves commit state.
func TestApplyReportsProviderSpawnFailure(t *testing.T) {
	const nonce = "019c5a10-75d8-7eef-8db7-5ee77f70e8a1"
	dir, root := openTestRoot(t)
	lease, err := AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: nonce, Mode: AdapterModeCapture, Provider: ClaudeProvider,
		ProjectRoot: dir, SessionRoot: dir, Cwd: dir, ProviderExecutable: "/bin/sh", AMQExecutable: "/bin/sh",
		TargetArgv: []string{"/bin/sh"}, State: ExecutionPending, Reason: "spawn_failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	reconciled := ReconcileResult{
		Outcome: OutcomeCreated, Backend: LauncherTMux,
		Agents:          []AgentReconcileResult{{Handle: "claude", ConversationDisposition: DispositionFresh}},
		ExecutionReport: &ExecutionReport{Seats: []ExecutionSeat{{Handle: "claude", Nonce: nonce, Layout: nonce, Resource: "tmux:v1:pane:%31"}}},
	}
	result := ApplyResult{
		Outcome: ApplyOutcomeApplied, Disposition: MutationCommitted,
		Observations: []PrepareObservation{{Handle: "claude", Runnable: true}},
	}
	var returnErr error
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	reportExecutionOutcomes(context.Background(), &executionOutcomeReport{root: root, result: &reconciled}, &result, &returnErr)
	if returnErr != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "spawn_failed" || result.Disposition != MutationCommitted {
		t.Fatalf("spawn-failed Apply = %#v, %v", result, returnErr)
	}
	if len(result.Observations) != 1 || result.Observations[0].ReasonCode != "spawn_failed" || result.Observations[0].Resource != "tmux:v1:pane:%31" {
		t.Fatalf("spawn-failed observations = %#v", result.Observations)
	}
}

// o5vq: a failed post-commit evidence read keeps its result without an outcome wait.
func TestApplyPostCommitEvidenceFailureSkipsOutcomeReporting(t *testing.T) {
	request, dependencies, backend, done := committedRunnableApplyFixture(t)
	acknowledged := installGoneProviderProcessObservation(t)
	_ = attachApplyChildAcknowledgement(t, backend, false, acknowledged)
	oldCollect := collectApplyEvidenceRefs
	t.Cleanup(func() { collectApplyEvidenceRefs = oldCollect })
	collectApplyEvidenceRefs = func(*fsq.DeliveryRoot, []string) ([]EvidenceRef, error) {
		return nil, errors.New("forced evidence failure")
	}
	started := time.Now()
	result, err := Apply(context.Background(), request, dependencies)
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("post-commit evidence failure waited for execution outcomes: %v", elapsed)
	}
	if err != nil || result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "post_commit_evidence_failed" ||
		result.FailureDetail != "forced evidence failure" || len(result.Observations) != 1 || result.Observations[0].ReasonCode != "execution_unconfirmed" {
		t.Fatalf("post-commit evidence failure was rewritten: %+v, %v", result, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	default:
	}
}

// Regression (post-merge audit of #2782): post-commit evidence collection
// still happens before a lease-release failure is reported.
func TestApplyLeaseReleaseFailureKeepsCollectedEvidence(t *testing.T) {
	_, root := openTestRoot(t)
	nonce := "abababab-abab-4bab-8bab-abababababab"
	lease, err := AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	conversationID := "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd"
	if err := WriteConversation(root, lease, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady, LaunchNonce: nonce,
		Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: conversationID},
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: "test", Profile: "test/test/v1", Outcome: OutcomeCreated, LaunchNonce: nonce, ConversationID: conversationID},
	}); err != nil {
		t.Fatal(err)
	}
	ref, err := WriteEvidence(root, lease, EvidenceWriteRequest{Kind: EvidenceProviderCapture, Handle: "claude", ObservedAt: time.Now().UTC(), Payload: []byte(`{"provider":"claude"}`)})
	if err != nil {
		t.Fatal(err)
	}
	record, err := LoadConversation(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	record.EvidenceRefs = []string{ref.ID}
	if err := WriteConversation(root, lease, record); err != nil {
		t.Fatal(err)
	}
	result := ApplyResult{
		Outcome: ApplyOutcomeApplied, Disposition: MutationCommitted,
		Observations: []PrepareObservation{{Handle: "claude", ReasonCode: "execution_unconfirmed"}},
	}
	var returnErr error
	lease.nonce = "other-nonce"
	releaseApplyLease(lease, root, &result, &returnErr)
	if returnErr != nil || result.ReasonCode != "lease_release_failed" || result.Disposition != MutationCommitted {
		t.Fatalf("release failure = %+v, %v", result, returnErr)
	}
	if !reflect.DeepEqual(result.Evidence, []EvidenceRef{ref}) {
		t.Fatalf("collected evidence = %+v, want %+v", result.Evidence, []EvidenceRef{ref})
	}
}

func TestApplyEvidenceFailureKeepsLeaseReleaseError(t *testing.T) {
	_, root := openTestRoot(t)
	lease, err := AcquireLease(root, "abababab-abab-4bab-8bab-abababababab")
	if err != nil {
		t.Fatal(err)
	}
	oldCollect := collectApplyEvidenceRefs
	t.Cleanup(func() { collectApplyEvidenceRefs = oldCollect })
	collectApplyEvidenceRefs = func(*fsq.DeliveryRoot, []string) ([]EvidenceRef, error) {
		return nil, errors.New("forced evidence failure")
	}
	result := ApplyResult{Outcome: ApplyOutcomeApplied, Disposition: MutationCommitted}
	var returnErr error
	lease.nonce = "other-nonce"
	releaseApplyLease(lease, root, &result, &returnErr)
	if returnErr != nil || result.ReasonCode != "lease_release_failed" || !strings.Contains(result.FailureDetail, "launch lease is no longer held") || !strings.Contains(result.FailureDetail, "forced evidence failure") {
		t.Fatalf("release plus evidence failure = %+v, %v", result, returnErr)
	}
}

func TestApplyFinalPrepareFailureReturnsCommittedBinding(t *testing.T) {
	request, dependencies, backend, done := committedRunnableApplyFixture(t)
	adapterFor := dependencies.AdapterFor
	// After the backend commits, the only adapter lookup left is the final
	// Prepare; a missing adapter fails it.
	dependencies.AdapterFor = func(provider, executable string) HarnessAdapter {
		if backend.creates > 0 {
			return nil
		}
		return adapterFor(provider, executable)
	}

	result, err := Apply(context.Background(), request, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fake child acknowledgement did not complete")
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "post_commit_prepare_failed" ||
		result.Disposition != MutationCommitted || result.BindingGeneration == "" || result.Backend != "test" {
		t.Fatalf("post-commit Prepare result = %#v", result)
	}
}

func TestApplyV1RunnableParticipantsRequireReprepare(t *testing.T) {
	fixture := newInternalPrepareFixture(t)
	backend := &prepareTestBackend{}
	request := fixture.request
	request.SubjectSchema = SubjectSchemaV1
	// Keep the requested runnable handle absent from the pre-existing roster.
	// If the reprepare guard moves after roster provisioning, Apply must expose
	// that mutant by creating reviewer and adding it to config.json.
	request.Participants[0].Handle = "reviewer"
	configPath := filepath.Join(fixture.sessionRoot, "meta", "config.json")
	if err := os.WriteFile(configPath, []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dependencies := ApplyDependencies{PrepareDependencies: fixture.dependencies(backend)}
	prepared, err := Prepare(context.Background(), request, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	beforeConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeRoster := prepareTreeSnapshot(t, filepath.Join(fixture.sessionRoot, "agents"))

	applyRequest := ApplyRequest{Prepare: request, SubjectDigest: prepared.SubjectDigest}
	for _, action := range prepared.RequiredActions {
		applyRequest.Decisions = append(applyRequest.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
	}
	result, err := Apply(context.Background(), applyRequest, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != "reprepare_required" {
		t.Fatalf("v1 runnable Apply result = %#v, want typed reprepare refusal", result)
	}
	if result.SubjectDigest != prepared.SubjectDigest || result.PlanDigest != prepared.PlanDigest || result.TrustDigest != prepared.TrustDigest {
		t.Fatalf("reprepare result lost prepared digests: result=%#v prepared=%#v", result, prepared)
	}
	if backend.creates != 0 {
		t.Fatalf("v1 reprepare refusal created backend resources: %d", backend.creates)
	}
	afterConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterConfig, beforeConfig) {
		t.Fatalf("v1 reprepare refusal changed session config: before=%q after=%q", beforeConfig, afterConfig)
	}
	if afterRoster := prepareTreeSnapshot(t, filepath.Join(fixture.sessionRoot, "agents")); afterRoster != beforeRoster {
		t.Fatalf("v1 reprepare refusal changed durable roster: before=%s after=%s", beforeRoster, afterRoster)
	}
}

type changingCodexPlanAdapter struct {
	*CodexAdapter
	native *bool
	onPlan func(AgentPlan)
}

func (a changingCodexPlanAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{Provider: CodexProvider, Mode: AdapterModeCapture, Available: true,
		ProviderVersion: CodexDaemonMinimumVersion, Fresh: true, Resume: true, Capture: true, PreSpawnAcquire: true}
}

func (a changingCodexPlanAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	if *a.native {
		return a.PlanFreshDaemon(request, filepath.Join(request.Cwd, "daemon.sock"))
	}
	plan, err := a.CodexAdapter.PlanFresh(request)
	if err == nil && a.onPlan != nil {
		a.onPlan(plan)
	}
	return plan, err
}

// Claude F4: a daemon transition correctly invalidates authorization, but
// Apply reported only a digest mismatch without an explanation or next action.
func TestApplyExplainsChangedCodexDaemonPlan(t *testing.T) {
	for _, phase := range []string{"before_apply", "before_reconcile", "before_reconcile_cached_trust"} {
		t.Run(phase, func(t *testing.T) {
			request, dependencies, backend, _ := committedRunnableApplyFixture(t)
			_, executable := testExecutable(t, CodexProvider)
			participant := &request.Prepare.Participants[0]
			participant.Handle, participant.Provider, participant.Executable = "codex", CodexProvider, executable
			native := true
			var onPlan func(AgentPlan)
			var prepared PrepareResult
			var err error
			dependencies.AdapterFor = func(provider, executable string) HarnessAdapter {
				return changingCodexPlanAdapter{CodexAdapter: NewCodexAdapter(executable), native: &native, onPlan: func(plan AgentPlan) {
					if onPlan != nil {
						onPlan(plan)
					}
				}}
			}
			prepared, err = Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
			if err != nil {
				t.Fatal(err)
			}
			request.SubjectDigest, request.Decisions = prepared.SubjectDigest, nil
			for _, action := range prepared.RequiredActions {
				request.Decisions = append(request.Decisions, ApplyDecision{ActionID: action.ActionID, Choice: "trust_exact_subject"})
			}
			if phase == "before_apply" {
				native = false
			} else {
				beforeApplyReconcileForTest = func() {
					native = false
					if phase == "before_reconcile_cached_trust" {
						// Pro finding: alternate cached trust must never replace
						// this Apply's exact authorized subject.
						onPlan = func(plan AgentPlan) {
							plan.Execution = clonePrepareExecutionOptions(&prepared.Participants[0].Execution)
							identity, err := fsq.SnapshotDeliveryRoot(request.Prepare.Target.SessionRoot)
							if err != nil {
								t.Fatal(err)
							}
							root, err := fsq.OpenDeliveryRoot(request.Prepare.Target.SessionRoot, identity)
							if err != nil {
								t.Fatal(err)
							}
							defer func() { _ = root.Close() }()
							digest, err := ExecutionTrustDigestWithAuthority(Plan{Version: PlanVersion, Agents: []AgentPlan{plan}}, request.Prepare.Target.Session, root, prepared.BaseAuthorityDigest)
							if err != nil {
								t.Fatal(err)
							}
							if err := dependencies.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
								t.Fatal(err)
							}
							onPlan = nil
						}
					}
				}
				t.Cleanup(func() { beforeApplyReconcileForTest = nil })
			}
			result, err := Apply(context.Background(), request, dependencies)
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != "action_required" || !strings.Contains(result.FailureDetail, "Codex daemon") || !strings.Contains(result.FailureDetail, "prepare the launch again") || backend.creates != 0 {
				t.Fatalf("changed daemon Apply = %#v; creates=%d", result, backend.creates)
			}
			if strings.HasPrefix(phase, "before_reconcile") && !strings.Contains(result.FailureDetail, "daemon -> embedded") {
				t.Fatalf("missing transition: %s", result.FailureDetail)
			}
		})
	}
}

// A lease-release failure after a committed launch keeps the Apply result as
// action required instead of dropping it (audit 2026-11-10).
func TestReleaseApplyLeaseKeepsCommittedResult(t *testing.T) {
	bodyErr := errors.New("body failed")
	for _, tt := range []struct {
		name        string
		failRelease bool
		bodyErr     error
		disposition MutationDisposition
		wantErr     bool
		wantReason  string
	}{
		{name: "release ok", disposition: MutationCommitted},
		{name: "release fails with body error", failRelease: true, bodyErr: bodyErr, disposition: MutationCommitted, wantErr: true},
		{name: "release fails not applied", failRelease: true, disposition: MutationNotApplied, wantErr: true},
		{name: "release fails committed", failRelease: true, disposition: MutationCommitted, wantReason: "lease_release_failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, root := openTestRoot(t)
			lease := mustAcquireLease(t, root)
			if tt.failRelease {
				lease.nonce = "other-nonce"
			}
			result := ApplyResult{Outcome: "applied", Disposition: tt.disposition, BindingGeneration: "gen-1"}
			returnErr := tt.bodyErr
			releaseApplyLease(lease, root, &result, &returnErr)
			if (returnErr != nil) != tt.wantErr {
				t.Fatalf("returnErr = %v, want error %v", returnErr, tt.wantErr)
			}
			if tt.wantReason == "" {
				if result.ReasonCode != "" || result.Outcome != "applied" {
					t.Fatalf("result changed: %+v", result)
				}
				return
			}
			if result.Outcome != ApplyOutcomeActionRequired || result.ReasonCode != tt.wantReason ||
				result.FailureDetail == "" || result.Disposition != MutationCommitted || result.BindingGeneration != "gen-1" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}
