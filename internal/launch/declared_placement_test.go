package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// declaredCurrentWindow is the placement of a declaration with
// layout.target current_window: it names no pane.
func declaredCurrentWindow() *Placement {
	return &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns}
}

func TestRexDeclaredCurrentWindowOpensBesideTheLaunchingPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	tab := fake.sessions[0].Windows[0]
	launcher, before := tab.Panes[0].ID, len(tab.Panes)
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil || binding.Placement.Effective.LauncherPane != launcher || len(tab.Panes) != before+1 {
		t.Fatalf("placement = %+v, panes = %+v, %v", binding.Placement, tab.Panes, err)
	}
}

// otherRexPaneRuns makes another pane of the launcher's tab the one that runs
// the next command.
func otherRexPaneRuns(fake *fakeRex) {
	panes := fake.sessions[0].Windows[0].Panes
	for i := range panes {
		if panes[i].Label == "notes" {
			panes[0], panes[i] = panes[i], panes[0]
			return
		}
	}
}

func TestRexDeclaredCurrentWindowRetryStaysBesideTheRecordedPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	launcher := fake.sessions[0].Windows[0].Panes[0].ID
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	req.CrashHook = func(stage string) error {
		if stage == "backend_created" {
			return errors.New("stop here")
		}
		return nil
	}
	if _, err := Reconcile(req); err == nil {
		t.Fatal("the launch was not interrupted")
	}
	req.CrashHook = nil
	otherRexPaneRuns(fake)
	if result, err := Reconcile(req); err != nil || result.AggregateCode != 0 {
		t.Fatalf("retry = %+v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil || binding.Placement.Effective.LauncherPane != launcher || len(fake.sessions[0].Windows[0].Panes) != 3 {
		t.Fatalf("placement = %+v, panes = %+v, %v", binding.Placement, fake.sessions[0].Windows[0].Panes, err)
	}
}

func TestRexDeclaredCurrentWindowJoinStaysInTheBoundTab(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	before, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(req.Root.Base(), "tester"); err != nil {
		t.Fatal(err)
	}
	tester := req.Config.Agents[0]
	tester.Handle = "tester"
	req.Config.Agents = append(slices.Clone(req.Config.Agents), tester)
	req.OnLive = map[string]string{"claude": OnLiveKeep, "tester": OnLiveKeep}
	otherRexPaneRuns(fake)
	if result, err := Reconcile(req); err != nil || result.AggregateCode != 0 {
		t.Fatalf("join = %+v, %v", result, err)
	}
	requireTesterJoined(t, fake.sessions[0].Windows[0], req, before)
}

func TestResumeDoesNotChooseTheLauncherPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	before := len(fake.sessions[0].Windows[0].Panes)
	req := rexReconcileRequest(t, b)
	req.Placement, req.ResumeOnly = declaredCurrentWindow(), true
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady,
		Identity: ConversationIdentity{Provider: "claude", ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: &ConversationExecutionEvidence{Backend: LauncherRex, Profile: b.Detect().Profile.Identity(), Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: testConversationID},
	})
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason || !strings.Contains(result.Detail, "resume") {
		t.Fatalf("resume = %+v, %v", result, err)
	}
	if _, bound, _ := loadOptionalBinding(req.Root); bound || len(fake.sessions[0].Windows[0].Panes) != before {
		t.Fatalf("bound = %v, panes = %+v", bound, fake.sessions[0].Windows[0].Panes)
	}
}

// Review of PR #2741: a declared target that the launcher cannot place was
// refused by Create with exit 1, after the journal and tickets were written,
// and a dry run reported success.
func TestDeclaredTargetTheLauncherCannotPlaceRefusesBeforeAnyWrite(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	req.Placement = &Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns}
	// The launch runs first: it records the trust that a dry run requires.
	for _, dryRun := range []bool{false, true} {
		req.DryRun = dryRun
		result, err := Reconcile(req)
		if err != nil || result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired || result.Reason != PlacementUnsupportedReason {
			t.Fatalf("dry run %v = %+v, %v", dryRun, result, err)
		}
		_, journaled, _ := loadOptionalJournal(req.Root)
		if _, ticketErr := LoadExecutionTicket(req.Root, "claude"); journaled || ticketErr == nil || rexLaunchedTabs(fake) != 0 {
			t.Fatalf("dry run %v wrote state: journal = %v, ticket = %v", dryRun, journaled, ticketErr)
		}
	}
}

