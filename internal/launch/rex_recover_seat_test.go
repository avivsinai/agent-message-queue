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
	"testing"
	"time"
)

// stoppedExecutionProcessForTest models the wrapper exiting after its test-side
// acknowledgement while retaining the rest of its recorded process identity.
func stoppedExecutionProcessForTest(ticket *ExecutionTicket) *HolderIdentity {
	if ticket.ExecutionProcess == nil {
		return nil
	}
	stopped := *ticket.ExecutionProcess
	stopped.ProcessStart = "test-wrapper-exited"
	return &stopped
}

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
	// Success paths return as soon as health is confirmed. Scheduling latency
	// must not turn a healthy fake replacement into an acknowledgement timeout.
	b.healthTimeout, b.healthPoll = 10*time.Second, time.Millisecond
	r := rexReconcileRequest(t, b)
	r.Root = tmuxTestRoot(t, handles...)
	r.Config.RecoverExitedSeats = optIn
	r.Adapters[ClaudeProvider] = ghosttyTestClaude{reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	r.Adapters["grok"] = reconcileAdapter{name: "grok", mode: AdapterModeMint, available: true}
	r.AMQPath = writeGhosttySleepAMQ(t)
	r.Config.Agents = nil
	for _, h := range handles {
		adapter := ClaudeProvider
		switch h {
		case "grok":
			adapter = "grok"
		case "codex-worker":
			adapter = CodexProvider
			_, executable := testExecutable(t, CodexProvider)
			native := true
			r.Adapters[adapter] = changingCodexPlanAdapter{CodexAdapter: NewCodexAdapter(executable), native: &native}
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
	env = append(env, executionTestIdentity(ticket.SessionRoot, f.request.ProjectRoot, handle)...)
	envelope := ExecutionEnvelope{Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
		ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution}
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire {
		acquirer := countingProviderAcquirer{id: testConversationID}
		envelope.AcquireIdentity = func(ticket ExecutionTicket) (CaptureEvidence, error) { return acquirer.Acquire(ticket, nil) }
		envelope.RecordIdentity = func(ExecutionTicket) error { return nil }
	}
	if _, err := PrepareExecution(f.request.Root, handle, ticket.LaunchNonce, envelope); err != nil {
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
			ticket.ExecutionProcess = ticket.RexSeat.Holder
		} else if ticket.ExecutionProcess != nil {
			ticket.ExecutionProcess = stoppedExecutionProcessForTest(ticket)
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

// TestRexLaunchRecoversExitedSeats keeps these rows serial: PrepareExecution
// reads the wrapper's pane from the process-wide REX_BLOCK environment.
func TestRexLaunchRecoversExitedSeats(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exited      []string
		optOut      bool
		handles     []string
		arm         func(*testing.T, *rexRecoveryFixture)
		replaced    []string
		reason      string
		replaceHint bool
		evidence    string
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
		}, reason: "seat first: missing bound pane or saved conversation", replaceHint: true},
		{name: "provider without runtime evidence", handles: []string{"first", "grok"}, exited: []string{"grok"},
			reason: "seat grok: runtime conversation evidence unavailable for grok"},
		// agent-message-queue-k3sc: name the real exited Codex seat in its replacement command.
		{name: "Codex refusal names seat replace", handles: []string{"first", "codex-worker"}, exited: []string{"codex-worker"},
			reason: "seat codex-worker: runtime conversation evidence unavailable for codex", replaceHint: true},
		{name: "unacknowledged Codex refusal names seat replace", handles: []string{"first", "codex-worker"}, exited: []string{"codex-worker"}, arm: func(t *testing.T, f *rexRecoveryFixture) {
			f.editTicket(t, "codex-worker", func(ticket *ExecutionTicket) { ticket.State = ExecutionSpawnAttempted })
		}, reason: "seat codex-worker: runtime conversation evidence unavailable for codex", replaceHint: true},
		// PR #1864 review: one opted-in seat whose ticket does not read, and a
		// pane read that fails, read as nothing to recover.
		{name: "ticket does not read", handles: []string{"first"}, exited: []string{"first"}, arm: func(t *testing.T, f *rexRecoveryFixture) {
			if err := os.Chmod(ExecutionTicketPath(f.request.Root.Base(), "first"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.fake.processErr = "stream is not attached (status=409)"
		}, reason: "seat first: cannot read the execution ticket", evidence: "permissions are 0644"},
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
				if tc.replaceHint || strings.Contains(tc.reason, "runtime conversation evidence unavailable") {
					want := "amq launch seat replace --session collab --handle " + tc.exited[0]
					if got.Remedy != want {
						t.Fatalf("remedy = %q, want %q (reason %q)", got.Remedy, want, got.Reason)
					}
				}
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
		// published is whether the next launch completes the seat, and
		// unreadBinding is whether the clear-time binding cannot be read.
		published, unreadBinding bool
		evidence                 string
	}{
		{name: "intent recorded and replacement never ran", arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.replaceErr = errors.New("rex do: signal: killed")
		}, evidence: "signal: killed"},
		// A real Rex can refuse to close a pane.
		{name: "split made and close refused", candidate: true, oldOpen: true, arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.closeRefused = true
		}},
		{name: "replacement ran and its reply was lost", arm: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.lostReply = "replace"
		}},
		// agent-message-queue-o2zl: an unread binding cannot prove which panes it names.
		{name: "binding unreadable after candidate publication", candidate: true, published: true, unreadBinding: true},
		// The only wrapper that runs carries the REX_BLOCK of another pane.
		{name: "candidate recorded and acknowledgement missing", candidate: true, arm: func(t *testing.T, f *rexRecoveryFixture) {
			f.backend.healthTimeout = 200 * time.Millisecond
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
					!strings.Contains(got.Remedy, old) || !strings.Contains(got.Remedy, "the binding still names panes") {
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
				f.fake.whoamiErr = errors.New("rex CLI not found")
				if tc.unreadBinding {
					if err := os.Chmod(BindingPath(f.request.Root.Base()), 0o644); err != nil {
						t.Fatal(err)
					}
					if got, err := Reconcile(f.request); err != nil || got.Reason != "rex_seat_recovery_unfinished" ||
						!strings.Contains(got.Remedy, "binding could not be confirmed") || strings.Contains(got.Remedy, "still names") {
						t.Fatalf("launch with an unread published binding: %+v, %v", got, err)
					}
					if err := os.Chmod(BindingPath(f.request.Root.Base()), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					// PR #1864 review: while the intent cannot be cleared, the remedy
					// names the panes of the published binding.
					_, replacement, _ := rexSeatIndex(*saved.CandidateBinding, "first")
					if got, err := Reconcile(f.request); err != nil || got.Reason != "rex_seat_recovery_unfinished" ||
						!strings.Contains(got.Remedy, "the binding already names panes "+replacement) || strings.Contains(got.Remedy, "still names") {
						t.Fatalf("launch that cannot clear the published intent: %+v, %v", got, err)
					}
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

// restart restarts the fake server on a new generation. holdersGone ends every
// recorded exec as the restart does; a host names another server.
func (f *rexRecoveryFixture) restart(t *testing.T, host string, holdersGone bool) {
	t.Helper()
	f.fake.restart("019c5a10-75d8-7eef-8db7-ffffffffffff", host)
	if !holdersGone {
		return
	}
	for _, cfg := range f.request.Config.Agents {
		f.editTicket(t, cfg.Handle, func(ticket *ExecutionTicket) {
			ticket.RexSeat.Holder.ProcessStart = "previous process start"
		})
	}
}

func TestRexLaunchAdoptsRestartedLayout(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "first", "second")
	launched := f.fake.launched()
	// CI run 50034587099: make the launched window's first restored pane take
	// the real test PID that recovery records as its exec holder.
	ahead := 0
	for _, s := range f.fake.sessions {
		if i := slices.Index(s.Windows, launched); i >= 0 {
			for _, w := range s.Windows[:i] {
				ahead += len(w.Panes)
			}
			break
		}
		for _, w := range s.Windows {
			ahead += len(w.Panes)
		}
		ahead += len(s.Detached)
	}
	pid := os.Getpid()
	savedSeq := f.fake.seq
	f.fake.seq = (pid-80000-pid%2)/2 - 1 - ahead // login == pid (even) or shell == pid (odd)
	f.restart(t, "", true)
	f.fake.seq = savedSeq
	before := f.binding(t)
	panes := slices.Clone(f.fake.launched().Panes)
	got, err := Reconcile(f.request)
	if err != nil || got.Outcome != OutcomeRecovered || got.AggregateCode != 0 || !slices.Equal(f.replaced, []string{"first", "second"}) || len(f.fake.launched().Panes) != len(panes) {
		t.Fatalf("result %+v replacements %v error %v", got, f.replaced, err)
	}
	final := f.binding(t)
	if final.InstanceIdentity != rexInstancePrefix+f.fake.instance || rexRestartedFrom(final) != strings.TrimPrefix(before.InstanceIdentity, rexInstancePrefix) || rexBoundHost(final) != rexBoundHost(before) {
		t.Fatalf("binding after adoption = %+v", final)
	}
	for i, handle := range []string{"first", "second"} {
		_, now, _ := rexSeatIndex(final, handle)
		if f.fake.launched().Panes[i].ID != "block:"+now || f.fake.launched().Panes[i].ID == panes[i].ID || f.fake.launched().Panes[i].Label != handle || got.Agents[i].RecoveredPane != now {
			t.Fatalf("seat %s: pane %+v, binding pane %s, row %+v", handle, f.fake.launched().Panes[i], now, got.Agents[i])
		}
	}
}

func TestRexSecondRestartKeepsLayoutForeign(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "first", "second")
	f.restart(t, "", true)
	// The first launch adopts the layout but a busy pane stops its recovery,
	// so no seat came back before the server restarts again.
	f.fake.busy(&f.fake.launched().Panes[0])
	if got, err := Reconcile(f.request); err != nil || rexRestartedFrom(f.binding(t)) == "" || len(f.replaced) != 0 {
		t.Fatalf("first launch after the restart: %+v, %v", got, err)
	}
	before := f.binding(t)
	f.fake.restart("019c5a10-75d8-7eef-8db7-fffffffffff0", "")
	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reason != "foreign_binding" || !strings.Contains(got.Evidence, "; seat second: its recorded exec is not in pane") ||
		!reflect.DeepEqual(f.binding(t), before) || slices.Contains(f.fake.calls, "replace") {
		t.Fatalf("result %+v, want foreign_binding with nothing written", got)
	}
}

func TestRexRestartedLayoutOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handles []string
		// arm runs before the restart, after runs after it.
		arm, after func(*testing.T, *rexRecoveryFixture)
		host       string
		alive      bool
		// evidence is what a foreign_binding result observes; adopted is whether
		// the binding moved to the new generation, and reason a seat refusal.
		evidence string
		adopted  bool
		reason   string
	}{
		{name: "a restored pane runs a program", adopted: true, after: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.busy(&f.fake.launched().Panes[0])
		}, reason: "runs a program; launch again"},
		{name: "a restored shell exited", adopted: true, after: func(_ *testing.T, f *rexRecoveryFixture) {
			f.fake.exitShell(&f.fake.launched().Panes[0])
		}},
		{name: "the launch dies after the generation write", adopted: true, after: func(_ *testing.T, f *rexRecoveryFixture) {
			f.request.CrashHook = func(stage string) error {
				if stage == "binding_adopted" {
					return errors.New("killed")
				}
				return nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handles := tc.handles
			if handles == nil {
				handles = []string{"first", "second"}
			}
			f := newRexRecoveryFixture(t, true, handles...)
			if tc.arm != nil {
				tc.arm(t, f)
			}
			f.restart(t, tc.host, !tc.alive)
			if tc.after != nil {
				tc.after(t, f)
			}
			before := f.binding(t)
			tab := f.fake.launched()
			panes := slices.Clone(tab.Panes)
			got, err := Reconcile(f.request)
			if err != nil {
				t.Fatal(err)
			}
			after := f.binding(t)
			if !tc.adopted {
				if got.Reason != "foreign_binding" || !reflect.DeepEqual(before, after) || slices.Contains(f.fake.calls, "replace") ||
					(tc.evidence == "") != (got.Evidence == "") || !strings.Contains(got.Evidence, tc.evidence) {
					t.Fatalf("result %+v, want foreign_binding observing %q with nothing written", got, tc.evidence)
				}
				return
			}
			if after.InstanceIdentity != rexInstancePrefix+f.fake.instance || rexRestartedFrom(after) != strings.TrimPrefix(before.InstanceIdentity, rexInstancePrefix) ||
				rexBoundHost(after) != rexBoundHost(before) {
				t.Fatalf("binding after the launch = %+v", after)
			}
			if f.request.CrashHook != nil {
				// What the next launch finds: the layout on the current generation,
				// every seat restored by the records.
				if got.Outcome == OutcomeRecovered || len(f.replaced) != 0 {
					t.Fatalf("launch past the crash point: %+v", got)
				}
				if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
					t.Fatalf("journal after the generation write: %v, %v", present, err)
				}
				f.request.CrashHook = nil
				if got, err = Reconcile(f.request); err != nil {
					t.Fatal(err)
				}
			}
			if tc.reason != "" {
				first, second := got.Agents[0], got.Agents[1]
				if got.Outcome != OutcomeActionRequired || !strings.Contains(got.Reason, "seat first: pane "+strings.TrimPrefix(panes[0].ID, "block:")+" "+tc.reason) ||
					len(f.replaced) != 0 || !reflect.DeepEqual(tab.Panes, panes) || second.Reason != "exited; waits for first to be recovered first" || first.Code != 6 {
					t.Fatalf("result %+v, want %q with nothing replaced", got, tc.reason)
				}
				return
			}
			if got.Outcome != OutcomeRecovered || got.AggregateCode != 0 || !slices.Equal(f.replaced, handles) || len(tab.Panes) != len(panes) {
				t.Fatalf("result %+v, replaced %v", got, f.replaced)
			}
			final := f.binding(t)
			for i, h := range handles {
				_, now, _ := rexSeatIndex(final, h)
				if tab.Panes[i].ID != "block:"+now || tab.Panes[i].ID == panes[i].ID || tab.Panes[i].Label != h || got.Agents[i].RecoveredPane != now {
					t.Fatalf("seat %s: pane %+v, binding pane %s, row %+v", h, tab.Panes[i], now, got.Agents[i])
				}
			}
		})
	}
}

// A read-only adoption proof needs no full-pane execution in each rejection
// row; replacement behavior stays in the explicit full-path tests above.
func TestRexAdoptionChecksAreReadOnly(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "first", "second")
	f.restart(t, "", false)
	livePID := os.Getpid()
	f.fake.restart("019c5a10-75d8-7eef-8db7-ffffffffffff", "")
	for _, cfg := range f.request.Config.Agents {
		f.editTicket(t, cfg.Handle, func(ticket *ExecutionTicket) {
			ticket.RexSeat.Holder.ProcessStart = "previous process start"
		})
	}
	beforeBytes, err := os.ReadFile(BindingPath(f.request.Root.Base()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, evidence string
		exactEvidence  bool
		prepare        func(*testing.T, *rexRecoveryFixture, BindingRecord) BindingRecord
	}{
		{name: "a seat without resume proof keeps the layout foreign",
			prepare: func(t *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
				f.editTicket(t, "second", func(ticket *ExecutionTicket) { ticket.Provider = "grok" })
				t.Cleanup(func() { f.editTicket(t, "second", func(ticket *ExecutionTicket) { ticket.Provider = ClaudeProvider }) })
				return binding
			}, evidence: "a seat cannot come back after the restart: seat second: runtime conversation evidence unavailable for grok; seat second: saved conversation differs from the authorized resume", exactEvidence: true},
		{name: "a recorded exec outlived the restart", prepare: func(t *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			start := inspectProcess(livePID).StartToken
			f.editTicket(t, "first", func(ticket *ExecutionTicket) {
				ticket.RexSeat.Holder.PID = livePID
				ticket.RexSeat.Holder.ProcessStart = start
			})
			t.Cleanup(func() {
				f.editTicket(t, "first", func(ticket *ExecutionTicket) {
					ticket.RexSeat.Holder.PID = livePID
					ticket.RexSeat.Holder.ProcessStart = "previous process start"
				})
			})
			f.fake.launched().Panes[0].PID = livePID
			f.fake.launched().Panes[0].FgPID = livePID
			f.fake.launched().Panes[0].Ancestors = []int{livePID}
			return binding
		}, evidence: "seat first: recorded exec"},
		{name: "another server", prepare: func(_ *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			f.fake.host = "019c5a10-75d8-7eef-8db7-4057000000b2"
			return binding
		}, evidence: "host id"},
		{name: "a binding without the host id", prepare: func(_ *testing.T, _ *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			binding.Resources.Resources = slices.DeleteFunc(binding.Resources.Resources, func(r ResourceIdentity) bool {
				return strings.HasPrefix(r.OpaqueID, rexHostPrefix)
			})
			return binding
		}, evidence: "the binding records no Rex host id"},
		{name: "the tab was renamed", prepare: func(_ *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			f.fake.launched().Label += "-renamed"
			return binding
		}, evidence: `-renamed", not`},
		{name: "the tab gained a pane", prepare: func(_ *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			tab := f.fake.launched()
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.fake.nextID("block"), Label: "user", Creator: rexTerminalCreator,
				PID: 70001, Foreground: "-zsh", FgPID: 70002, Ancestors: []int{70001}})
			return binding
		}, evidence: "does not hold exactly the bound panes"},
		{name: "a seat has no saved conversation", prepare: func(t *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			f.setSavedConversationState(t, "first", CaptureStale)
			t.Cleanup(func() { f.setSavedConversationState(t, "first", CaptureReady) })
			return binding
		}, evidence: "seat first: no saved conversation"},
		{name: "recover_exited_seats off", prepare: func(_ *testing.T, f *rexRecoveryFixture, binding BindingRecord) BindingRecord {
			f.request.Config.RecoverExitedSeats = false
			return binding
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caseFixture := *f
			caseFixture.fake = cloneFakeRex(t, f.fake)
			caseFixture.backend = &RexBackend{}
			*caseFixture.backend = *f.backend
			caseFixture.backend.run = caseFixture.fake.run
			binding := tc.prepare(t, &caseFixture, f.binding(t))
			lease, err := AcquireLease(caseFixture.request.Root, binding.LaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lease.Release() }()
			r := caseFixture.request
			r.Context = context.Background()
			adopted, evidence, err := adoptRestartedLayout(r, lease, caseFixture.backend, caseFixture.backend.Detect(), binding, LauncherRex)
			if adopted != nil || err != nil || !strings.Contains(evidence, tc.evidence) || (tc.evidence == "") != (evidence == "") ||
				(tc.exactEvidence && evidence != tc.evidence) {
				t.Fatalf("adopted=%+v evidence=%q error=%v", adopted, evidence, err)
			}
			afterBytes, err := os.ReadFile(BindingPath(caseFixture.request.Root.Base()))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeBytes, afterBytes) || slices.Contains(caseFixture.fake.calls, "replace") {
				t.Fatalf("binding bytes changed=%v calls=%v", !bytes.Equal(beforeBytes, afterBytes), caseFixture.fake.calls)
			}
		})
	}
}

