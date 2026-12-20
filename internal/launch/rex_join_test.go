package launch

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// runningRexLayout launches the declared seat and then declares tester too.
func runningRexLayout(t *testing.T) (*fakeRex, ReconcileRequest, BindingRecord) {
	t.Helper()
	return runningRexLayoutAt(t, false)
}

// runningRexLayoutAt launches beside the user's pane when beside is set.
func runningRexLayoutAt(t *testing.T, beside bool) (*fakeRex, ReconcileRequest, BindingRecord) {
	t.Helper()
	b, fake := newFakeRexBackend(t)
	request := rexReconcileRequest(t, b)
	if beside {
		request.Placement = &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: fake.sessions[0].Windows[0].Panes[0].ID}
	}
	if result, err := Reconcile(request); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "tester"); err != nil {
		t.Fatal(err)
	}
	tester := request.Config.Agents[0]
	tester.Handle = "tester"
	request.Config.Agents = append(slices.Clone(request.Config.Agents), tester)
	request.OnLive = map[string]string{"claude": OnLiveKeep, "tester": OnLiveKeep}
	return fake, request, binding
}

func requireTesterJoined(t *testing.T, tab *fakeRexWindow, request ReconcileRequest, before BindingRecord) {
	t.Helper()
	last := tab.Panes[len(tab.Panes)-1]
	seats := 0
	for _, pane := range tab.Panes {
		if pane.Label == "tester" {
			seats++
		}
	}
	if seats != 1 || last.Label != "tester" {
		t.Fatalf("panes = %+v", tab.Panes)
	}
	after, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := findBoundResource(after, before.Resources.Resources[1].Agent)
	added, count := findBoundResource(after, "tester")
	if after.LaunchNonce != before.LaunchNonce || kept != before.Resources.Resources[1] ||
		count != 1 || "block:"+strings.TrimPrefix(added.OpaqueID, rexBlockPrefix) != last.ID {
		t.Fatalf("binding = %+v, want %+v plus tester", after.Resources, before.Resources)
	}
	if _, present, err := loadOptionalJournal(request.Root); err != nil || present {
		t.Fatalf("journal = %v, %v", present, err)
	}
}

func TestRexLaunchOpensNewlyDeclaredSeatInRunningLayout(t *testing.T) {
	fake, request, before := runningRexLayout(t)
	keptTicket, err := LoadExecutionTicket(request.Root, request.Config.Agents[0].Handle)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("join = %+v, %v", result, err)
	}
	requireTesterJoined(t, fake.launched(), request, before)
	if ticket, err := LoadExecutionTicket(request.Root, keptTicket.Handle); err != nil || !reflect.DeepEqual(ticket, keptTicket) {
		t.Fatalf("kept ticket = %+v, %v", ticket, err)
	}
	if ticket, err := LoadExecutionTicket(request.Root, "tester"); err != nil || ticket.State != ExecutionPending {
		t.Fatalf("tester ticket = %+v, %v", ticket, err)
	}
}

func TestRexJoinRetryAfterCrashOpensNoSecondPane(t *testing.T) {
	fake, request, before := runningRexLayout(t)
	request.CrashHook = func(stage string) error {
		if stage == "join_delta_written:tester" {
			return errors.New("stop here")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("the join was not interrupted")
	}
	request.CrashHook = nil
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 {
		t.Fatalf("retry = %+v, %v", result, err)
	}
	requireTesterJoined(t, fake.launched(), request, before)
}

// Review finding (PR #2770 maintainer review): a retry minted a new nonce instead of reusing the journal one.
func TestRexJoinRetryReusesJournalNonce(t *testing.T) {
	fake, request, before := runningRexLayout(t)
	request.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return errors.New("stop after journal write")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("the join was not interrupted")
	}
	journal, err := LoadJournal(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	if journal.JoinBinding == nil || journal.JoinBinding.LaunchNonce != before.LaunchNonce || binding.LaunchNonce != before.LaunchNonce || journal.LaunchNonce == before.LaunchNonce {
		t.Fatalf("crash journal nonce=%q binding=%q join=%+v", journal.LaunchNonce, binding.LaunchNonce, journal.JoinBinding)
	}
	request.CrashHook = nil
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("retry = %+v, %v", result, err)
	}
	updated, err := LoadBinding(request.Root)
	if err != nil || updated.Revision != journal.LaunchNonce {
		t.Fatalf("retry generation = %q, journal nonce = %q, error=%v", updated.Revision, journal.LaunchNonce, err)
	}
	requireTesterJoined(t, fake.launched(), request, before)
}

// Regression (pre-merge review of the Rex join): the agent of a pane that an
// interrupted join opened exits without a binding, and the retry reported that
// seat as created.
func TestRexJoinRetryReopensSeatThatDidNotStart(t *testing.T) {
	for _, stage := range []string{"join_delta_written:tester", "journal_created"} {
		t.Run(stage, func(t *testing.T) { testRexJoinRetryReopensSeat(t, stage) })
	}
}

