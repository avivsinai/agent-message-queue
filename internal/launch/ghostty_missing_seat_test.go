package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestGhosttyMissingSeatRefusalNamesSeatsAndCommand is the happy path of the
// Ghostty recovery refusal through Reconcile. Inspect has already validated
// the binding, nonce, and context when the remedy is derived.
func TestGhosttyMissingSeatRefusalNamesSeatsAndCommand(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	fake.windows[0].terminals = fake.windows[0].terminals[:1]
	writeGhosttyMissingSeatBinding(t, request, binding)
	before, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := len(fake.ops())
	got, err := Reconcile(request)
	if err != nil {
		t.Fatal(err)
	}
	if got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired || got.Reason != "inspect_unknown" {
		t.Fatalf("result = %#v, want exact inspect_unknown action-required", got)
	}
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	wantCommand := "cd " + shellQuote(request.ProjectRoot) + " && amq launch --session " + shellQuote(request.Session) + " --launcher ghostty"
	for _, part := range []string{"missing seat(s) codex", windowID, "let surviving seats finish their turns, close this window", wantCommand} {
		if !strings.Contains(got.Remedy, part) {
			t.Fatalf("remedy = %q, want %q", got.Remedy, part)
		}
	}
	if strings.Contains(got.Remedy, "missing seat(s) claude") {
		t.Fatalf("remedy blames the surviving seat: %q", got.Remedy)
	}
	after, err := LoadBinding(request.Root)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("binding changed: before=%#v after=%#v err=%v", before, after, err)
	}
	if _, present, err := loadOptionalJournal(request.Root); err != nil || present {
		t.Fatalf("journal appeared: present=%v err=%v", present, err)
	}
	if _, err := LoadExecutionTicket(request.Root, "codex"); err == nil {
		t.Fatal("execution ticket appeared for the missing seat")
	}
	for _, op := range fake.ops()[beforeOps:] {
		switch op[0] {
		case "version", "list-windows", "app-generation", "window-terminals":
		default:
			t.Fatalf("refusal mutated backend with op %v", op)
		}
	}
}

// Regression rows from codex's o7g5-remedy review: a remedy is valid only on
// the same successful inspection that validated nonce and context.
func TestGhosttyMissingSeatRemedyRequiresValidatedInspection(t *testing.T) {
	for _, kind := range []string{"mismatched nonce", "failed inventory"} {
		t.Run(kind, func(t *testing.T) {
			backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			fake.windows[0].terminals = fake.windows[0].terminals[:1]
			switch kind {
			case "mismatched nonce":
				binding.LaunchNonce = "019c5a10-75d8-7eef-8db7-5ee77f70a111"
			case "failed inventory":
				original := backend.run
				failNext := true
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "window-terminals" && failNext {
						failNext = false
						return "", errors.New("inventory temporarily unreadable")
					}
					return original(ctx, args...)
				}
			}
			writeGhosttyMissingSeatBinding(t, request, binding)
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("unverified inspection acquired remedy: got=%+v err=%v", got, err)
			}
		})
	}
}

// Regression rows from codex's o7g5-inventory review: a listed window that
// disappears before its inventory call, or repeated ids in that inventory,
// does not establish a unique live strict subset.
func TestGhosttyMissingSeatRemedyRequiresLiveUnambiguousInventory(t *testing.T) {
	for _, kind := range []string{"closed after listing", "duplicate terminal"} {
		t.Run(kind, func(t *testing.T) {
			backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			writeGhosttyMissingSeatBinding(t, request, binding)
			survivor := fake.windows[0].terminals[0]
			original := backend.run
			backend.run = func(ctx context.Context, args ...string) (string, error) {
				if args[0] != "window-terminals" {
					return original(ctx, args...)
				}
				if kind == "closed after listing" {
					fake.windows = nil
					return original(ctx, args...)
				}
				return survivor + "," + survivor, nil
			}
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("ambiguous inventory acquired remedy: got=%+v err=%v", got, err)
			}
		})
	}
}

// Regression rows from codex's bound-inventory review: two bound terminals
// with one normalized identity, or one handle attached to two terminals,
// cannot identify a unique missing seat.
func TestGhosttyMissingSeatRemedyRequiresUniqueBoundSeats(t *testing.T) {
	for _, kind := range []string{"same handle in two terminals", "same terminal for two handles"} {
		t.Run(kind, func(t *testing.T) {
			_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			for i, resource := range binding.Resources.Resources {
				if resource.Agent != "codex" {
					continue
				}
				if kind == "same handle in two terminals" {
					binding.Resources.Resources[i].Agent = "claude"
				} else {
					id := ghosttyTerminalPrefix + "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
					binding.Resources.Resources[i].OpaqueID = id
					binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{OpaqueID: strings.ToLower(id), Agent: "spare"})
				}
				break
			}
			fake.windows[0].terminals = fake.windows[0].terminals[:1]
			writeGhosttyMissingSeatBinding(t, request, binding)
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("ambiguous persisted binding acquired a close-window remedy: %q err=%v", got.Remedy, err)
			}
		})
	}
}

