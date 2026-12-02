package launch

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// rexRecoveryFixture is a launched Rex layout whose seats were acknowledged by
// their wrappers. A replacement pane's wrapper acknowledges its ticket the
// first time the launch reads that pane's process.
type rexRecoveryFixture struct {
	request ReconcileRequest
	backend *RexBackend
	fake    *fakeRex
	// replaced lists, in order, the handles whose replacement wrapper ran.
	replaced []string
	// wrapper, when set, runs instead of the replacement's acknowledgement.
	wrapper func(handle, block string)
}

func newRexRecoveryFixture(t *testing.T, optIn bool, handles ...string) *rexRecoveryFixture {
	t.Helper()
	b, fake := newFakeRexBackend(t)
	b.healthTimeout, b.healthPoll = 200*time.Millisecond, time.Millisecond
	r := rexReconcileRequest(t, b)
	r.Root = tmuxTestRoot(t, handles...)
	r.Config.RecoverExitedSeats = optIn
	r.Adapters[ClaudeProvider] = ghosttyTestClaude{reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	r.Adapters["grok"] = reconcileAdapter{name: "grok", mode: AdapterModeMint, available: true}
	r.AMQPath = writeGhosttySleepAMQ(t)
	r.Config.Agents = nil
	for _, h := range handles {
		adapter := ClaudeProvider
		if h == "grok" {
			adapter = "grok"
		}
		r.Config.Agents = append(r.Config.Agents, ProjectAgentConfig{Handle: h, Adapter: adapter, Command: []string{adapter}, ResumePolicy: ResumeEnabled})
	}
	if result, err := Reconcile(r); err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("first launch = %+v, %v", result, err)
	}
	f := &rexRecoveryFixture{request: r, backend: b, fake: fake}
	for _, h := range handles {
		f.acknowledge(t, h, f.pane(t, h))
	}
	f.request.Config.RecoverExitedSeats = true
	saved := map[string]string{}
	for _, h := range handles {
		record, err := LoadConversation(r.Root, h)
		if err != nil {
			t.Fatal(err)
		}
		saved[h] = record.Identity.ID
	}
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			return "", nil
		}
		if ticket.ConversationID != saved[ticket.Handle] {
			return "", errors.New("provider has another conversation")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	initial := map[string]bool{}
	for _, pane := range fake.launched().Panes {
		initial[pane.ID] = true
	}
	fake.onProcess = func(block string) {
		if initial[block] {
			return
		}
		initial[block] = true
		handle := ""
		for _, pane := range fake.launched().Panes {
			if pane.ID == block {
				handle = pane.Label
			}
		}
		f.replaced = append(f.replaced, handle)
		if f.wrapper != nil {
			f.wrapper(handle, block)
			return
		}
		f.acknowledge(t, handle, block)
	}
	return f
}