// Review of PR #2741: a rebind that closes the running layout closed it
// before the placement check, so a launcher that cannot place the declared
// target left no team open. Review of PR #2752: the refusal named no launcher.
func TestRebindKeepsTheRunningLayoutWhenTheNewLauncherCannotPlaceTheTarget(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	req.Launcher, req.Rebind, req.Placement = LauncherTMux, true, declaredCurrentWindow()
	req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindClose, true, nil }
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason || result.Backend != LauncherTMux || result.Close != nil || rexLaunchedTabs(fake) != 1 {
		t.Fatalf("rebind = %+v, %v, tabs = %d", result, err, rexLaunchedTabs(fake))
	}
}

// rebindProfileBackend represents a changed launcher generation. It keeps the
// concrete backend's create, inspect, close and launcher-pane implementations.
type rebindProfileBackend struct {
	Backend
	launcher string
}

func (b rebindProfileBackend) launcherPane() (string, error) {
	if b.launcher != "" {
		return b.launcher, nil
	}
	return b.Backend.(launcherPaneFinder).launcherPane()
}

func (b rebindProfileBackend) Detect() DetectResult {
	detect := b.Backend.Detect()
	detect.Profile.Version++
	return detect
}

// Review of PR #2752: a rebind discarded the launcher pane admitted before
// close, then failed to resolve it after closing the layout that contained it.
func TestRexRebindRefusesBeforeClosingTheLaunchersLayout(t *testing.T) {
	for _, uppercase := range []bool{false, true} {
		name := "bound launcher pane"
		if uppercase {
			name = "uppercase launcher pane id"
		}
		t.Run(name, func(t *testing.T) {
			b, fake := newFakeRexBackend(t)
			tab := fake.sessions[0].Windows[0]
			req := rexReconcileRequest(t, b)
			req.Placement = declaredCurrentWindow()
			if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
				t.Fatalf("launch = %+v, %v", result, err)
			}
			before, err := LoadBinding(req.Root)
			if err != nil {
				t.Fatal(err)
			}
			launcher := tab.Panes[len(tab.Panes)-1].ID
			for i := range tab.Panes {
				if tab.Panes[i].ID == launcher {
					tab.Panes[0], tab.Panes[i] = tab.Panes[i], tab.Panes[0]
					break
				}
			}
			storedBefore := before
			if uppercase {
				launcher = "block:" + strings.ToUpper(strings.TrimPrefix(launcher, "block:"))
				tab.Panes[0].ID = launcher
			}
			rebind := rebindProfileBackend{Backend: b}
			if uppercase {
				rebind.launcher = launcher
			}
			req.Backends[LauncherRex] = rebind
			req.Rebind = true
			req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindClose, true, nil }
			result, err := Reconcile(req)
			if err != nil || result.AggregateCode != 6 || result.Reason != PlacementUnsupportedReason || result.Close != nil {
				t.Fatalf("rebind = %+v, %v", result, err)
			}
			if !strings.Contains(result.Detail, "outside the team") || rexLaunchedTabs(fake) != 0 {
				t.Fatalf("remedy = %q, tabs = %d", result.Detail, rexLaunchedTabs(fake))
			}
			after, err := LoadBinding(req.Root)
			if err != nil || !reflect.DeepEqual(after, storedBefore) {
				t.Fatalf("binding after refusal = %+v, want %+v, %v", after, storedBefore, err)
			}
		})
	}
}