func seedGhosttyMissingSeatRefusal(t *testing.T) (*GhosttyBackend, *fakeGhostty, ReconcileRequest, BindingRecord) {
	t.Helper()
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.Root = tmuxTestRoot(t, "claude", "codex")
	request.AMQPath = writeGhosttySleepAMQ(t)
	request.HostIdentity = backend.Detect().HostIdentity
	plan := ghosttyTestPlan(request.ProjectRoot, "019c5a10-75d8-7eef-8db7-5ee77f70a100")
	created, err := backend.Create(CreateRequest{ProjectRoot: request.ProjectRoot, Session: request.Session, Plan: plan, AMQPath: request.AMQPath, Root: request.Root})
	if err != nil {
		t.Fatal(err)
	}
	return backend, fake, request, created.Binding
}

func writeGhosttyMissingSeatBinding(t *testing.T, request ReconcileRequest, binding BindingRecord) {
	t.Helper()
	lease, err := AcquireLease(request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(request.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// TestGhosttyReconcileResumesMissingSeat is the public split-recovery path.
func TestGhosttyReconcileResumesMissingSeat(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.closeSeatTerminal(t, "first")
	// mcsw: Ghostty can remove the terminal while its managed process still runs.
	wantRemedy := "Seat first is waiting for process " + strconv.Itoa(os.Getpid()) + " to exit. After it exits, rerun amq launch to retry recovery."
	if got := f.refused(t, false); got.Remedy != wantRemedy {
		t.Fatalf("live holder remedy = %q, want %q", got.Remedy, wantRemedy)
	}
	f.markSeatProcessExited(t, "first")
	before := f.binding(t)
	beforeOps := len(f.fake.ops())
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recover = %+v, %v", got, err)
	}
	after := f.binding(t)
	first, old, _ := ghosttySeatIndex(before, "first")
	_, replaced, _ := ghosttySeatIndex(after, "first")
	if old == replaced || len(f.dispatched) != 1 || f.dispatched[0] != "first" {
		t.Fatalf("old=%s replacement=%s dispatched=%v", old, replaced, f.dispatched)
	}
	recovered := got.Agents[0]
	if recovered.RecoveredPane != replaced || recovered.ResumedID == "" {
		t.Fatalf("missing resumed terminal or conversation in result: %+v", recovered)
	}
	var split, command, enter, nameOverrides int
	for _, op := range f.fake.ops()[beforeOps:] {
		switch op[0] {
		case "split":
			split++
		case "input-text":
			command++
			if op[1] != replaced || !strings.Contains(op[2], recovered.ResumedID) || !strings.Contains(op[2], InternalLaunchNonceEnv) {
				t.Fatalf("resume command = %v", op)
			}
		case "send-key-enter":
			enter++
			if op[1] != replaced {
				t.Fatalf("submitted to %s", op[1])
			}
		case "name-overrides":
			nameOverrides++
			if !reflect.DeepEqual(op, []string{"name-overrides", "", "", "collab", replaced, "collab/first"}) {
				t.Fatalf("recovery name override = %v", op)
			}
		}
	}
	if split != 1 || command != 1 || enter != 1 || nameOverrides != 1 {
		t.Fatalf("splits=%d commands=%d submissions=%d name-overrides=%d", split, command, enter, nameOverrides)
	}
	after.Resources.Resources[first] = before.Resources.Resources[first]
	if !reflect.DeepEqual(before, after) {
		t.Fatal("neighbor or window binding changed")
	}
	if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
		t.Fatalf("remaining intent = %t, %v", present, err)
	}
}

func TestGhosttyRecoveryTitleFailureIsNotFatal(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.closeSeatTerminal(t, "first")
	f.markSeatProcessExited(t, "first")
	f.fake.fail = "name-overrides"
	var warnings []string
	f.backend.logf = func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recover with title failure = %+v, %v", got, err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "launch continues") {
		t.Fatalf("warnings = %v", warnings)
	}
}

type ghosttyRecoveryFixture struct {
	request    ReconcileRequest
	backend    *GhosttyBackend
	fake       *fakeGhostty
	dispatched []string
	atSubmit   func(LaunchJournal)
	holderTTY  string
}

type ghosttyTestClaude struct{ reconcileAdapter }

func (a ghosttyTestClaude) PlanFresh(r PlanRequest) (AgentPlan, error) {
	id, err := generateNonce()
	if err != nil {
		return AgentPlan{}, err
	}
	return a.PlanResume(ResumeRequest{PlanRequest: r, Conversation: ConversationIdentity{Provider: ClaudeProvider, ID: id}})
}