// acknowledge runs the seat's wrapper as Rex starts it in pane block.
func (f *rexRecoveryFixture) acknowledge(t *testing.T, handle, block string) {
	t.Helper()
	t.Setenv("REX_BLOCK", block)
	ticket, err := LoadExecutionTicket(f.request.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{}
	for k, v := range ticket.TargetEnv {
		env = append(env, k+"="+v)
	}
	if _, err := PrepareExecution(f.request.Root, handle, ticket.LaunchNonce, ExecutionEnvelope{Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
		ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution}); err != nil {
		t.Fatal(err)
	}
}

// pane is the Rex pane id the binding names for handle.
func (f *rexRecoveryFixture) pane(t *testing.T, handle string) string {
	t.Helper()
	_, id, err := rexSeatIndex(f.binding(t), handle)
	if err != nil {
		t.Fatal(err)
	}
	return "block:" + id
}

func (f *rexRecoveryFixture) binding(t *testing.T) BindingRecord {
	t.Helper()
	b, err := LoadBinding(f.request.Root)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// exit ends the program of handle's pane: Rex keeps the pane and reports
// last_exit, and the recorded exec holder is gone.
func (f *rexRecoveryFixture) exit(t *testing.T, handle string) {
	t.Helper()
	block := f.pane(t, handle)
	tab := f.fake.launched()
	i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
	code := 3
	tab.Panes[i].Exit, tab.Panes[i].PID = &code, 0
	f.editTicket(t, handle, func(ticket *ExecutionTicket) {
		// A reused PID with another process start proves the holder exited.
		if ticket.RexSeat != nil {
			ticket.RexSeat.Holder.ProcessStart = "previous process start"
		}
	})
}

func (f *rexRecoveryFixture) editTicket(t *testing.T, handle string, edit func(*ExecutionTicket)) {
	t.Helper()
	ticket, err := LoadExecutionTicket(f.request.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	l, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	if err := l.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	edit(&ticket)
	if err := writeExecutionTicket(f.request.Root, l, ticket, false); err != nil {
		t.Fatal(err)
	}
}

func TestRexLaunchRecoversExitedSeats(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exited   []string
		optOut   bool
		handles  []string
		arm      func(*testing.T, *rexRecoveryFixture)
		replaced []string
		reason   string
		evidence string
	}{
		{name: "healthy layout is focused"},
		{name: "exited seat is replaced in its place", exited: []string{"first"}, replaced: []string{"first"}},
		// The declaration lists the seats in the reverse of their tab order.
		{name: "exited seats recover in declaration order", exited: []string{"first", "second"}, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.request.Config.Agents = []ProjectAgentConfig{f.request.Config.Agents[1], f.request.Config.Agents[0]}
		}, replaced: []string{"second", "first"}},
		{name: "layout made without recover_exited_seats", exited: []string{"first"}, optOut: true,
			reason: "seat first: managed exec evidence for this project and session is missing"},
		{name: "previous wake still live", exited: []string{"first"}, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			check := f.request.CheckSeatRuntime
			f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
				if state == SeatExited {
					return "", errors.New("previous wake is valid; inspect amq wake check --me first")
				}
				return check(ticket, state)
			}
		}, reason: "seat first: previous wake is valid"},
		{name: "no saved conversation", exited: []string{"first"}, arm: func(t *testing.T, f *rexRecoveryFixture) {
			record, err := LoadConversation(f.request.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			record.State, record.Reason = CaptureStale, "session expired"
			lease, err := AcquireLease(f.request.Root, record.LaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lease.Release() }()
			if err := lease.LockHandles("first"); err != nil {
				t.Fatal(err)
			}
			if err := WriteConversation(f.request.Root, lease, record); err != nil {
				t.Fatal(err)
			}
		}, reason: "seat first: missing bound pane or saved conversation"},
		{name: "provider without runtime evidence", handles: []string{"first", "grok"}, exited: []string{"grok"},
			reason: "seat grok: runtime conversation evidence unavailable for grok"},
		// PR #1864 review: one opted-in seat whose ticket does not read, and a
		// pane read that fails, read as nothing to recover.
		{name: "ticket does not read", handles: []string{"first"}, exited: []string{"first"}, arm: func(t *testing.T, f *rexRecoveryFixture) {
			if err := os.Chmod(ExecutionTicketPath(f.request.Root.Base(), "first"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.fake.processErr = "stream is not attached (status=409)"
		}, reason: "seat first: cannot read the execution ticket", evidence: "permissions are 0644"},
		// PR #1864 review, defensive: Rex has not been seen to report last_exit
		// beside a running child, and such an answer is not an exited pane.
		{name: "pane reports last_exit and a running child", exited: []string{"first"}, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			tab := f.fake.launched()
			tab.Panes[0].PID = os.Getpid()
		}, reason: "seat first: cannot inspect the bound panes", evidence: "reports last_exit and a running process"},
		{name: "pane read fails", exited: []string{"first"}, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.processErr = "stream is not attached (status=409)"
		}, reason: "seat first: cannot inspect the bound panes", evidence: "stream is not attached"},
		{name: "tab gains a pane before the replacement", exited: []string{"first"}, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.onReplace = func() {
				tab := f.fake.launched()
				tab.Panes = append(tab.Panes, fakeRexPane{ID: f.fake.nextID("block"), Label: "user", Creator: rexTerminalCreator, PID: os.Getpid()})
			}
		}, reason: "seat first: the bound tab changed; nothing changed"},
		{name: "launch under a held lease", exited: []string{"first"}, arm: func(t *testing.T, f *rexRecoveryFixture) {
			nonce, err := generateNonce()
			if err != nil {
				t.Fatal(err)
			}
			if f.request.HeldLease, err = AcquireLease(f.request.Root, nonce); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.request.HeldLease.Release() })
		}, reason: "seat first: explicit launch with its own lease required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handles := tc.handles
			if handles == nil {
				handles = []string{"first", "second"}
			}
			f := newRexRecoveryFixture(t, !tc.optOut, handles...)
			for _, h := range tc.exited {
				f.exit(t, h)
			}
			if tc.arm != nil {
				tc.arm(t, f)
			}
			before := f.binding(t)
			tab := f.fake.launched()
			directions, panes := slices.Clone(tab.Directions), slices.Clone(tab.Panes)
			got, err := Reconcile(f.request)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.replaced, tc.replaced) {
				t.Fatalf("replaced %v, want %v; result %+v", f.replaced, tc.replaced, got)
			}
			if tc.reason != "" {
				_, intent, err := loadOptionalJournal(f.request.Root)
				if got.Outcome != OutcomeActionRequired || got.AggregateCode != 6 || !strings.Contains(got.Reason, tc.reason) || !strings.Contains(got.Evidence, tc.evidence) ||
					!reflect.DeepEqual(before, f.binding(t)) || !reflect.DeepEqual(tab.Panes[:len(panes)], panes) || intent || err != nil {
					t.Fatalf("result %+v, want refusal %q without a change (intent %v, %v)", got, tc.reason, intent, err)
				}
				return
			}
			if len(tc.exited) == 0 {
				if got.Outcome != OutcomeAttached || f.fake.focused == "" {
					t.Fatalf("healthy layout: %+v", got)
				}
				return
			}
			after := f.binding(t)
			if got.Outcome != OutcomeRecovered || got.AggregateCode != 0 || !reflect.DeepEqual(tab.Directions, directions) || len(tab.Panes) != len(panes) {
				t.Fatalf("result %+v, directions %v -> %v, panes %d -> %d", got, directions, tab.Directions, len(panes), len(tab.Panes))
			}
			// handles is the tab order; rows follow the declaration.
			for i, h := range handles {
				row := got.Agents[slices.IndexFunc(got.Agents, func(a AgentReconcileResult) bool { return a.Handle == h })]
				_, now, _ := rexSeatIndex(after, h)
				if !slices.Contains(tc.exited, h) {
					if row.RecoveredPane != "" || !reflect.DeepEqual(tab.Panes[i], panes[i]) {
						t.Fatalf("live seat %s changed: %+v", h, row)
					}
					continue
				}
				record, err := LoadConversation(f.request.Root, h)
				if err != nil {
					t.Fatal(err)
				}
				pane := tab.Panes[i]
				if row.Reason != "recovered" || row.RecoveredPane != now || row.ResumedID != record.Identity.ID || pane.ID != "block:"+now ||
					pane.ID == panes[i].ID || pane.Label != h || pane.Cwd != f.request.ProjectRoot || !pane.KeptOnExit ||
					!slices.Contains(pane.Command, record.Identity.ID) {
					t.Fatalf("seat %s: row %+v, pane %+v, binding pane %s", h, row, pane, now)
				}
			}
			if after.Resources.Resources[len(after.Resources.Resources)-1] != before.Resources.Resources[len(before.Resources.Resources)-1] {
				t.Fatal("recovery lost the server host id")
			}
			if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
				t.Fatalf("seat intent remains: %v, %v", present, err)
			}
		})
	}
}