func testRexJoinRetryReopensSeat(t *testing.T, crashStage string) {
	fake, request, before := runningRexLayout(t)
	request.CrashHook = func(stage string) error {
		if stage == crashStage {
			return errors.New("stop here")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("the join was not interrupted")
	}
	request.CrashHook = nil
	tab := fake.launched()
	dead := tab.Panes[1].ID
	tab.Panes[1].Exit, tab.Panes[1].PID = new(int), 0
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 6 || !strings.Contains(result.Reason, dead) {
		t.Fatalf("retry beside the exited pane = %+v, %v", result, err)
	}
	tab.Panes = tab.Panes[:1]
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 || tab.Panes[1].ID == dead {
		t.Fatalf("retry after closing it = %+v, %v", result, err)
	}
	requireTesterJoined(t, fake.launched(), request, before)
}

func TestRexJoinRetryAfterLostReplyNamesThePaneToClose(t *testing.T) {
	for name, beside := range map[string]bool{"in a tab of its own": false, "beside the launching pane": true} {
		t.Run(name, func(t *testing.T) {
			fake, request, before := runningRexLayoutAt(t, beside)
			fake.lostReply = "replace_absent"
			if result, err := Reconcile(request); err != nil || result.AggregateCode != 6 {
				t.Fatalf("join with a lost reply = %+v, %v", result, err)
			}
			fake.lostReply = ""
			tab := fake.sessions[0].Windows[0]
			if !beside {
				tab = fake.launched()
			}
			last := len(tab.Panes) - 1
			stray := tab.Panes[last].ID
			if result, err := Reconcile(request); err != nil || result.AggregateCode != 6 || !strings.Contains(result.Reason, stray) || len(tab.Panes) != last+1 {
				t.Fatalf("retry beside the stray pane = %+v, %v", result, err)
			}
			tab.Panes = tab.Panes[:last]
			if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 {
				t.Fatalf("retry after closing it = %+v, %v", result, err)
			}
			requireTesterJoined(t, tab, request, before)
		})
	}
}

// Regression (live run of the Rex join): the ticket of a joined seat named its
// own launch instead of the layout it joined, so seat remove and launch close
// refused it, and with recover_exited_seats its agent did not start.
func TestRexJoinedSeatBelongsToTheRunningLayout(t *testing.T) {
	for _, recover := range []bool{false, true} {
		_, request, before := runningRexLayout(t)
		request.Config.RecoverExitedSeats = recover
		if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 {
			t.Fatalf("join = %+v, %v", result, err)
		}
		binding, err := LoadBinding(request.Root)
		if err != nil {
			t.Fatal(err)
		}
		bound, _ := findBoundResource(binding, "tester")
		wrapper := &rexRecoveryFixture{request: request}
		wrapper.acknowledge(t, "tester", "block:"+strings.TrimPrefix(bound.OpaqueID, rexBlockPrefix))
		ticket, err := LoadExecutionTicket(request.Root, "tester")
		if err != nil || ticket.State != ExecutionAcknowledged || ticket.RexSeat.Layout != before.LaunchNonce {
			t.Fatalf("recover=%v: ticket = %+v, %v", recover, ticket, err)
		}
		if err := validateSeatTicketForBinding(request.Root, binding, bound, ticket); err != nil {
			t.Fatalf("recover=%v: %v", recover, err)
		}
	}
}

// Regression (pre-merge review of the Rex join): after an interrupted join, a
// running pane that closed blocked every retry, and a failed inventory read
// dropped the journal of a pane that the join may have opened.
func TestRexJoinRetryKeepsItsJournalAndFinishesWithoutAClosedPane(t *testing.T) {
	fake, request, _ := runningRexLayout(t)
	request.CrashHook = func(stage string) error {
		if stage == "join_delta_written:tester" {
			return errors.New("stop here")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("the join was not interrupted")
	}
	request.CrashHook = nil
	fake.inventoryErr = errors.New("rex do: timeout")
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 6 {
		t.Fatalf("retry without an inventory = %+v, %v", result, err)
	}
	if _, present, err := loadOptionalJournal(request.Root); err != nil || !present {
		t.Fatalf("journal = %v, %v", present, err)
	}
	fake.inventoryErr = nil
	tab := fake.launched()
	tab.Panes = tab.Panes[1:]
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 {
		t.Fatalf("retry without the closed pane = %+v, %v", result, err)
	}
	if binding, err := LoadBinding(request.Root); err != nil || len(unboundHandles(binding, request.Config)) != 0 {
		t.Fatalf("binding = %+v, %v", binding, err)
	}
}

// Regression (pre-merge review of the Rex join): adding a seat erased the caller
// context of a layout that another tool launched.
func TestRexJoinRefusesAnotherCallerContext(t *testing.T) {
	fake, request, _ := runningRexLayout(t)
	request.CallerContext = map[string]string{"run": "1"}
	if result, err := Reconcile(request); err != nil || result.Reason != callerContextDiffersReason || len(fake.launched().Panes) != 1 {
		t.Fatalf("join = %+v, %v", result, err)
	}
}

// Regression (review of #2650): a join hid that it could not read which kept
// seats exited.
func TestRexJoinReportsExitedSeatsOrRefuses(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "lead")
	if err := fsq.EnsureAgentDirs(f.request.Root.Base(), "tester"); err != nil {
		t.Fatal(err)
	}
	f.exit(t, "lead")
	request := f.request
	tester := request.Config.Agents[0]
	tester.Handle = "tester"
	request.Config.Agents = append(slices.Clone(request.Config.Agents), tester)
	request.OnLive = map[string]string{"lead": OnLiveKeep, "tester": OnLiveKeep}
	f.fake.processErr = "injected failure"
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 6 || len(f.fake.launched().Panes) != 1 {
		t.Fatalf("join without readable panes = %+v, %v", result, err)
	}
	f.fake.processErr = ""
	result, err := Reconcile(request)
	if err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("join = %+v, %v", result, err)
	}
	if i := slices.IndexFunc(result.Agents, func(agent AgentReconcileResult) bool { return agent.Handle == "lead" }); i < 0 || result.Agents[i].Reason != exitedSeatRerunReason {
		t.Fatalf("agents = %+v", result.Agents)
	}
}

func unboundHandles(binding BindingRecord, cfg ProjectConfig) []string {
	var handles []string
	for _, agent := range cfg.Agents {
		if _, count := findBoundResource(binding, agent.Handle); count == 0 {
			handles = append(handles, agent.Handle)
		}
	}
	return handles
}