func newGhosttyRecoveryFixture(t *testing.T, handles ...string) *ghosttyRecoveryFixture {
	t.Helper()
	b, fake := newFakeGhosttyBackend(t)
	// Success paths return as soon as health is confirmed. Scheduling latency
	// must not turn a healthy fake replacement into an acknowledgement timeout.
	b.healthTimeout, b.healthPoll = 10*time.Second, time.Millisecond
	r := reconcileFixture(t, b)
	r.Root = tmuxTestRoot(t, handles...)
	r.HostIdentity = b.Detect().HostIdentity
	r.Config.RecoverExitedSeats = true
	provider := ClaudeProvider
	if len(handles) == 1 && handles[0] == "codex" {
		provider = CodexProvider
		r.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
	} else {
		r.Adapters[ClaudeProvider] = ghosttyTestClaude{reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	}
	r.Config.Agents = nil
	r.AMQPath = writeGhosttySleepAMQ(t)
	for _, h := range handles {
		if n, parseErr := strconv.Atoi(strings.TrimPrefix(h, "collab-consultant-")); parseErr == nil && strings.HasPrefix(h, "collab-consultant-") {
			r.Config.Consultants = append(r.Config.Consultants, ProjectConsultantConfig{N: n, Program: ClaudeProvider, Model: "test-model"})
			continue
		}
		r.Config.Agents = append(r.Config.Agents, ProjectAgentConfig{Handle: h, Adapter: provider, Command: []string{provider}, ResumePolicy: ResumeEnabled})
	}
	if len(r.Config.Consultants) > 0 {
		r.Config.Layout = LayoutIntent{Type: LayoutMain}
	}
	result, err := Reconcile(r)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("first launch = %+v, %v", result, err)
	}
	f := &ghosttyRecoveryFixture{request: r, backend: b, fake: fake, holderTTY: "ttys005"}
	for _, h := range handles {
		f.acknowledge(t, h)
	}
	runtimeReport := make(map[string]string)
	for _, h := range handles {
		record, err := LoadConversation(r.Root, h)
		if err != nil {
			t.Fatal(err)
		}
		runtimeReport[h] = record.Identity.ID
	}
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			return "", nil
		}
		if ticket.ConversationID != runtimeReport[ticket.Handle] {
			return "", errors.New("provider has another conversation")
		}
		return "confirmed-runtime-report", nil
	}
	var submitted *LaunchJournal
	// Ghostty starts the shell. The wrapper that becomes the provider is its child.
	providerPID := os.Getpid()
	b.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "terminal-tty" {
			if submitted != nil {
				if f.atSubmit != nil {
					f.atSubmit(*submitted)
				} else {
					f.acknowledge(t, submitted.GhosttySeat.Handle)
				}
				submitted = nil
			}
			return "/dev/ttys005", nil
		}
		if args[0] == "process-tty" {
			if args[1] != strconv.Itoa(providerPID) {
				t.Fatalf("tty queried for %s, want holder %d", args[1], providerPID)
			}
			return f.holderTTY, nil
		}
		out, err := fake.run(ctx, args...)
		if args[0] == "send-key-enter" && err == nil {
			j, err := LoadJournal(r.Root)
			if err != nil {
				t.Fatal(err)
			}
			f.dispatched = append(f.dispatched, j.GhosttySeat.Handle)
			submitted = &j
		}
		return out, err
	}
	return f
}

func (f *ghosttyRecoveryFixture) useIdleShell(t *testing.T, rows string) {
	t.Helper()
	f.fake.processes = rows
}

// o7g5: live2 on installed 0.200.0 printed resumed without starting the seat's program after it exited back to a shell (23:20Z-23:26Z).
// Public Reconcile must recover the same terminal instead of focusing it as live.
func TestGhosttyReconcileResumesExitedSeatInIdlePane(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n")

	before := f.binding(t)
	beforeOps := len(f.fake.ops())
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("in-pane recovery = %+v, %v", got, err)
	}
	if _, old, err := ghosttySeatIndex(before, "first"); err != nil || got.Agents[0].RecoveredPane != old || got.Agents[0].ResumedID == "" {
		t.Fatalf("result lost unchanged terminal or conversation: %+v (%v)", got.Agents[0], err)
	}
	after := f.binding(t)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("binding changed: before=%#v after=%#v", before, after)
	}
	_, terminal, err := ghosttySeatIndex(before, "first")
	if err != nil {
		t.Fatal(err)
	}
	var keys, text, enter []string
	for _, op := range f.fake.ops()[beforeOps:] {
		switch op[0] {
		case "send-control-c":
			keys = append(keys, op[1])
		case "input-text":
			text = append(text, op[1]+" "+op[2])
		case "send-key-enter":
			enter = append(enter, op[1])
		}
	}
	if !slices.Equal(keys, []string{terminal}) || len(text) != 1 || !strings.HasPrefix(text[0], terminal+" ") || !strings.Contains(text[0], got.Agents[0].ResumedID) || !slices.Equal(enter, []string{terminal}) {
		t.Fatalf("ctrl-c=%v text=%v enter=%v want unchanged terminal %s", keys, text, enter, terminal)
	}
	if len(f.dispatched) != 1 || f.dispatched[0] != "first" {
		t.Fatalf("dispatched seats=%v", f.dispatched)
	}

	if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
		t.Fatalf("journal persists after recovery: present=%v err=%v", present, err)
	}
}