// Each durable step of a replacement ends, on the next launch, in the outcome
// the journal order defines.
func TestRexSeatRecoveryJournal(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(*testing.T, *rexRecoveryFixture)
		// candidate is whether the first launch recorded a replacement pane, and
		// oldOpen whether that launch left the old pane's close unconfirmed.
		candidate, oldOpen bool
		// published is whether the next launch completes the seat, and keepsOld
		// whether the first launch leaves the old pane in the tab.
		published, keepsOld bool
		evidence            string
	}{
		{name: "intent recorded and replacement never ran", arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.replaceErr = errors.New("rex do: signal: killed")
		}, evidence: "signal: killed"},
		// PR #1864 review, defensive: Rex has not been seen to answer a split
		// with a bound pane, and such an answer leaves the old pane open.
		{name: "split answer names a bound pane", keepsOld: true, arm: func(t *testing.T, f *rexRecoveryFixture) {
			f.fake.splitIDs = []string{f.pane(t, "second")}
		}, evidence: "names bound pane"},
		// A real Rex can refuse to close a pane.
		{name: "split made and close refused", candidate: true, oldOpen: true, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.closeRefused = true
		}},
		{name: "replacement ran and its reply was lost", arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.lostReply = "replace"
		}},
		// The only wrapper that runs carries the REX_BLOCK of another pane.
		{name: "candidate recorded and acknowledgement missing", candidate: true, arm: func(t *testing.T, f *rexRecoveryFixture) {
			other := f.pane(t, "second")
			f.wrapper = func(handle, _ string) {
				t.Setenv("REX_BLOCK", other)
				ticket, err := LoadExecutionTicket(f.request.Root, handle)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := PrepareExecution(f.request.Root, handle, ticket.LaunchNonce, ExecutionEnvelope{Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
					ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Execution: ticket.Execution}); err == nil {
					t.Fatal("a wrapper outside the replacement pane acknowledged it")
				}
			}
		}},
		{name: "binding published and journal still present", candidate: true, published: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRexRecoveryFixture(t, true, "first", "second")
			f.exit(t, "first")
			old := strings.TrimPrefix(f.pane(t, "first"), "block:")
			before := f.binding(t)
			var saved LaunchJournal
			if tc.arm != nil {
				tc.arm(t, f)
				got, err := Reconcile(f.request)
				if err != nil || got.Outcome != OutcomeActionRequired || got.AggregateCode != 6 || !reflect.DeepEqual(before, f.binding(t)) ||
					!strings.Contains(got.Remedy, old) {
					t.Fatalf("first launch: %+v, %v", got, err)
				}
				if saved, err = LoadJournal(f.request.Root); err != nil || saved.RexSeat == nil || (saved.CandidateBinding != nil) != tc.candidate || saved.RexSeat.OldOpen != tc.oldOpen {
					t.Fatalf("journal after the first launch: %+v, %v", saved, err)
				}
				evidence := tc.evidence
				if tc.oldOpen {
					_, evidence, _ = rexSeatIndex(*saved.CandidateBinding, "first")
				}
				if !strings.Contains(got.Evidence, evidence) {
					t.Fatalf("first launch evidence %q, want %q", got.Evidence, evidence)
				}
				if tc.keepsOld && !slices.ContainsFunc(f.fake.launched().Panes, func(p fakeRexPane) bool { return p.ID == "block:"+old }) {
					t.Fatalf("the first launch closed pane %s", old)
				}
			} else {
				f.wrapper = func(handle, block string) {
					var err error
					if saved, err = LoadJournal(f.request.Root); err != nil {
						t.Fatal(err)
					}
					f.acknowledge(t, handle, block)
				}
				if got, err := Reconcile(f.request); err != nil || got.Outcome != OutcomeRecovered {
					t.Fatalf("first launch: %+v, %v", got, err)
				}
				lease, err := AcquireLease(f.request.Root, saved.LaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := WriteJournal(f.request.Root, lease, saved); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				// PR #1864 review: while the intent cannot be cleared, the remedy
				// names the panes of the published binding.
				f.fake.whoamiErr = errors.New("rex CLI not found")
				_, replacement, _ := rexSeatIndex(*saved.CandidateBinding, "first")
				if got, err := Reconcile(f.request); err != nil || got.Reason != "rex_seat_recovery_unfinished" ||
					!strings.Contains(got.Remedy, "the binding already names panes "+replacement) || strings.Contains(got.Remedy, "still names") {
					t.Fatalf("launch that cannot clear the published intent: %+v, %v", got, err)
				}
				f.fake.whoamiErr = nil
			}
			f.fake.replaceErr, f.fake.lostReply, f.wrapper = nil, "", nil
			replacements := strings.Count(strings.Join(f.fake.calls, " "), "replace")
			binding := f.binding(t)
			got, err := Reconcile(f.request)
			if err != nil {
				t.Fatal(err)
			}
			if again := strings.Count(strings.Join(f.fake.calls, " "), "replace"); again != replacements {
				t.Fatalf("the next launch replaced a pane again: %v", f.fake.calls)
			}
			if tc.published {
				if got.Outcome != OutcomeRecovered || got.AggregateCode != 0 {
					t.Fatalf("next launch: %+v", got)
				}
				if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
					t.Fatalf("published intent remains: %v, %v", present, err)
				}
				return
			}
			if got.Outcome != OutcomeActionRequired || got.Reason != "rex_seat_recovery_unfinished" || !reflect.DeepEqual(binding, f.binding(t)) ||
				!strings.Contains(got.Remedy, "seat first") || !strings.Contains(got.Remedy, old) || !strings.Contains(got.Remedy, "--dry-run") {
				t.Fatalf("next launch: %+v", got)
			}
			if tc.candidate {
				_, replacement, _ := rexSeatIndex(*saved.CandidateBinding, "first")
				if !strings.Contains(got.Remedy, "pane "+replacement) || tc.oldOpen != strings.Contains(got.Remedy, "pane "+old+" was not confirmed closed") {
					t.Fatalf("remedy does not name the replacement %s and the old pane's state: %s", replacement, got.Remedy)
				}
			}
			if current, err := LoadJournal(f.request.Root); err != nil || !reflect.DeepEqual(current, saved) {
				t.Fatalf("journal changed: %v", err)
			}
		})
	}
}
