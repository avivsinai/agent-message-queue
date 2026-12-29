package launch

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Review of PR #2018: admission failures must not turn into a successful plan preview.
func TestReconcileDryRunRefusesUnreadableBindingHeldLeaseAndMissingLauncher(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		prepare      func(*testing.T, *ReconcileRequest, *reconcileBackend)
	}{
		{
			name: "binding", reason: "binding_unreadable",
			prepare: func(t *testing.T, req *ReconcileRequest, _ *reconcileBackend) {
				path := filepath.Join(req.Root.Base(), bindingDirectory, bindingFilename)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "lease", reason: "launch lease already held",
			prepare: func(t *testing.T, req *ReconcileRequest, _ *reconcileBackend) {
				lease, err := AcquireLease(req.Root, testLaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := lease.Release(); err != nil {
						t.Error(err)
					}
				})
			},
		},
		{
			name: "launcher", reason: "launcher_not_available",
			prepare: func(_ *testing.T, req *ReconcileRequest, _ *reconcileBackend) { req.Launcher = "missing" },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "dry-run-test"}
			req := reconcileFixture(t, backend)
			test.prepare(t, &req, backend)
			trustDryRunPlan(t, &req)
			before := snapshotDryRunTree(t, req.Root.Base())
			result, err := Reconcile(req)
			if err != nil || result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired ||
				!strings.Contains(result.Reason, test.reason) || backend.creates != 0 {
				t.Fatalf("dry-run admission = %#v, creates = %d, err = %v", result, backend.creates, err)
			}
			if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
				t.Fatalf("dry-run changed session state: before=%v after=%v", before, after)
			}
		})
	}
}