// Review finding: The managed Codex recovery design requires Ghostty proof before a split or terminal input.
func TestGhosttyEmbeddedCodexProofRunsBeforeInput(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "codex")
	r := f.request
	home := t.TempDir()
	writeCodexRollout(t, home, testConversationID, r.ProjectRoot)
	if _, err := RecordCodexNotify(r.Root, "codex", r.AMQPath, home, codexNotifyTestPayload(testConversationID, r.ProjectRoot)); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(r.Root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(r.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("codex"); err != nil {
		t.Fatal(err)
	}
	if _, err := CompareAndSwapExecutionTicket(r.Root, lease, "codex", ExecutionSpawnAttempted, ExecutionAcknowledged, "child_spawn_acknowledged"); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.markSeatProcessExited(t, "codex")
	f.useIdleShell(t, "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n")
	called := false
	r.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			called = true
			return "", errors.New("runtime conversation evidence unavailable for codex: proof refused")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	beforeOps := len(f.fake.ops())
	got, err := Reconcile(r)
	if err != nil || got.AggregateCode != 6 || !called {
		t.Fatalf("proof result = %+v called=%t error=%v", got, called, err)
	}
	if want := seatReplaceRecoveryRemedy(r.Session, "codex"); got.Remedy != want {
		t.Fatalf("proof refusal remedy = %q, want %q", got.Remedy, want)
	}
	for _, op := range f.fake.ops()[beforeOps:] {
		if op[0] == "input-text" || op[0] == "send-key-enter" || op[0] == "new-terminal" {
			t.Fatalf("proof failure sent terminal input: %v", op)
		}
	}
}

func TestGhosttyReconcileReportsExitedCodexSeat(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	r := reconcileFixture(t, backend)
	r.Root = tmuxTestRoot(t, "codex")
	r.HostIdentity = backend.Detect().HostIdentity
	r.Config.RecoverExitedSeats = true
	r.Config.Agents = []ProjectAgentConfig{{Handle: "codex", Adapter: CodexProvider, Command: []string{"codex"}, ResumePolicy: ResumeEnabled}}
	r.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
	r.AMQPath = writeGhosttySleepAMQ(t)
	if result, err := Reconcile(r); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("create = %+v, %v", result, err)
	}
	f := ghosttyRecoveryFixture{request: r, fake: fake}
	f.acknowledge(t, "codex")
	home := t.TempDir()
	writeCodexRollout(t, home, testConversationID, r.ProjectRoot)
	if _, err := RecordCodexNotify(r.Root, "codex", r.AMQPath, home, codexNotifyTestPayload(testConversationID, r.ProjectRoot)); err != nil {
		t.Fatal(err)
	}
	f.markSeatProcessExited(t, "codex")
	_, terminal, err := ghosttySeatIndex(f.binding(t), "codex")
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := len(fake.ops())
	got, err := Reconcile(r)
	if err != nil || got.Outcome != OutcomeActionRequired || got.AggregateCode != 6 || got.Reason != "ghostty_seat_recovery_unsupported" {
		t.Fatalf("exited Codex seat = %+v, %v", got, err)
	}
	row := got.Agents[0]
	if row.Handle != "codex" || row.Code != 6 || row.ConversationDisposition != DispositionActionRequired || row.Reason != got.Reason {
		t.Fatalf("seat result = %+v", row)
	}
	for _, part := range []string{"codex", terminal, strconv.Itoa(os.Getpid()), "exited"} {
		if !strings.Contains(got.Evidence, part) {
			t.Fatalf("evidence %q omits %q", got.Evidence, part)
		}
	}
	wantRemedy := "amq launch seat replace --session collab --handle codex"
	if got.Remedy != wantRemedy {
		t.Fatalf("remedy = %q, want %q", got.Remedy, wantRemedy)
	}
	for _, op := range fake.ops()[beforeOps:] {
		switch op[0] {
		case "input-text", "send-key-enter", "send-control-c":
			t.Fatalf("exited Codex seat received input: %v", op)
		}
	}
}

func TestGhosttyRecoveryRefusesUnprovenProviderBeforeSplit(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.request.Config.Agents[0].Adapter = GrokProvider
	f.request.Config.Agents[0].Command = []string{GrokProvider}
	f.request.Adapters[GrokProvider] = reconcileAdapter{name: GrokProvider, mode: AdapterModeMint, available: true}
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.Provider = GrokProvider
	record, err := LoadConversation(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.Provider = GrokProvider
	lease, err := AcquireLease(f.request.Root, record.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(f.request.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.markSeatProcessExited(t, "first")
	f.closeSeatTerminal(t, "first")
	before, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := len(f.fake.ops())
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 6 || got.Remedy != "amq launch seat replace --session collab --handle first" {
		t.Fatalf("closed-terminal refusal = %+v, %v", got, err)
	}
	for _, op := range f.fake.ops()[beforeOps:] {
		if op[0] == "split" || op[0] == "input-text" {
			t.Fatalf("unproven recovery used the terminal: %v", f.fake.ops()[beforeOps:])
		}
	}
	after, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("ticket changed: before=%+v after=%+v, %v", before, after, err)
	}
	if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
		t.Fatalf("refusal wrote a journal: present=%v err=%v", present, err)
	}
}

// The foreground process belongs to another job: do not send keys or mint a ticket.
func TestGhosttyReconcileRefusesExitedSeatInBusyPane(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "500 1 500 700 /usr/bin/login\n600 500 600 700 -/bin/zsh\n700 600 700 700 claude\n701 700 700 700 /opt/homebrew/bin/amq\n")
	before := f.binding(t)
	beforeTicket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := len(f.fake.ops())
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired {
		t.Fatalf("busy pane = %+v, %v", got, err)
	}
	for _, value := range []string{"first", "700", "process"} {
		if !strings.Contains(got.Evidence, value) {
			t.Fatalf("evidence %q does not name %q", got.Evidence, value)
		}
	}
	if !strings.Contains(got.Remedy, "end the program in the pane of seat first, or close that pane, then run `amq launch` again") {
		t.Fatalf("remedy = %q", got.Remedy)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("dispatched into busy pane: %v", f.dispatched)
	}
	for _, op := range f.fake.ops()[beforeOps:] {
		switch op[0] {
		case "input-text", "send-key-enter", "send-control-c":
			t.Fatalf("busy pane received keys: %v", op)
		}
	}
	if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
		t.Fatalf("busy pane created intent: present=%v err=%v", present, err)
	}
	after := f.binding(t)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("busy pane changed binding")
	}
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil || !reflect.DeepEqual(ticket, beforeTicket) {
		t.Fatal("busy pane changed execution ticket")
	}
}