func cloneFakeRex(t *testing.T, old *fakeRex) *fakeRex {
	copy := *old
	copy.t = t
	copy.sessions = make([]*fakeRexSession, len(old.sessions))
	for i, session := range old.sessions {
		copySession := *session
		copySession.Windows = make([]*fakeRexWindow, len(session.Windows))
		for j, window := range session.Windows {
			copyWindow := *window
			copyWindow.Panes = append([]fakeRexPane(nil), window.Panes...)
			copySession.Windows[j] = &copyWindow
		}
		copy.sessions[i] = &copySession
	}
	return &copy
}

func (f *rexRecoveryFixture) setSavedConversationState(t *testing.T, handle string, state CaptureState) {
	t.Helper()
	record, err := LoadConversation(f.request.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	record.State, record.Reason = state, "session expired"
	lease, err := AcquireLease(f.request.Root, record.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(f.request.Root, lease, record); err != nil {
		t.Fatal(err)
	}
}

// agent-message-queue-hskk: adoption persists before any seat can refuse;
// every ticket still has to prove it came from the same project and session.
func TestRexAdoptionRefusesTicketFromAnotherProject(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "first", "second")
	f.restart(t, "", true)
	f.editTicket(t, "second", func(ticket *ExecutionTicket) {
		ticket.ProjectIdentity = "another-project"
	})
	path := filepath.Join(f.request.Root.Base(), bindingDirectory, bindingFilename)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != OutcomeActionRequired || got.Reason != "foreign_binding" || got.AggregateCode != 6 ||
		!strings.Contains(got.Evidence, "seat second: managed exec evidence for this project and session is missing") ||
		!bytes.Equal(before, after) || len(f.replaced) != 0 {
		t.Fatalf("adoption %+v, bytes equal %v, replacements %v; want exit 6, unchanged binding and no replacement", got, bytes.Equal(before, after), f.replaced)
	}
}

// agent-message-queue-hskk: an adopted binding proves every exec ended, so a
// missing ticket cannot make its seat look live and attached without recovery.
func TestRexAdoptedLayoutRefusesMissingSeatTicket(t *testing.T) {
	f := newRexRecoveryFixture(t, true, "first", "second")
	f.restart(t, "", true)
	f.request.CrashHook = func(stage string) error {
		if stage == "binding_adopted" {
			return errors.New("stopped before seat recovery")
		}
		return nil
	}
	if _, err := Reconcile(f.request); err != nil {
		t.Fatal(err)
	}
	if rexRestartedFrom(f.binding(t)) == "" || len(f.replaced) != 0 {
		t.Fatalf("requested crash point did not preserve the unrestored generation: %v", f.binding(t))
	}
	f.request.CrashHook = nil
	if err := os.Remove(ExecutionTicketPath(f.request.Root.Base(), "second")); err != nil {
		t.Fatal(err)
	}
	tab := f.fake.launched()
	panes := slices.Clone(tab.Panes)
	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != OutcomeActionRequired || got.AggregateCode != 6 ||
		!strings.Contains(got.Reason, "seat second: no execution ticket for a seat of an adopted layout") ||
		len(f.replaced) != 0 || !reflect.DeepEqual(panes, tab.Panes) {
		t.Fatalf("second launch %+v, replacements %v; want preserved layout, no replacement and exit 6", got, f.replaced)
	}
}
