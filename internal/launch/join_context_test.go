package launch

import (
	"errors"
	"os"
	"testing"
)

func seedJoinJournalContext(t *testing.T, requestContext, baselineContext map[string]string) (ReconcileRequest, *reconcileBackend) {
	t.Helper()
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectPresent}
	request := reconcileFixture(t, backend)
	request.Config.Agents[0].ResumePolicy = ResumeFresh
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh})
	request.CallerContext = requestContext
	crash := errors.New("injected crash")
	request.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return crash
		}
		return nil
	}
	if _, err := Reconcile(request); !errors.Is(err, crash) {
		t.Fatalf("seed crash = %v", err)
	}
	request.CrashHook = nil
	journal, err := LoadJournal(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	sessionName, err := tmuxSessionName(journal.ProjectIdentity, journal.Session)
	if err != nil {
		t.Fatal(err)
	}
	join := BindingRecord{Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host:test", InstanceIdentity: "instance:test",
		Profile: journal.Profile, LaunchNonce: testLaunchNonce, CallerContext: baselineContext,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{{OpaqueID: tmuxSessionResource("$1", sessionName)}, {OpaqueID: tmuxPaneResource("%1"), Agent: "claude"}}}}
	journal.JoinBinding, journal.JoinKept = &join, []string{"claude"}
	kept := ConversationRecord{Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: "0192a3c4-0000-7000-8000-000000000001"}
	lease, err := AcquireLease(request.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{WriteBinding(request.Root, lease, join), WriteJournal(request.Root, lease, journal), WriteConversation(request.Root, lease, kept)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return request, backend
}

func TestSeatAddRefusesAbsentLayout(t *testing.T) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeFresh})
	request.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep}
	request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	result, err := Reconcile(request)
	if err != nil || result.Reason != "seat_add_layout_not_live" || result.Remedy != "run amq launch first" || backend.creates != 0 {
		t.Fatalf("add without live layout = %+v, creates=%d, %v", result, backend.creates, err)
	}
}

func TestJoinCrashRecoveryAllowsDifferentCallerContexts(t *testing.T) {
	for _, tc := range []struct {
		name              string
		request, baseline map[string]string
	}{
		{name: "same nil"},
		{name: "request context", request: map[string]string{"app": "two"}},
		{name: "baseline context", baseline: map[string]string{"app": "one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, backend := seedJoinJournalContext(t, tc.request, tc.baseline)
			crash := errors.New("injected crash")
			request.CrashHook = func(stage string) error {
				if stage == "binding_written" {
					return crash
				}
				return nil
			}
			_, _ = Reconcile(request)
			request.CrashHook = nil
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != 0 || backend.creates != 1 {
				t.Fatalf("join recovery = %+v, creates=%d, %v", result, backend.creates, err)
			}
			if _, err := LoadJournal(request.Root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("join journal remains: %v", err)
			}
		})
	}
}