func TestGhosttyInPaneRecoveryRetainsKeptPeers(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.request.OnLive = map[string]string{"first": OnLiveKeep, "neighbor": OnLiveKeep}
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n")
	before := f.binding(t)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recovery/refusal unexpected: %+v %v", got, err)
	}
	if len(f.dispatched) != 1 || !reflect.DeepEqual(f.binding(t), before) {
		t.Fatalf("changed dispatch or binding: %v", f.dispatched)
	}
	var handles []string
	for _, row := range got.Agents {
		handles = append(handles, row.Handle)
	}
	if !slices.Equal(handles, []string{"first", "neighbor"}) {
		t.Fatalf("ordinary kept participant lost: %+v", got.Agents)
	}

	mixed := newGhosttyRecoveryFixture(t, "first", "second")
	mixed.useIdleShell(t, "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n")
	mixed.markSeatProcessExited(t, "first")
	mixed.markSeatProcessExited(t, "second")
	mixed.closeSeatTerminal(t, "second")
	mixedResult, err := Reconcile(mixed.request)
	if err != nil || mixedResult.AggregateCode != 0 || len(mixed.dispatched) != 2 {
		t.Fatalf("mixed recovery failed: %+v %v dispatched=%v", mixedResult, err, mixed.dispatched)
	}

	// slm2 review: refusing the second seat attributed its error to the recovered first seat.
	partial := newGhosttyRecoveryFixture(t, "first", "second", "third")
	partial.useIdleShell(t, "9999 1 9999 9999 -zsh\n")
	for _, handle := range []string{"first", "second", "third"} {
		partial.markSeatProcessExited(t, handle)
	}
	original := partial.request.CheckSeatRuntime
	refusal := errors.New("second seat has no runtime evidence")
	partial.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if ticket.Handle == "second" && state == SeatExited {
			return "", refusal
		}
		return original(ticket, state)
	}
	stopped, err := Reconcile(partial.request)
	if err != nil || stopped.Outcome != OutcomeActionRequired || stopped.AggregateCode != 6 || len(stopped.Agents) != 3 {
		t.Fatalf("partial recovery = %+v, %v", stopped, err)
	}
	first, second, third := stopped.Agents[0], stopped.Agents[1], stopped.Agents[2]
	if first.Code != 0 || first.RecoveredPane == "" || first.Reason != "recovered" || first.DebugDetail != "" ||
		second.Code != 6 || second.ConversationDisposition != DispositionActionRequired || second.Reason != "inspect_unknown" || second.DebugDetail != refusal.Error() ||
		third.Code != 0 || third.ConversationDisposition != DispositionNotAttempted {
		t.Fatalf("partial recovery rows = %+v", stopped.Agents)
	}
}

func TestGhosttyInPaneRecoveryRequiresRuntimeEvidence(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n")
	original := f.request.CheckSeatRuntime
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if ticket.Handle == "first" && state == SeatExited {
			return "", errors.New("provider cannot prove saved conversation")
		}
		return original(ticket, state)
	}
	before := f.binding(t)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired {
		t.Fatalf("expected refusal: %+v %v", got, err)
	}
	if len(f.dispatched) != 0 || !reflect.DeepEqual(f.binding(t), before) {
		t.Fatal("mutation despite provider inability")
	}
}