// Review of PR #2018: a pending fresh seat replacement must remain unresolved.
func TestReconcileDryRunRefusesUnresolvedFreshSeatReplace(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux}
	req := reconcileFixture(t, backend)
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	const profile = "tmux/darwin/v1"
	binding := BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: profile, LaunchNonce: testLaunchNonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{Agent: "claude", OpaqueID: "resource:test"}}},
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	holder := HolderIdentity{PID: 1, ProcessStart: "1", BootID: "test"}
	attempt := TmuxSeatAttempt{
		PreviousGeneration: "22222222-2222-4222-8222-222222222222", Previous: TmuxSeatProcess{
			Session: "$1", Window: "@1", Pane: "%1", LayoutNonce: testLaunchNonce,
			Server: holder, PaneProcess: holder, Exec: holder,
		}, ExitedAt: "1700000000", Authority: "sha256:" + strings.Repeat("0", 64), FreshReplace: true,
		BaselineBinding: &binding, TargetRevision: "33333333-3333-4333-8333-333333333333",
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	execution := newExecutionFixture(t)
	execution.project, execution.session, execution.cwd = req.ProjectRoot, req.Root.Base(), req.ProjectRoot
	ticket := mustExecutionTicket(t, execution, testLaunchNonce)
	ticket.Backend, ticket.Profile = LauncherTMux, profile
	ticket.RecoverExitedSeat, ticket.RecoveryAttempt = true, &attempt
	if err := WriteExecutionTicket(req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != "seat_replace_unresolved" || backend.creates != 0 {
		t.Fatalf("pending replace preview = %#v, err = %v", result, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("pending replace preview changed session state: before=%v after=%v", before, after)
	}
}

// Review of PR #2018: inspect a present layout without focusing or replacing it.
func TestReconcileDryRunInspectsExistingBinding(t *testing.T) {
	backend := &dryRunCountingBackend{reconcileBackend: &reconcileBackend{name: "dry-run-test", inspect: InspectPresent}}
	req := reconcileFixture(t, backend)
	req.Config.Agents[0] = ProjectAgentConfig{Handle: "pi", Adapter: PiProvider, Command: []string{"pi"}, ResumePolicy: ResumeEnabled}
	req.Adapters = map[string]HarnessAdapter{PiProvider: reconcileAdapter{name: PiProvider, mode: AdapterModeMint, available: true}}
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "pi", State: CaptureReady,
		Identity: ConversationIdentity{Provider: PiProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend.reconcileBackend, testLaunchNonce),
	})
	writeReconcileBinding(t, req, backend.reconcileBackend, backend.Detect().Profile.Identity())
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeWouldAttach ||
		backend.inspectCalls != 1 || backend.focuses != 0 || backend.creates != 0 {
		t.Fatalf("present layout preview = %#v, inspections = %d, focuses = %d, creates = %d, err = %v", result, backend.inspectCalls, backend.focuses, backend.creates, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("present layout preview changed session state: before=%v after=%v", before, after)
	}
}

// A declared seat absent from the binding previews a live join, not an attach-only refusal.
func TestReconcileDryRunPreviewsDeclaredSeatJoin(t *testing.T) {
	backend := &dryRunCountingBackend{reconcileBackend: &reconcileBackend{name: LauncherTMux, inspect: InspectPresent}}
	req := reconcileFixture(t, backend)
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady,
		Identity: ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend.reconcileBackend, testLaunchNonce),
	})
	writeReconcileBinding(t, req, backend.reconcileBackend, backend.Detect().Profile.Identity())
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding.Resources.Resources[0].Agent = "claude"
	lease, err := AcquireLease(req.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(req.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	req.Config.Agents = append(req.Config.Agents, ProjectAgentConfig{Handle: "worker", Adapter: ClaudeProvider, Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
	req.OnLive = map[string]string{}
	for _, agent := range req.Config.Agents {
		req.OnLive[agent.Handle] = OnLiveKeep
	}
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeWouldCreate || backend.creates != 0 {
		t.Fatalf("declared join preview = %#v, creates = %d, err = %v", result, backend.creates, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("declared join preview changed session state")
	}
}

// Review of PR #2018: a whole-layout journal must not return would_create when its
// recorded backend is unavailable.
func TestReconcileDryRunClassifiesWholeLayoutJournal(t *testing.T) {
	backend := &reconcileBackend{name: "dry-run-test"}
	req := reconcileFixture(t, backend)
	writeDryRunWholeLayoutJournal(t, req, backend)
	req.Backends = nil
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != "journaled_launcher_not_available" || backend.creates != 0 {
		t.Fatalf("journal preview = %#v, err = %v", result, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("journal preview changed session state: before=%v after=%v", before, after)
	}
}

// Review of PR #2018: a journal preview and a real launch must use the same
// classification, including launcher mismatch, binding drift and reclaim state.
func TestReconcileDryRunAndRealJournalRefusalsMatch(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		prepare      func(*testing.T, *ReconcileRequest, *reconcileBackend)
		reclaims     int
	}{
		{
			name: "launcher_conflict", reason: "launch_journal_backend_conflict",
			prepare: func(_ *testing.T, req *ReconcileRequest, _ *reconcileBackend) { req.Launcher = "other" },
		},
		{
			name: "binding_changed", reason: "launch_journal_binding_conflict",
			prepare: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				writeReconcileBinding(t, *req, backend, backend.Detect().Profile.Identity())
				binding, present, err := loadOptionalBinding(req.Root)
				if err != nil || !present {
					t.Fatalf("seed binding: %t, %v", present, err)
				}
				binding.LaunchNonce = "33333333-3333-4333-8333-333333333333"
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
			},
		},
		{
			name: "reclaim_incomplete", reason: "launch_recovery_incomplete", reclaims: 1,
			prepare: func(_ *testing.T, _ *ReconcileRequest, backend *reconcileBackend) {
				backend.reclaimAs = ReclaimIncomplete
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "journal-preview"}
			req := reconcileFixture(t, backend)
			writeDryRunWholeLayoutJournal(t, req, backend)
			test.prepare(t, &req, backend)
			trustDryRunPlan(t, &req)
			before := snapshotDryRunTree(t, req.Root.Base())
			dry, dryErr := Reconcile(req)
			if dryErr != nil || dry.AggregateCode != 6 || dry.Outcome != OutcomeActionRequired || dry.Reason != test.reason ||
				backend.reclaims != test.reclaims || backend.creates != 0 {
				t.Fatalf("dry-run classification = %#v, reclaims = %d, creates = %d, err = %v", dry, backend.reclaims, backend.creates, dryErr)
			}
			if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
				t.Fatalf("journal preview changed session state: before=%v after=%v", before, after)
			}
			realRequest := req
			realRequest.DryRun = false
			real, realErr := Reconcile(realRequest)
			if realErr != nil || real.AggregateCode != 6 || real.Outcome != OutcomeActionRequired || real.Reason != test.reason {
				t.Fatalf("real classification = %#v, err = %v", real, realErr)
			}
			if real.Reason != dry.Reason || real.AggregateCode != dry.AggregateCode || backend.reclaims != 2*test.reclaims || backend.creates != 0 {
				t.Fatalf("dry-run and real differ: dry=%#v real=%#v reclaims=%d creates=%d", dry, real, backend.reclaims, backend.creates)
			}
		})
	}
}

// Review of PR #2018: a read-only rebind check must not ask the operator to
// approve an operation that preview will never apply.
func TestReconcileDryRunDoesNotRequestRebindConfirmation(t *testing.T) {
	first := &reconcileBackend{name: "first", inspect: InspectPresent}
	second := &reconcileBackend{name: "second", inspect: InspectPresent}
	req := reconcileFixture(t, first)
	req.Backends[second.name] = second
	writeReconcileBinding(t, req, second, second.Detect().Profile.Identity())
	requested := false
	req.Rebind = true
	req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) {
		requested = true
		return RebindLeave, true, nil
	}
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || requested || first.creates != 0 || second.creates != 0 {
		t.Fatalf("rebind preview = %#v, requested = %t, err = %v", result, requested, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("rebind preview changed session state: before=%v after=%v", before, after)
	}
}

func writeDryRunWholeLayoutJournal(t *testing.T, req ReconcileRequest, backend *reconcileBackend) {
	t.Helper()
	plan, agents, conversations := journalFixturePlan(testLaunchNonce)
	digest, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := NewLaunchJournal(req, backend.name, backend.Detect(), plan, digest, testLaunchNonce, agents, conversations, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// Review of PR #2018: a matching completed journal is recoverable in preview
// and is accepted by the real commit path.
func TestReconcileDryRunMatchingJournalIsRecoverable(t *testing.T) {
	backend := &reconcileBackend{name: "journal-match"}
	req := reconcileFixture(t, backend)
	writeDryRunWholeLayoutJournal(t, req, backend)
	writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
	binding, present, err := loadOptionalBinding(req.Root)
	if err != nil || !present {
		t.Fatalf("seed binding: %t, %v", present, err)
	}
	journal, err := LoadJournal(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	journal.Phase, journal.Binding = JournalCreated, &binding
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	dry, err := Reconcile(req)
	if err != nil || dry.AggregateCode != 0 || dry.Outcome != OutcomeWouldRecover || backend.creates != 0 {
		t.Fatalf("matching journal preview = %#v, err = %v", dry, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("matching journal preview changed session state: before=%v after=%v", before, after)
	}
	realRequest := req
	realRequest.DryRun = false
	real, err := Reconcile(realRequest)
	if err != nil || real.AggregateCode != 0 || real.Outcome != OutcomeCreated {
		t.Fatalf("real matching journal = %#v, err = %v", real, err)
	}
	if _, present, err := loadOptionalJournal(req.Root); err != nil || present {
		t.Fatalf("matching journal was not retired: present = %t, err = %v", present, err)
	}
}

// Review of PR #2018: backend errors use their actual code and reason, not a
// numeric string as every seat's reason.
func TestReconcileDryRunMatchesBackendFailureCodeAndReason(t *testing.T) {
	backend := &dryRunCountingBackend{reconcileBackend: &reconcileBackend{name: "backend-error"}}
	req := reconcileFixture(t, backend)
	backend.invalidProfile = true
	req.Launcher = LauncherAuto
	req.Preferences = []string{backend.name}
	trustDryRunPlan(t, &req)
	before := snapshotDryRunTree(t, req.Root.Base())
	dry, err := Reconcile(req)
	if err != nil || dry.AggregateCode != 1 || dry.Agents[0].Reason != "backend_reconciliation_failed" {
		t.Fatalf("backend failure preview = %#v, err = %v", dry, err)
	}
	if after := snapshotDryRunTree(t, req.Root.Base()); !reflect.DeepEqual(after, before) {
		t.Fatalf("backend failure preview changed session state: before=%v after=%v", before, after)
	}
	realRequest := req
	realRequest.DryRun = false
	real, err := Reconcile(realRequest)
	if err != nil || real.AggregateCode != dry.AggregateCode || real.Reason != dry.Reason || real.Agents[0].Reason != dry.Agents[0].Reason {
		t.Fatalf("backend failure differs: dry=%#v real=%#v err=%v", dry, real, err)
	}
}

type dryRunCountingBackend struct {
	*reconcileBackend
	inspectCalls   int
	invalidProfile bool
}

func (b *dryRunCountingBackend) Detect() DetectResult {
	detect := b.reconcileBackend.Detect()
	if b.invalidProfile {
		detect.Profile.Platform = ""
	}
	return detect
}

func (b *dryRunCountingBackend) Inspect(req InspectRequest) (InspectResult, error) {
	b.inspectCalls++
	return b.reconcileBackend.Inspect(req)
}

func trustDryRunPlan(t *testing.T, req *ReconcileRequest) {
	t.Helper()
	req.DryRun = true
	preview, err := Reconcile(*req)
	if err != nil || preview.Reason != "untrusted_config_digest" || preview.SemanticDigest == "" {
		t.Fatalf("prepare trust through the real plan: %#v, %v", preview, err)
	}
	if err := req.TrustStore.Replace(TrustRecord{SemanticDigest: preview.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
}