// Post-merge audit of #2773: a Rex close removes only Rex blocks, so a tmux
// launcher is outside that layout even when REX_BLOCK names a closed block.
func TestRexRebindToTmuxLauncherDoesNotCheckRexMembership(t *testing.T) {
	for _, test := range []struct{ name, rexBlock string }{{"REX_BLOCK unset", ""}, {"stale REX_BLOCK", "inside"}} {
		t.Run(test.name, func(t *testing.T) {
			b, fake := newFakeRexBackend(t)
			req := rexReconcileRequest(t, b)
			tmux := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent, createErr: errors.New("test stop after tmux create")}
			req.Backends[LauncherTMux] = tmux
			if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
				t.Fatalf("launch = %+v, %v", result, err)
			}
			req.Backends[LauncherTMux] = rebindProfileBackend{Backend: tmux, launcher: "%1"}
			if test.rexBlock == "inside" {
				t.Setenv("REX_BLOCK", fake.sessions[1].Windows[0].Panes[0].ID)
			}
			req.Launcher, req.Rebind, req.Placement = LauncherTMux, true, declaredCurrentWindow()
			req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindClose, true, nil }
			result, err := Reconcile(req)
			if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "test stop after tmux create" || tmux.creates != 1 {
				t.Fatalf("tmux rebind = %+v, %v, creates = %d; want one create then the test error", result, err, tmux.creates)
			}
		})
	}
}

// Post-merge audit of #2773: with the leave disposition nothing closes, so the
// launcher-in-layout refusal must not fire before the owner is asked.
func TestRexRebindLeaveIsNotRefusedForTheLauncherPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	tab := fake.sessions[0].Windows[0]
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	launcher := tab.Panes[len(tab.Panes)-1].ID
	for i := range tab.Panes {
		if tab.Panes[i].ID == launcher {
			tab.Panes[0], tab.Panes[i] = tab.Panes[i], tab.Panes[0]
			break
		}
	}
	req.Backends[LauncherRex] = rebindProfileBackend{Backend: b}
	req.Rebind = true
	asked := false
	req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) {
		asked = true
		return RebindLeave, true, nil
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if !asked || result.Reason == PlacementUnsupportedReason || strings.Contains(result.Detail, "outside the team") {
		t.Fatalf("leave rebind refused before the disposition prompt: %+v", result)
	}
}

// Review of PR #2741: a journal that moved here from another host gave the
// launch that host's pane id, so the team could open beside an unrelated
// local pane.
func TestDeclaredCurrentWindowIgnoresThePaneOfAForeignJournal(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	journal, err := LoadJournal(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	journal.Placement.Requested = &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: "%9"}
	journal.Placement.Effective = *journal.Placement.Requested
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
	activateDestination(t, req.Root)
	admission, err := zapgate.Admit(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	req.Placement = declaredCurrentWindow()
	result, err := Reconcile(req)
	if err != nil || result.Reason != PlacementUnsupportedReason || backend.creates != 0 {
		t.Fatalf("launch = %+v, %v, creates = %d", result, err, backend.creates)
	}
}

func TestTmuxDeclaredCurrentWindow(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	server := NewTmuxBackend("tmux")
	server.socketName = fmt.Sprintf("amq-declared-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { stopTmuxTestServer(t, server) })
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	out, err := server.run(ctx, server.args("new-session", "-d", "-s", "host", "-P", "-F", "#{pane_id}")...)
	if err != nil {
		t.Fatal(err)
	}
	launcher := strings.TrimSpace(out)
	for _, tc := range []struct {
		name string
		pane string
		want string
	}{
		{name: "inside a pane", pane: launcher},
		{name: "no pane", want: PlacementUnsupportedReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := NewTmuxBackend("tmux")
			backend.focus = func(context.Context, string) error { return nil }
			backend.getenv = func(name string) string {
				switch name {
				case "TMUX":
					return server.socketPath() + ",1,0"
				case "TMUX_PANE":
					return tc.pane
				}
				return os.Getenv(name)
			}
			req := reconcileFixture(t, backend)
			req.AMQPath, req.HostIdentity = writeTmuxSleepAMQ(t), backend.Detect().HostIdentity
			req.Placement = declaredCurrentWindow()
			result, err := Reconcile(req)
			if err != nil || result.Reason != tc.want {
				t.Fatalf("launch = %+v, %v", result, err)
			}
			binding, present, err := loadOptionalBinding(req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				if present || !strings.Contains(result.Detail, "TMUX_PANE") {
					t.Fatalf("refusal = %+v, bound = %v", result, present)
				}
				return
			}
			if result.Outcome != OutcomeCreated || binding.Placement.Effective.LauncherPane != launcher {
				t.Fatalf("launch = %+v, placement = %+v", result, binding.Placement)
			}
		})
	}
}