// u2h6: Ghostty replace/remove previously refused idle panes holding detached
// prompt helpers (gitstatusd + ppid=1 zsh helpers), and accepted single-process
// foreground jobs (login -> -zsh -> sleep or direct -zsh -> sleep) because the
// old check only verified len(ancestry) == len(processes).
func TestGhosttyPaneForeground(t *testing.T) {
	const (
		loginIdle = "51761 51757 51761 51901 /usr/bin/login\n" +
			"51901 51761 51901 51901 -/bin/zsh\n"
		directIdle       = "99752 99751 99752 99752 -zsh\n"
		gitstatusOnLogin = "51761 51757 51761 81428 /usr/bin/login\n" +
			"81428 51761 81428 81428 -/bin/zsh\n" +
			"81442 1 81441 81428 -zsh\n" +
			"81443 1 81441 81428 -zsh\n" +
			"81444 81442 81441 81428 gitstatusd-darwin-arm64\n" +
			"81445 81443 81441 81428 sleep\n"
		gitstatusOnDirect = "81428 81427 81428 81428 -zsh\n" +
			"81442 1 81441 81428 -zsh\n" +
			"81443 1 81441 81428 -zsh\n" +
			"81444 81442 81441 81428 gitstatusd-darwin-arm64\n"
		userBgJob = "81452 81427 81452 81452 -zsh\n" +
			"81497 1 81496 81452 -zsh\n" +
			"81499 81497 81496 81452 gitstatusd-darwin-arm64\n" +
			"81506 81452 81506 81452 sleep\n"
		userStoppedJob = "81590 81427 81590 81590 -zsh\n" +
			"81607 1 81606 81590 -zsh\n" +
			"81617 81590 81617 81590 sleep\n"
		userBgPipeline = "81636 81427 81636 81636 -zsh\n" +
			"81650 1 81649 81636 -zsh\n" +
			"81689 81636 81689 81636 sleep\n" +
			"81690 81636 81689 81636 cat\n"
		fgSingleDepth3 = "51761 51757 51761 81576 /usr/bin/login\n" +
			"81517 51761 81517 81576 -/bin/zsh\n" +
			"81576 81517 81576 81576 sleep\n"
		fgSingleDepth2 = "81517 81427 81517 81576 -zsh\n" +
			"81576 81517 81576 81576 sleep\n"
		// Review regressions (codex-lead u2h6 rounds 1 & 2): exec'ing a
		// non-shell binary or a shell script ("/bin/zsh -f job.zsh") in place
		// keeps ancestry depth 1 or 2 with no leading "-" login-shell marker
		// and must refuse.
		fgExecDirect      = "31819 31777 31819 31819 /bin/sleep\n"
		fgExecLogin       = "51761 51757 51761 31819 /usr/bin/login\n31819 51761 31819 31819 /bin/sleep\n"
		fgExecShellJob    = " 6672  6657  6672 6672 /bin/zsh\n"
		fgMultiWithSpaces = "51761 51757 51761 66542 /usr/bin/login\n" +
			"51901 51761 51901 66542 -/bin/zsh\n" +
			"66542 51901 66542 66542 claude\n" +
			"66598 66542 66542 66542 npm exec chrome-devtools-mcp --autoConnect\n"
	)
	for _, tc := range []struct {
		name    string
		rows    string
		wantPID int
		wantErr string
	}{
		{"idle login zsh", loginIdle, 51901, ""},
		{"idle direct zsh", directIdle, 99752, ""},
		{"idle login zsh with gitstatus helpers", gitstatusOnLogin, 81428, ""},
		{"idle direct zsh with gitstatus helpers", gitstatusOnDirect, 81428, ""},
		{"user background job", userBgJob, 81452, "another job or shell is active"},
		{"user stopped job", userStoppedJob, 81590, "another job or shell is active"},
		{"user background pipeline", userBgPipeline, 81636, "another job or shell is active"},
		{"foreground job depth 3 under login", fgSingleDepth3, 81576, "foreground job is active"},
		{"foreground job depth 2 under direct zsh", fgSingleDepth2, 81576, "foreground job is active"},
		{"exec non-shell in place direct", fgExecDirect, 31819, "foreground process is not a login shell"},
		{"exec non-shell in place under login", fgExecLogin, 31819, "foreground process is not a login shell"},
		{"exec shell script in place", fgExecShellJob, 6672, "foreground process is not a login shell"},
		{"foreground multi-process job with spaces in comm", fgMultiWithSpaces, 66542, "multiple foreground processes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ghosttyPaneForeground(tc.rows)
			if tc.wantErr == "" {
				if err != nil || got != tc.wantPID {
					t.Fatalf("ghosttyPaneForeground = (%d, %v), want (%d, nil)", got, err, tc.wantPID)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ghosttyPaneForeground = (%d, %v), want error containing %q", got, err, tc.wantErr)
			}
		})
	}
}

