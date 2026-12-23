package launch

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Each row is a join that the pre-merge review of --on-live found broken.
func TestReconcileOnLiveKeepJoin(t *testing.T) {
	ready := func(t *testing.T, req ReconcileRequest, backend *reconcileBackend, handle string) {
		writeReconcileConversation(t, req, ConversationRecord{
			Version: ConversationVersion, Handle: handle, State: CaptureReady, LaunchNonce: testLaunchNonce,
			Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
			ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
		})
	}
	for _, test := range []struct {
		name    string
		arrange func(*testing.T, *ReconcileRequest, *reconcileBackend)
		opened  []string
		outcome Outcome
		reason  string
		remedy  string
	}{
		{
			name: "a running seat has no saved conversation yet",
			arrange: func(t *testing.T, req *ReconcileRequest, _ *reconcileBackend) {
				req.Adapters["claude"] = reconcileAdapter{name: "claude", mode: AdapterModeCapture, available: true}
				writeReconcileConversation(t, *req, ConversationRecord{
					Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: testLaunchNonce,
				})
			},
			opened: []string{"tester"}, outcome: OutcomeCreated,
		},
		{
			name: "the new seat resumes its saved conversation",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				ready(t, *req, backend, "tester")
			},
			opened: []string{"tester"}, outcome: OutcomeCreated,
		},
		{
			name: "this machine cannot run the missing seat",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				req.Config.Agents[1].Adapter, req.Config.Agents[1].Command = "codex", []string{"codex"}
				req.Adapters["codex"] = reconcileAdapter{name: "codex", mode: AdapterModeMint}
			},
			outcome: OutcomeAttached,
		},
		{
			name: "the launch names another launcher",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				req.Launcher = "other"
				req.Backends = maps.Clone(req.Backends)
				req.Backends["other"] = &reconcileBackend{name: "other", inspect: InspectAbsent}
			},
			outcome: OutcomeActionRequired, reason: "present_binding_incompatible",
		},
		{
			name: "apply holds the lease of the running layout",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				held, err := AcquireLease(req.Root, testLaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = held.Release() })
				req.HeldLease = held
			},
			opened: []string{"tester"}, outcome: OutcomeCreated,
		},
		{
			// Review of PR #2741: the refusal did not say that the declared
			// target is what blocks the join.
			name: "the declaration names a placement target",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				req.Placement = &Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns}
			},
			outcome: OutcomeActionRequired, reason: PlacementUnsupportedReason, remedy: "layout.target",
		},
		{
			// Review of PR #2752: with consultants the remedy named a target
			// and a layout type that the declaration does not have.
			name: "the declaration has consultants",
			arrange: func(t *testing.T, req *ReconcileRequest, backend *reconcileBackend) {
				ready(t, *req, backend, "claude")
				req.Placement = &Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}}
			},
			outcome: OutcomeActionRequired, reason: PlacementUnsupportedReason, remedy: "consultants; close",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectPresent}
			req := reconcileFixture(t, backend)
			tester := req.Config.Agents[0]
			tester.Handle = "tester"
			req.Config.Agents = append(req.Config.Agents, tester)
			req.OnLive = map[string]string{"claude": OnLiveKeep, "tester": OnLiveKeep}
			lease, err := AcquireLease(req.Root, testLaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			before := BindingRecord{
				Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
				Profile: backend.Detect().Profile.Identity(), LaunchNonce: testLaunchNonce,
				Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: "resource:claude", Agent: "claude"}}},
			}
			if err := WriteBinding(req.Root, lease, before); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			test.arrange(t, &req, backend)
			result, err := Reconcile(req)
			if err != nil || result.Outcome != test.outcome || result.Reason != test.reason || !slices.Equal(backend.planHandles, test.opened) {
				t.Fatalf("launch = %+v, %v, opened %v", result, err, backend.planHandles)
			}
			if !strings.Contains(result.Remedy, test.remedy) {
				t.Fatalf("remedy = %q", result.Remedy)
			}
			if test.outcome != OutcomeActionRequired && result.AggregateCode != 0 {
				t.Fatalf("exit code = %d", result.AggregateCode)
			}
			after, err := LoadBinding(req.Root)
			if err != nil || (after.EffectiveGeneration() != before.EffectiveGeneration()) != (len(test.opened) > 0) {
				t.Fatalf("generation = %s, was %s, %v", after.EffectiveGeneration(), before.EffectiveGeneration(), err)
			}
		})
	}
}