func (f *ghosttyRecoveryFixture) acknowledge(t *testing.T, handle string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(f.request.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{}
	for k, v := range ticket.TargetEnv {
		env = append(env, k+"="+v)
	}
	_, err = PrepareExecution(f.request.Root, handle, ticket.LaunchNonce, ExecutionEnvelope{Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *ghosttyRecoveryFixture) binding(t *testing.T) BindingRecord {
	t.Helper()
	b, err := LoadBinding(f.request.Root)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *ghosttyRecoveryFixture) closeSeatTerminal(t *testing.T, handle string) {
	t.Helper()
	b := f.binding(t)
	_, id, err := ghosttySeatIndex(b, handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.fake.run(context.Background(), "close-terminal", id); err != nil {
		t.Fatal(err)
	}
}

func (f *ghosttyRecoveryFixture) markSeatProcessExited(t *testing.T, handle string) {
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
	if err = l.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	// A reused PID with a different process start proves the previous holder exited.
	ticket.GhosttySeat.Holder.ProcessStart = "previous process start"
	if ticket.ProviderProcess != nil {
		ticket.ProviderProcess.ProcessStart = "previous process start"
	}
	if err = WriteExecutionTicket(f.request.Root, l, ticket); err != nil {
		t.Fatal(err)
	}
}

func TestGhosttySeatRecoveryTransactions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handles []string
		// One field regression replaces the package-level process inspector.
		serial bool
		check  func(*testing.T, *ghosttyRecoveryFixture)
	}{
		// fba63e3e: a matching holder was accepted while the wrapper was still spawning.
		{"unacknowledged exec", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.atSubmit = func(j LaunchJournal) {
				l, err := AcquireLease(f.request.Root, j.LaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = l.Release() }()
				if err = l.LockHandles("first"); err != nil {
					t.Fatal(err)
				}
				if _, err = CompareAndSwapExecutionTicket(f.request.Root, l, "first", ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
					t.Fatal(err)
				}
			}
			if got := f.refused(t, true); !strings.Contains(got.Evidence, "not acknowledged") {
				t.Fatalf("wrong refusal: %s", got.Evidence)
			}
		}},
		// The publication review found that dropping the tty comparison accepted a different terminal.
		{"different controlling terminal", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.holderTTY = "ttys006"
			if got := f.refused(t, true); !strings.Contains(got.Evidence, "replacement holder has a different controlling terminal") {
				t.Fatalf("wrong refusal: %+v", got)
			}
		}},
		// The publication review found a holder that exited during the final provider confirmation.
		{"holder exits during publication", nil, true, func(t *testing.T, f *ghosttyRecoveryFixture) {
			check := f.request.CheckSeatRuntime
			original := inspectProcess
			t.Cleanup(func() { inspectProcess = original })
			proofs := 0
			f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
				if state == SeatReplacement {
					proofs++
					if proofs == 2 {
						inspectProcess = func(pid int) processInfo {
							if pid == ticket.GhosttySeat.Holder.PID {
								// The fixture also uses this process for the lease holder.
								inspectProcess = original
								return processInfo{PID: pid}
							}
							return original(pid)
						}
					}
				}
				return check(ticket, state)
			}
			if got := f.refused(t, true); !strings.Contains(got.Evidence, "replacement holder changed during confirmation") {
				t.Fatalf("wrong refusal: %+v", got)
			}
		}},
		// Second review: a bound seat removed from the declaration was reported recovered without a split.
		{"undeclared missing seat", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.request.Config.Agents = f.request.Config.Agents[1:]
			got := f.refused(t, false)
			if got.Reason != "inspect_unknown" || !strings.Contains(got.Remedy, "missing seat(s) first") {
				t.Fatalf("missing original whole-window remedy: %+v", got)
			}
		}},
		// fba63e3e: the second missing seat was acted on with the first seat's stale inventory and lease.
		{"fresh observations per seat", []string{"first", "second", "neighbor"}, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.closeSeatTerminal(t, "second")
			f.markSeatProcessExited(t, "second")
			second, err := LoadExecutionTicket(f.request.Root, "second")
			if err != nil {
				t.Fatal(err)
			}
			var firstNonce string
			run := f.backend.run
			f.backend.run = func(ctx context.Context, args ...string) (string, error) {
				if firstNonce != "" && args[0] == "window-terminals" {
					if _, exists, err := loadOptionalJournal(f.request.Root); err == nil && !exists {
						lease, err := inspectLeaseLocked(f.request.Root)
						if err != nil || lease.State != LeaseValid || lease.Nonce == firstNonce {
							t.Fatalf("next seat inventory under lease %+v, first nonce %s, error %v", lease, firstNonce, err)
						}
						firstNonce = ""
						out, err := run(ctx, args...)
						f.fake.windows[0].terminals = append(f.fake.windows[0].terminals, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
						return out, err
					}
				}
				return run(ctx, args...)
			}
			f.atSubmit = func(j LaunchJournal) { firstNonce = j.LaunchNonce; f.acknowledge(t, j.GhosttySeat.Handle) }
			got, err := Reconcile(f.request)
			if err != nil || got.AggregateCode != 6 || !slices.Equal(f.dispatched, []string{"first"}) {
				t.Fatalf("result=%+v err=%v sends=%v", got, err, f.dispatched)
			}
			current, err := LoadExecutionTicket(f.request.Root, "second")
			if err != nil || !reflect.DeepEqual(current, second) {
				t.Fatal("second ticket changed")
			}
			if _, exists, err := loadOptionalJournal(f.request.Root); err != nil || exists {
				t.Fatal("second seat journaled before inventory check")
			}
		}},
		// fba63e3e: replay routed an already-published candidate to ordinary whole-layout recovery.
		{"publication before journal clear", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			var saved LaunchJournal
			f.atSubmit = func(j LaunchJournal) { saved = j; f.acknowledge(t, j.GhosttySeat.Handle) }
			result, err := Reconcile(f.request)
			if err != nil || result.Outcome != OutcomeRecovered {
				t.Fatalf("publish: %+v, %v", result, err)
			}
			lease, err := AcquireLease(f.request.Root, saved.LaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			if err = WriteJournal(f.request.Root, lease, saved); err != nil {
				t.Fatal(err)
			}
			if err = lease.Release(); err != nil {
				t.Fatal(err)
			}
			result, err = Reconcile(f.request)
			if err != nil || result.Outcome != OutcomeRecovered || len(f.dispatched) != 1 {
				t.Fatalf("replay: %+v, %v; sends=%v", result, err, f.dispatched)
			}
			if _, exists, err := loadOptionalJournal(f.request.Root); err != nil || exists {
				t.Fatal("published intent retained")
			}
		}},
		// 88b911d4: an acknowledged wrapper and an advertised image basename claimed provider success.
		{"acknowledged wrapper without provider report", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.request.CheckSeatRuntime = func(_ ExecutionTicket, state SeatRuntimeState) (string, error) {
				if state == SeatExited {
					return "", nil
				}
				return "", errors.New("provider has not reported the saved conversation")
			}
			if got := f.refused(t, true); !strings.Contains(got.Evidence, "has not reported") {
				t.Fatalf("wrong refusal: %s", got.Evidence)
			}
			j, err := LoadJournal(f.request.Root)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := AcquireLease(f.request.Root, j.LaunchNonce)
			if err != nil {
				t.Fatal(err)
			}
			if err = ClearJournal(f.request.Root, lease, j); err != nil {
				t.Fatal(err)
			}
			if err = lease.Release(); err != nil {
				t.Fatal(err)
			}
			_, candidate, _ := ghosttySeatIndex(*j.CandidateBinding, "first")
			window, _, err := parseGhosttyWindowResource(f.binding(t))
			if err != nil {
				t.Fatal(err)
			}
			before := len(f.fake.ops())
			got, err := Reconcile(f.request)
			want := "inspect unbound terminal(s) " + candidate + " in Ghostty window " + window + " for a partial split"
			if err != nil || got.AggregateCode != 6 || !strings.Contains(got.Remedy, want) {
				t.Fatalf("after cleanup: %+v, %v", got, err)
			}
			for _, op := range f.fake.ops()[before:] {
				if op[0] == "split" {
					t.Fatal("split again after cleanup")
				}
			}
		}},
		// 88b911d4: losing the whole window passed a released launch lease to Create.
		{"whole window absent", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.fake.windows = nil
			f.backend.run = f.fake.run
			got, err := Reconcile(f.request)
			if err != nil || got.Outcome != OutcomeCreated || got.AggregateCode != 0 {
				t.Fatalf("recreate: %+v, %v", got, err)
			}
		}},
		// The recovery review found a seat intent could appear after planning while its window disappeared.
		{"seat intent appears before binding inspection", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			f.atSubmit = func(LaunchJournal) {}
			f.refused(t, true)
			f.backend.run = f.fake.run
			path := JournalPath(f.request.Root.Base())
			// Expose the genuine interrupted transaction at the lease boundary.
			if err := os.Rename(path, path+".held"); err != nil {
				t.Fatal(err)
			}
			f.request.CrashHook = func(step string) error {
				if step == "lease_acquired" {
					f.fake.windows = nil
					return os.Rename(path+".held", path)
				}
				return nil
			}
			before := f.binding(t)
			got, err := Reconcile(f.request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "launch_journal_changed" || !reflect.DeepEqual(before, f.binding(t)) {
				t.Fatalf("raced intent: %+v, %v", got, err)
			}
			j, err := LoadJournal(f.request.Root)
			if err != nil || j.GhosttySeat == nil {
				t.Fatalf("seat intent lost: %v", err)
			}
		}},
		// 88b911d4: the last confirmation allowed a new unbound terminal to slip into the window before publication.
		{"inventory changes under publication lease", nil, false, func(t *testing.T, f *ghosttyRecoveryFixture) {
			check := f.request.CheckSeatRuntime
			proofs := 0
			f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
				if state == SeatReplacement {
					proofs++
					if proofs == 2 {
						f.fake.windows[0].terminals = append(f.fake.windows[0].terminals, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
					}
				}
				return check(ticket, state)
			}
			f.refused(t, true)
			if proofs != 2 {
				t.Fatalf("provider confirmations=%d", proofs)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.serial {
				t.Parallel()
			}
			handles := tc.handles
			if handles == nil {
				handles = []string{"first", "neighbor"}
			}
			f := newGhosttyRecoveryFixture(t, handles...)
			f.backend.sleep = func(context.Context, time.Duration) error { return errors.New("end bounded observation") }
			f.closeSeatTerminal(t, "first")
			f.markSeatProcessExited(t, "first")
			tc.check(t, f)
		})
	}
}

func (f *ghosttyRecoveryFixture) refused(t *testing.T, dispatched bool) ReconcileResult {
	t.Helper()
	beforeOps := len(f.fake.ops())
	before := f.binding(t)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired || !reflect.DeepEqual(before, f.binding(t)) {
		t.Fatalf("refusal: %+v, %v", got, err)
	}
	if !dispatched {
		for _, op := range f.fake.ops()[beforeOps:] {
			if op[0] == "split" {
				t.Fatalf("split before refusal: %v", op)
			}
		}
	}
	if dispatched != (len(f.dispatched) > 0) {
		t.Fatalf("dispatched=%v; result=%+v", f.dispatched, got)
	}
	j, exists, err := loadOptionalJournal(f.request.Root)
	if err != nil || exists != dispatched {
		t.Fatalf("intent present=%t error=%v", exists, err)
	}
	if exists && (j.GhosttySeat == nil || !strings.Contains(got.Remedy, "--dry-run")) {
		t.Fatalf("missing interrupted recovery remedy: %+v", got)
	}
	return got
}
