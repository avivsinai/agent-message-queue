//go:build !windows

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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	ghosttyIdleShellRows = "399327 1 399327 9999 /usr/bin/login\n9999 399327 9999 9999 -/bin/zsh\n"
	ghosttyBusyShellRows = "500 1 500 700 /usr/bin/login\n600 500 600 700 -/bin/zsh\n700 600 700 700 claude\n701 700 700 700 /opt/homebrew/bin/amq\n"
)

type ghosttySeatFixture struct {
	t          *testing.T
	base       *ghosttyRecoveryFixture
	replace    SeatReplaceRequest
	remove     SeatRemoveRequest
	removeCfg  ProjectConfig
	loadErr    error
	priorConv  ConversationRecord
	dispatched []string
	onSubmit   func(LaunchJournal)
}

func newGhosttySeatFixture(t *testing.T, handles []string, target string, paneAbsent bool) *ghosttySeatFixture {
	t.Helper()
	base := newGhosttyRecoveryFixture(t, handles...)
	// Mark all initial seat tickets with a non-ancestor holder so the test
	// runner acts as an independent caller outside all bound seats.
	for _, h := range handles {
		editGhosttyTicket(t, base.request.Root, h, func(ticket *ExecutionTicket) {
			if ticket.GhosttySeat != nil && ticket.GhosttySeat.Holder != nil {
				ticket.GhosttySeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
			}
		})
	}
	base.markSeatProcessExited(t, target)
	base.useIdleShell(t, ghosttyIdleShellRows)
	if paneAbsent {
		base.closeSeatTerminal(t, target)
	}

	stateDir := t.TempDir()
	trust, err := OpenSessionTrustStore(stateDir, base.request.ProjectRoot, "", base.request.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	req := SeatReplaceRequest{
		Context:      context.Background(),
		ProjectRoot:  base.request.ProjectRoot,
		Session:      base.request.Session,
		Handle:       target,
		AMQPath:      base.request.AMQPath,
		Root:         base.request.Root,
		Config:       base.request.Config,
		Adapters:     base.request.Adapters,
		Backends:     base.request.Backends,
		TrustStore:   trust,
		HostIdentity: base.request.HostIdentity,
		ConfirmTrust: func(_ Plan, _ string) (bool, error) { return true, nil },
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			if state == SeatExited {
				return "", nil
			}
			return "wake/" + ticket.LaunchNonce, nil
		},
	}
	req.ReloadConfig = func() (ProjectConfig, error) { return req.Config, nil }
	normalized, err := req.Config.withConsultantAgents()
	if err != nil {
		t.Fatal(err)
	}
	req.Config = normalized

	amqExec, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	_, _, freshDigest, _, _, err := buildSeatReplaceFreshPlan(req, req.Config, amqExec, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.Replace(TrustRecord{SemanticDigest: freshDigest}); err != nil {
		t.Fatal(err)
	}

	priorConv, err := LoadConversation(base.request.Root, target)
	if err != nil {
		t.Fatal(err)
	}

	removeCfg := base.request.Config
	filtered := make([]ProjectAgentConfig, 0, len(removeCfg.Agents))
	for _, a := range removeCfg.Agents {
		if a.Handle != target {
			filtered = append(filtered, a)
		}
	}
	removeCfg.Agents = filtered

	f := &ghosttySeatFixture{
		t:         t,
		base:      base,
		replace:   req,
		removeCfg: removeCfg,
		priorConv: priorConv,
	}
	f.remove = SeatRemoveRequest{
		Context:      context.Background(),
		ProjectRoot:  base.request.ProjectRoot,
		Session:      base.request.Session,
		Handle:       target,
		Root:         base.request.Root,
		LoadConfig:   func() (ProjectConfig, error) { return f.removeCfg, f.loadErr },
		Backends:     base.request.Backends,
		HostIdentity: base.request.HostIdentity,
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			return "", nil
		},
	}

	// Replace the fake backend run hook so send-key-enter drives the seat_op
	// wrapper acknowledgement path cleanly (mirroring ghosttyRecoveryFixture).
	var submitted *LaunchJournal
	providerPID := os.Getpid()
	base.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if submitted != nil && (args[0] == "terminal-tty" || args[0] == "terminal-count") {
			j := *submitted
			submitted = nil
			if f.onSubmit != nil {
				f.onSubmit(j)
			} else if j.SeatOp != nil {
				base.acknowledge(t, j.SeatOp.Handle)
			}
		}
		if args[0] == "terminal-tty" {
			return "/dev/ttys005", nil
		}
		if args[0] == "process-tty" {
			if args[1] != strconv.Itoa(providerPID) {
				t.Fatalf("tty queried for %s, want holder %d", args[1], providerPID)
			}
			return base.holderTTY, nil
		}
		out, runErr := base.fake.run(ctx, args...)
		if args[0] == "send-key-enter" && runErr == nil {
			if j, hasJ, jErr := loadOptionalJournal(base.request.Root); jErr == nil && hasJ && j.SeatOp != nil {
				f.dispatched = append(f.dispatched, j.SeatOp.Handle)
				submitted = &j
			}
		}
		return out, runErr
	}
	return f
}

func editGhosttyTicket(t *testing.T, root *fsq.DeliveryRoot, handle string, fn func(*ExecutionTicket)) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	fn(&ticket)
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestGhosttyReplaceSeatHappyPathRetainedAndAbsentPanes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paneAbsent bool
		titleFails bool
	}{
		{name: "retained_idle_pane", paneAbsent: false},
		{name: "globally_absent_pane", paneAbsent: true},
		{name: "new_pane_title_failure_is_not_fatal", paneAbsent: true, titleFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", tc.paneAbsent)
			origBinding := f.base.binding(t)
			leadTicketBefore, err := LoadExecutionTicket(f.replace.Root, "lead")
			if err != nil {
				t.Fatal(err)
			}
			leadConvBefore, err := LoadConversation(f.replace.Root, "lead")
			if err != nil {
				t.Fatal(err)
			}

			// Dry-run is strictly read-only.
			dry := f.replace
			dry.DryRun = true
			dryRes := ReplaceSeat(dry)
			if dryRes.ExitCode != 0 || dryRes.Outcome != "would_replace" || dryRes.Binding != "retained" ||
				dryRes.Backend == nil || *dryRes.Backend != LauncherGhostty || !reflect.DeepEqual(dryRes.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("dry-run = %+v", dryRes)
			}
			if b := f.base.binding(t); !reflect.DeepEqual(b, origBinding) {
				t.Fatalf("dry-run mutated binding: %+v", b)
			}

			if tc.titleFails {
				f.base.fake.fail = "name-overrides"
			}
			beforeOps := len(f.base.fake.ops())
			res := ReplaceSeat(f.replace)
			if res.ExitCode != 0 || res.Outcome != "replaced" || res.Reason != "replaced" ||
				res.Binding != "updated" || res.LayoutGeneration != origBinding.LaunchNonce ||
				res.PreviousGeneration != origBinding.EffectiveGeneration() ||
				res.Generation == origBinding.EffectiveGeneration() ||
				res.Target.Resource == "" ||
				res.Target.ConversationDisposition != "fresh" || res.Target.Mailbox != "preserved" ||
				!reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("apply = %+v", res)
			}
			if tc.paneAbsent {
				if res.Target.Resource == res.Target.PreviousResource {
					t.Fatalf("absent-pane replace should allocate a new terminal: %+v", res)
				}
			} else {
				if res.Target.Resource != res.Target.PreviousResource {
					t.Fatalf("retained idle-pane replace should reuse terminal: %+v", res)
				}
			}

			var splits, ctrlCs, inputs, enters, names int
			for _, op := range f.base.fake.ops()[beforeOps:] {
				switch op[0] {
				case "split":
					splits++
				case "send-control-c":
					ctrlCs++
				case "input-text":
					inputs++
				case "send-key-enter":
					enters++
				case "name-overrides":
					names++
					want := []string{"name-overrides", "", "", "collab", strings.TrimPrefix(res.Target.Resource, ghosttyTerminalPrefix), "collab/coder"}
					if !reflect.DeepEqual(op, want) {
						t.Fatalf("replacement name override = %v, want %v", op, want)
					}
				}
			}
			wantNames := 0
			if tc.paneAbsent {
				wantNames = 1
			}
			if names != wantNames {
				t.Fatalf("name-overrides=%d, want %d", names, wantNames)
			}
			if tc.paneAbsent && (splits != 1 || ctrlCs != 0 || inputs != 1 || enters != 1) {
				t.Fatalf("absent-pane ops: splits=%d ctrlC=%d inputs=%d enters=%d", splits, ctrlCs, inputs, enters)
			}
			if !tc.paneAbsent && (splits != 0 || ctrlCs != 1 || inputs != 1 || enters != 1) {
				t.Fatalf("retained-pane ops: splits=%d ctrlC=%d inputs=%d enters=%d", splits, ctrlCs, inputs, enters)
			}

			afterBinding := f.base.binding(t)
			if afterBinding.LaunchNonce != origBinding.LaunchNonce || afterBinding.Revision != res.Generation {
				t.Fatalf("binding generations: got %+v want nonce=%s rev=%s", afterBinding, origBinding.LaunchNonce, res.Generation)
			}
			if newRes, count := findBoundResource(afterBinding, "coder"); count != 1 || newRes.OpaqueID != res.Target.Resource {
				t.Fatalf("updated coder resource = %+v count=%d want %s", newRes, count, res.Target.Resource)
			}
			if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || hasJ {
				t.Fatalf("journal should be cleared: has=%v err=%v", hasJ, err)
			}

			afterConv, err := LoadConversation(f.replace.Root, "coder")
			if err != nil || afterConv.State != CaptureReady || afterConv.Identity.ID == f.priorConv.Identity.ID {
				t.Fatalf("coder conversation = %+v err=%v prior=%+v", afterConv, err, f.priorConv)
			}
			if leadAfter, err := LoadExecutionTicket(f.replace.Root, "lead"); err != nil || !reflect.DeepEqual(leadAfter, leadTicketBefore) {
				t.Fatalf("lead ticket mutated: %+v err=%v", leadAfter, err)
			}
			if leadConvAfter, err := LoadConversation(f.replace.Root, "lead"); err != nil || !reflect.DeepEqual(leadConvAfter, leadConvBefore) {
				t.Fatalf("lead conversation mutated: %+v err=%v", leadConvAfter, err)
			}
		})
	}
}

// Regression for the Ghostty consultant-layout review follow-up: recovery
// recreates a consultant in the top row, not below it in the coder row.
func TestGhosttyConsultantRecoveryRestoresTopRow(t *testing.T) {
	for _, mode := range []string{"reconcile", "replace", "replace_skips_dead_left_neighbor"} {
		t.Run(mode, func(t *testing.T) {
			handles := []string{"collab-lead", "collab-consultant-1", "collab-consultant-2", "coder"}
			var fixture *ghosttyRecoveryFixture
			var beforeOps int
			switch mode {
			case "reconcile":
				fixture = newGhosttyRecoveryFixture(t, handles...)
				_, parent, err := ghosttySeatIndex(fixture.binding(t), "collab-lead")
				if err != nil {
					t.Fatal(err)
				}
				fixture.closeSeatTerminal(t, "collab-consultant-1")
				fixture.markSeatProcessExited(t, "collab-consultant-1")
				beforeOps = len(fixture.fake.ops())
				got, err := Reconcile(fixture.request)
				if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
					t.Fatalf("recover consultant = %+v, %v", got, err)
				}
				assertGhosttyConsultantRecoverySplit(t, fixture, beforeOps, parent)
			case "replace":
				seat := newGhosttySeatFixture(t, handles, "collab-consultant-1", true)
				fixture = seat.base
				_, parent, err := ghosttySeatIndex(fixture.binding(t), "collab-lead")
				if err != nil {
					t.Fatal(err)
				}
				beforeOps = len(fixture.fake.ops())
				got := ReplaceSeat(seat.replace)
				if got.ExitCode != 0 || got.Outcome != "replaced" {
					t.Fatalf("replace consultant = %+v", got)
				}
				assertGhosttyConsultantRecoverySplit(t, fixture, beforeOps, parent)
			case "replace_skips_dead_left_neighbor":
				fixture = newGhosttyRecoveryFixture(t, handles...)
				binding := fixture.binding(t)
				plan := Plan{Agents: make([]AgentPlan, len(handles))}
				live := make([]string, 0, len(handles)-2)
				for i, handle := range handles {
					plan.Agents[i].Handle = handle
					_, id, err := ghosttySeatIndex(binding, handle)
					if err != nil {
						t.Fatal(err)
					}
					if handle != "collab-consultant-1" && handle != "collab-consultant-2" {
						live = append(live, id)
					}
				}
				var logLines strings.Builder
				fixture.backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
				parent, direction, err := fixture.backend.ghosttySeatSplitTarget(plan, binding, "collab-consultant-2", live)
				_, lead, leadErr := ghosttySeatIndex(binding, "collab-lead")
				if err != nil || leadErr != nil || parent != lead || direction != "right" {
					t.Fatalf("nearest live recovery parent = %s %s, %v; want lead %s right", parent, direction, err, lead)
				}
				if !strings.Contains(logLines.String(), "nearest live top-row seat collab-lead") {
					t.Fatalf("nearest live fallback was not logged: %q", logLines.String())
				}
			}
		})
	}
}

func assertGhosttyConsultantRecoverySplit(t *testing.T, fixture *ghosttyRecoveryFixture, beforeOps int, parent string) {
	t.Helper()
	splits := 0
	for _, op := range fixture.fake.ops()[beforeOps:] {
		if op[0] != "split" {
			continue
		}
		splits++
		if op[1] != parent || op[3] != "right" {
			t.Fatalf("consultant recovery split = %v, want right split from lead %s", op, parent)
		}
	}
	if splits != 1 {
		t.Fatalf("consultant recovery splits = %d, want 1", splits)
	}
}

func TestGhosttyReplaceSeatKeepConversationResumesSavedID(t *testing.T) {
	f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
	f.replace.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.replace.Root, "coder")
	f.replace.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "new-model"}
	f.replace.KeepConversation = true
	res := ReplaceSeat(f.replace)
	if res.ExitCode != 0 || res.Target.ConversationDisposition != string(DispositionResumed) {
		t.Fatalf("keep = %+v remedy=%s", res, seatRemedy(res))
	}
	after, err := LoadConversation(f.replace.Root, "coder")
	if err != nil || !reflect.DeepEqual(after, f.priorConv) {
		t.Fatalf("saved conversation changed: before=%+v after=%+v err=%v", f.priorConv, after, err)
	}
	ticket, err := LoadExecutionTicket(f.replace.Root, "coder")
	if err != nil || ticket.ConversationID != f.priorConv.Identity.ID || !slices.Contains(ticket.TargetArgv, "new-model") {
		t.Fatalf("ticket = %+v err=%v", ticket, err)
	}
}

func TestGhosttyReplaceSeatPreflightRefusalsAndStop(t *testing.T) {
	t.Run("busy_pane_refused_with_and_without_stop", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.useIdleShell(t, ghosttyBusyShellRows)

		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("busy pane = %+v", res)
		}
		stopReq := f.replace
		stopReq.Stop = true
		stopRes := ReplaceSeat(stopReq)
		if stopRes.ExitCode != 6 || stopRes.Reason != StopLiveSeatReason(ClaudeProvider) {
			t.Fatalf("busy pane --stop = %+v", stopRes)
		}
	})

	// Review finding: replacement of a merged-away seat must offer a non-destructive move-back remedy.
	t.Run("moved_terminal_outside_window_refused", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		_, oldID, err := ghosttySeatIndex(f.base.binding(t), "coder")
		if err != nil {
			t.Fatal(err)
		}
		f.base.closeSeatTerminal(t, "coder")
		f.base.fake.windows = append(f.base.fake.windows, fakeGhosttyWindow{
			id:        "other-window",
			tabID:     "other-tab",
			terminals: []string{oldID},
		})
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("moved terminal = %+v", res)
		}
		if res.Remedy == nil || !strings.Contains(*res.Remedy, "move this team's tab or moved terminal back into Ghostty window") ||
			!strings.Contains(*res.Remedy, "then run the same command again") || strings.Contains(*res.Remedy, "close this team's terminals") {
			t.Fatalf("moved terminal remedy = %q, want move-back remedy", seatRemedy(res))
		}
	})

	t.Run("vanished_sole_window_refused", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"solo"}, "solo", false)
		f.base.fake.windows = nil
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_terminal_absent" {
			t.Fatalf("vanished sole window = %+v", res)
		}
	})

	t.Run("vanished_sole_tab_names_tab", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"solo"}, "solo", false)
		addGhosttySiblingTeamTab(f.base.fake)
		closeGhosttyTestTeamTab(t, f.base.fake, f.base.binding(t))
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_terminal_absent" || res.Remedy == nil || !strings.Contains(*res.Remedy, "team tab") {
			t.Fatalf("vanished sole tab = %+v, want a tab-specific refusal", res)
		}
	})

	// Review finding: moving a dragged tab back must make seat replacement safe to retry.
	t.Run("dragged_tab_restore_then_replace_works", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		addGhosttySiblingTeamTab(f.base.fake)
		binding := f.base.binding(t)
		dragGhosttyTestMainTabToNewWindow(t, f.base.fake, binding)
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Remedy == nil || !strings.Contains(*res.Remedy, "move this team's tab or moved terminal back into Ghostty window") ||
			strings.Contains(*res.Remedy, "close this team's terminals") {
			t.Fatalf("dragged tab = %+v, want move-back remedy", res)
		}
		restoreGhosttyDraggedTab(t, f.base.fake, binding)
		if res = ReplaceSeat(f.replace); res.ExitCode != 0 {
			t.Fatalf("replacement after restoring tab = %+v, want success", res)
		}
	})

	// Review finding: a deleted original window requires whole-team recovery before replacement can succeed.
	t.Run("missing_window_whole_team_recovery_then_replace_works", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		binding := f.base.binding(t)
		dragGhosttyTestMainTabToNewWindow(t, f.base.fake, binding)
		f.base.fake.windows = f.base.fake.windows[1:]
		res := ReplaceSeat(f.replace)
		want := ghosttyRecreateTabRemedy(f.replace.ProjectRoot, f.replace.Session)
		if res.ExitCode != 6 || res.Remedy == nil || !strings.Contains(*res.Remedy, want) || strings.Contains(*res.Remedy, "move this team's tab") {
			t.Fatalf("missing-window replacement = %+v, want whole-team recovery %q", res, want)
		}
		f.base.markSeatProcessExited(t, "lead")
		f.base.markSeatProcessExited(t, "coder")
		tabID, err := ghosttyTabResource(binding)
		if err != nil {
			t.Fatal(err)
		}
		f.base.fake.closeTab("dragged-window", tabID)
		recovered, err := Reconcile(f.base.request)
		if err != nil || recovered.AggregateCode != 0 || recovered.Outcome != OutcomeCreated {
			t.Fatalf("whole-team recovery = %+v, %v, want created", recovered, err)
		}
		if res = ReplaceSeat(f.replace); res.ExitCode != 0 {
			t.Fatalf("replacement after whole-team recovery = %+v, want success", res)
		}
	})

	t.Run("wrong_app_generation_refused", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.fake.generation = "99999:1700000000"
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "backend_unverified" {
			t.Fatalf("wrong app generation = %+v", res)
		}
	})

	t.Run("generation_mismatch_and_undeclared_and_untrusted", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.replace
		req.Generation = "019c5a10-75d8-7eef-8db7-5ee77f70e000"
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "generation_mismatch" {
			t.Fatalf("generation mismatch = %+v", res)
		}

		undecl := f.replace
		undecl.Config = f.removeCfg
		undecl.ReloadConfig = func() (ProjectConfig, error) { return f.removeCfg, nil }
		if res := ReplaceSeat(undecl); res.ExitCode != 6 || res.Reason != "seat_not_declared" {
			t.Fatalf("undeclared = %+v", res)
		}

		untrusted := f.replace
		untrusted.ConfirmTrust = nil
		stateDir := t.TempDir()
		freshTrust, err := OpenSessionTrustStore(stateDir, f.replace.ProjectRoot, "", f.replace.Root.Base())
		if err != nil {
			t.Fatal(err)
		}
		untrusted.TrustStore = freshTrust
		if res := ReplaceSeat(untrusted); res.ExitCode != 6 || res.Reason != "untrusted_config_digest" {
			t.Fatalf("untrusted = %+v", res)
		}
	})

	t.Run("stop_retires_leftover_wake_on_exited_seat", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		retired := false
		req := f.replace
		req.Stop = true
		req.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
			return "wake_active_or_unverified", errors.New("stale wake")
		}
		req.PlanStopSeats = func(sReq StopSeatsRequest) (StopSeatPlan, string, string, error) {
			sReq.Targets[0].StopState = "already_exited"
			sReq.Targets[0].WakeState = "would_retire"
			return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
				retired = true
				targets[0].WakeState = "retired"
				return "", "", nil
			}}, "", "", nil
		}
		res := ReplaceSeat(req)
		if res.ExitCode != 0 || res.Outcome != "replaced" || !retired || res.Target.WakeState != "retired" {
			t.Fatalf("stop wake retire = %+v retired=%v", res, retired)
		}
	})
}

func TestGhosttyReplaceSeatCrashRecoveryAndAbandonFailed(t *testing.T) {
	t.Run("intent_crash_rolls_back_cleanly", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_intent_written" {
				return errors.New("boom intent")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash intent = %+v", res)
		}
		retry := f.replace
		if res := ReplaceSeat(retry); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("rollback = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || hasJ {
			t.Fatalf("journal not cleared: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("in_pane_pre_dispatch_ticket_crash_rolls_back_cleanly", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		origTicket, err := LoadExecutionTicket(f.replace.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_ticket_staged" {
				return errors.New("boom staged")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash staged = %+v", res)
		}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("rollback pre-dispatch = %+v", res)
		}
		if gotConv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("prior conversation not restored: %+v err=%v", gotConv, err)
		}
		if gotTicket, err := LoadExecutionTicket(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(gotTicket, origTicket) {
			t.Fatalf("prior ticket not restored: %+v err=%v", gotTicket, err)
		}
	})

	t.Run("split_mutated_before_ticket_partial_then_abandon_failed", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", true)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_mutated" {
				return errors.New("boom mutated")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash mutated = %+v", res)
		}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_partial" {
			t.Fatalf("partial refusal = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		failProviderExecForTest(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)
		editGhosttyTicket(t, f.replace.Root, "coder", func(ticket *ExecutionTicket) {
			if ticket.GhosttySeat != nil && ticket.GhosttySeat.Holder != nil {
				ticket.GhosttySeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
			}
		})
		abandon := f.replace
		abandon.AbandonFailed = true
		res := ReplaceSeat(abandon)
		if res.ExitCode != 0 || res.Outcome != "abandoned_failed" || res.Binding != "updated" {
			t.Fatalf("abandon partial split = %+v", res)
		}
		if b := f.base.binding(t); len(boundHandlesSorted(b)) != 1 || boundHandlesSorted(b)[0] != "lead" {
			t.Fatalf("settled binding should retain only lead: %+v", b)
		}
		if gotConv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("prior conversation not restored: %+v err=%v", gotConv, err)
		}
		if _, hasT, err := loadOptionalExecutionTicket(f.replace.Root, "coder"); err != nil || hasT {
			t.Fatalf("untouched prior ticket should be retired: has=%v err=%v", hasT, err)
		}
	})

	t.Run("published_before_journal_clear_finishes", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_binding_published" {
				return errors.New("boom published")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash published = %+v", res)
		}
		// Simulate an independent caller outside the newly spawned replacement seat.
		editGhosttyTicket(t, f.replace.Root, "coder", func(ticket *ExecutionTicket) {
			if ticket.GhosttySeat != nil && ticket.GhosttySeat.Holder != nil {
				ticket.GhosttySeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
			}
		})
		dry := f.replace
		dry.DryRun = true
		if dryRes := ReplaceSeat(dry); dryRes.ExitCode != 6 || dryRes.Reason != "seat_replace_exited_after_ack" {
			t.Fatalf("dry published = %+v", dryRes)
		}
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
			t.Fatalf("finish published = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || hasJ {
			t.Fatalf("journal not cleared: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("unprogressed_idle_pane_abandon_failed_and_sole_seat_unlink", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"solo"}, "solo", false)
		f.base.backend.sleep = func(context.Context, time.Duration) error { return errors.New("bounded poll") }
		f.onSubmit = func(LaunchJournal) {} // wrapper never acknowledges

		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
			t.Fatalf("unconfirmed idle = %+v", res)
		}
		abandon := f.replace
		abandon.AbandonFailed = true
		abRes := ReplaceSeat(abandon)
		if abRes.ExitCode != 0 || abRes.Outcome != "abandoned_failed" || abRes.Binding != "absent" || abRes.Generation != "" {
			t.Fatalf("sole-seat abandon = %+v", abRes)
		}
		if _, hasB, err := loadOptionalBinding(f.replace.Root); err != nil || hasB {
			t.Fatalf("sole-seat binding should be unlinked: has=%v err=%v", hasB, err)
		}
		if gotConv, err := LoadConversation(f.replace.Root, "solo"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("prior conversation not restored: %+v err=%v", gotConv, err)
		}
		if _, hasT, err := loadOptionalExecutionTicket(f.replace.Root, "solo"); err != nil || hasT {
			t.Fatalf("pending seat ticket should be unlinked: has=%v err=%v", hasT, err)
		}
	})

	t.Run("absent_target_enforces_wake_vacancy_and_stop", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.backend.sleep = func(context.Context, time.Duration) error { return errors.New("bounded poll") }
		f.onSubmit = func(LaunchJournal) {}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
			t.Fatalf("unconfirmed = %+v", res)
		}
		// Close target terminal externally so Case A (globally absent) runs.
		f.base.closeSeatTerminal(t, "coder")

		blocked := f.replace
		blocked.AbandonFailed = true
		blocked.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
			return "wake_active_or_unverified", errors.New("active wake")
		}
		if res := ReplaceSeat(blocked); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
			t.Fatalf("absent target should refuse active wake: %+v", res)
		}

		// With --stop, wake is retired and absent target settles cleanly.
		retired := false
		stopped := blocked
		stopped.Stop = true
		stopped.PlanStopSeats = func(sReq StopSeatsRequest) (StopSeatPlan, string, string, error) {
			sReq.Targets[0].StopState = "already_exited"
			sReq.Targets[0].WakeState = "would_retire"
			return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
				retired = true
				targets[0].WakeState = "retired"
				return "", "", nil
			}}, "", "", nil
		}
		res := ReplaceSeat(stopped)
		if res.ExitCode != 0 || res.Outcome != "abandoned_failed" || !retired {
			t.Fatalf("absent target --stop = %+v retired=%v", res, retired)
		}
	})

	t.Run("lost_sibling_after_settling_written_refuses_without_mutating_artifacts", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.backend.sleep = func(context.Context, time.Duration) error { return errors.New("bounded poll") }
		f.onSubmit = func(LaunchJournal) {}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
			t.Fatalf("unconfirmed = %+v", res)
		}
		f.base.closeSeatTerminal(t, "coder")

		abandon := f.replace
		abandon.AbandonFailed = true
		abandon.CrashHook = func(stage string) error {
			if stage == "seat_ghostty_settling_written" {
				// Sibling vanishes right after settling_absent journal is persisted.
				f.base.fake.windows = nil
			}
			return nil
		}
		origBinding := f.base.binding(t)
		res := ReplaceSeat(abandon)
		if res.ExitCode != 6 || res.Reason != "layout_changed" {
			t.Fatalf("lost sibling during settling = %+v", res)
		}
		if gotB := f.base.binding(t); !reflect.DeepEqual(gotB, origBinding) {
			t.Fatalf("binding mutated despite lost sibling: %+v", gotB)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || !hasJ {
			t.Fatalf("settling journal should remain for inspection: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("acked_then_exited_publishes_and_reports_exited_after_ack", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.onSubmit = func(j LaunchJournal) {
			f.base.acknowledge(t, j.SeatOp.Handle)
			editGhosttyTicket(t, f.replace.Root, j.SeatOp.Handle, func(ticket *ExecutionTicket) {
				ticket.GhosttySeat.Holder.ProcessStart = "exited-after-ack"
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
			})
		}
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
			t.Fatalf("exited after ack = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || hasJ {
			t.Fatalf("journal should be cleared after exited_after_ack: has=%v err=%v", hasJ, err)
		}
	})
}

func TestGhosttyReplaceSeatReportsAcknowledgementTimeout(t *testing.T) {
	f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
	f.onSubmit = func(LaunchJournal) {} // The replacement never acknowledges.
	polls := 0
	f.base.backend.sleep = func(context.Context, time.Duration) error {
		polls++
		if polls > 1 {
			t.Fatal("acknowledgement timeout did not stop polling")
		}
		return context.DeadlineExceeded
	}
	if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("unacknowledged replacement = %+v", res)
	}
}

func TestGhosttyRemoveSeatHappyPathAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paneAbsent bool
	}{
		{name: "retained_idle_terminal", paneAbsent: false},
		{name: "globally_absent_terminal", paneAbsent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", tc.paneAbsent)
			origBinding := f.base.binding(t)
			leadTicketBefore, err := LoadExecutionTicket(f.remove.Root, "lead")
			if err != nil {
				t.Fatal(err)
			}

			dry := f.remove
			dry.DryRun = true
			if dryRes := RemoveSeat(dry); dryRes.ExitCode != 0 || dryRes.Outcome != "would_remove" || dryRes.Target.Ticket != "would_remove" {
				t.Fatalf("dry remove = %+v", dryRes)
			}

			beforeOps := len(f.base.fake.ops())
			res := RemoveSeat(f.remove)
			if res.ExitCode != 0 || res.Outcome != "removed" || res.Binding != "updated" ||
				res.LayoutGeneration != origBinding.LaunchNonce || res.Generation == origBinding.EffectiveGeneration() ||
				res.Target.Ticket != "removed" || res.Target.Conversation != "preserved" || res.Target.Mailbox != "preserved" ||
				!reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("remove = %+v", res)
			}
			closedCount := 0
			for _, op := range f.base.fake.ops()[beforeOps:] {
				if op[0] == "close-terminal" {
					closedCount++
				}
			}
			if tc.paneAbsent && closedCount != 0 {
				t.Fatalf("absent terminal should not call close-terminal, got %d", closedCount)
			}
			if !tc.paneAbsent && closedCount != 1 {
				t.Fatalf("present terminal should call close-terminal once, got %d", closedCount)
			}

			afterBinding := f.base.binding(t)
			if afterBinding.LaunchNonce != origBinding.LaunchNonce || afterBinding.Revision != res.Generation ||
				!slices.Equal(boundHandlesSorted(afterBinding), []string{"lead"}) {
				t.Fatalf("after binding = %+v", afterBinding)
			}
			if _, hasT, err := loadOptionalExecutionTicket(f.remove.Root, "coder"); err != nil || hasT {
				t.Fatalf("coder ticket should be retired: has=%v err=%v", hasT, err)
			}
			if gotConv, err := LoadConversation(f.remove.Root, "coder"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
				t.Fatalf("coder conversation must be preserved: %+v err=%v", gotConv, err)
			}
			if leadAfter, err := LoadExecutionTicket(f.remove.Root, "lead"); err != nil || !reflect.DeepEqual(leadAfter, leadTicketBefore) {
				t.Fatalf("lead ticket mutated: %+v err=%v", leadAfter, err)
			}
		})
	}

	t.Run("declaration_first", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.removeCfg = f.base.request.Config // still declared
		if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("still declared = %+v", res)
		}
	})

	t.Run("last_bound_seat", func(t *testing.T) {
		t.Parallel()
		solo := newGhosttySeatFixture(t, []string{"solo"}, "solo", false)
		if res := RemoveSeat(solo.remove); res.ExitCode != 6 || res.Reason != "last_bound_seat" {
			t.Fatalf("last bound seat = %+v", res)
		}
	})

	t.Run("busy_seat", func(t *testing.T) {
		t.Parallel()
		busy := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		busy.base.useIdleShell(t, ghosttyBusyShellRows)
		if res := RemoveSeat(busy.remove); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("busy pane remove = %+v", res)
		}
	})

	// Review finding: removal of a merged-away seat must offer a non-destructive move-back remedy.
	t.Run("moved_seat", func(t *testing.T) {
		t.Parallel()
		moved := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		_, oldID, err := ghosttySeatIndex(moved.base.binding(t), "coder")
		if err != nil {
			t.Fatal(err)
		}
		moved.base.closeSeatTerminal(t, "coder")
		moved.base.fake.windows = append(moved.base.fake.windows, fakeGhosttyWindow{
			id:        "other-window",
			tabID:     "other-tab",
			terminals: []string{oldID},
		})
		res := RemoveSeat(moved.remove)
		if res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("moved terminal remove = %+v", res)
		}
		if res.Remedy == nil || !strings.Contains(*res.Remedy, "move this team's tab or moved terminal back into Ghostty window") ||
			!strings.Contains(*res.Remedy, "then run the same command again") || strings.Contains(*res.Remedy, "close this team's terminals") {
			t.Fatalf("moved terminal remove remedy = %q, want move-back remedy", seatRemedy(res))
		}
	})

	// Review finding: moving a dragged tab back must make seat removal safe to retry.
	t.Run("dragged_tab_restore_then_remove_works", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		addGhosttySiblingTeamTab(f.base.fake)
		binding := f.base.binding(t)
		dragGhosttyTestMainTabToNewWindow(t, f.base.fake, binding)
		res := RemoveSeat(f.remove)
		if res.ExitCode != 6 || res.Remedy == nil || !strings.Contains(*res.Remedy, "move this team's tab or moved terminal back into Ghostty window") ||
			strings.Contains(*res.Remedy, "close this team's terminals") {
			t.Fatalf("dragged tab remove = %+v, want move-back remedy", res)
		}
		restoreGhosttyDraggedTab(t, f.base.fake, binding)
		if res = RemoveSeat(f.remove); res.ExitCode != 0 {
			t.Fatalf("removal after restoring tab = %+v, want success", res)
		}
	})

	// Review finding: a deleted original window requires whole-team recovery without the removed seat.
	t.Run("missing_window_whole_team_recovery_removes_seat", func(t *testing.T) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		binding := f.base.binding(t)
		dragGhosttyTestMainTabToNewWindow(t, f.base.fake, binding)
		f.base.fake.windows = f.base.fake.windows[1:]
		res := RemoveSeat(f.remove)
		want := ghosttyRecreateTabRemedy(f.remove.ProjectRoot, f.remove.Session)
		if res.ExitCode != 6 || res.Remedy == nil || !strings.Contains(*res.Remedy, want) || strings.Contains(*res.Remedy, "move this team's tab") {
			t.Fatalf("missing-window removal = %+v, want whole-team recovery %q", res, want)
		}
		f.base.markSeatProcessExited(t, "lead")
		f.base.markSeatProcessExited(t, "coder")
		tabID, err := ghosttyTabResource(binding)
		if err != nil {
			t.Fatal(err)
		}
		f.base.fake.closeTab("dragged-window", tabID)
		request := f.base.request
		request.Config = f.removeCfg
		recovered, err := Reconcile(request)
		if err != nil || recovered.AggregateCode != 0 || recovered.Outcome != OutcomeCreated {
			t.Fatalf("whole-team removal recovery = %+v, %v, want created", recovered, err)
		}
		if got := boundHandlesSorted(f.base.binding(t)); !slices.Equal(got, []string{"lead"}) {
			t.Fatalf("binding after removal recovery = %v, want only lead", got)
		}
	})

	t.Run("post_close_redeclaration_preserves_mutated_journal", func(t *testing.T) {
		t.Parallel()
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		loadCalls := 0
		f.remove.LoadConfig = func() (ProjectConfig, error) {
			loadCalls++
			if loadCalls >= 3 { // post-close recheck
				return f.base.request.Config, nil
			}
			return f.removeCfg, nil
		}
		if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("post-close redeclaration = %+v", res)
		}
		if j, hasJ, err := loadOptionalJournal(f.remove.Root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("mutated journal should be preserved: has=%v j=%+v err=%v", hasJ, j, err)
		}
	})

	t.Run("post_close_stop_wake_refuses_preserving_mutated_journal", func(t *testing.T) {
		t.Parallel()
		// Post-close new wake under --stop is caught by verifyRemovePostCloseVacant.
		f2 := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f2.remove
		req.Stop = true
		planCalls := 0
		req.PlanStopSeats = func(sReq StopSeatsRequest) (StopSeatPlan, string, string, error) {
			planCalls++
			if planCalls == 1 {
				sReq.Targets[0].StopState = "already_exited"
				sReq.Targets[0].WakeState = "would_retire"
				return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
					targets[0].WakeState = "retired"
					return "", "", nil
				}}, "", "", nil
			}
			// Post-close check sees a brand-new active wake.
			sReq.Targets[0].WakeState = "would_retire"
			return nil, "", "", nil
		}
		if res := RemoveSeat(req); res.ExitCode != 6 || res.Reason != "wake_changed" {
			t.Fatalf("post-close new wake under --stop = %+v", res)
		}
		if j, hasJ, err := loadOptionalJournal(f2.remove.Root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("mutated journal should remain for retry: has=%v j=%+v err=%v", hasJ, j, err)
		}
	})
}

func TestGhosttyRemoveSeatCrashRecovery(t *testing.T) {
	for _, stage := range []string{
		"seat_remove_intent_written",
		"seat_remove_pane_closed",
		"seat_remove_mutated",
		"seat_remove_binding_published",
	} {
		t.Run(stage, func(t *testing.T) {
			f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
			req := f.remove
			req.CrashHook = func(s string) error {
				if s == stage {
					return errors.New("boom " + stage)
				}
				return nil
			}
			if res := RemoveSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
				t.Fatalf("crash at %s = %+v", stage, res)
			}
			res := RemoveSeat(f.remove)
			if stage == "seat_remove_intent_written" {
				if res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
					t.Fatalf("intent rollback = %+v", res)
				}
				// Subsequent normal run succeeds cleanly.
				res = RemoveSeat(f.remove)
			}
			if res.ExitCode != 0 || res.Outcome != "removed" {
				t.Fatalf("recovery after %s = %+v", stage, res)
			}
			if _, hasJ, err := loadOptionalJournal(f.remove.Root); err != nil || hasJ {
				t.Fatalf("journal not cleared after %s: has=%v err=%v", stage, hasJ, err)
			}
			if b := f.base.binding(t); !slices.Equal(boundHandlesSorted(b), []string{"lead"}) {
				t.Fatalf("binding after %s = %+v", stage, b)
			}
			if !strings.EqualFold(f.priorConv.Handle, "coder") {
				t.Fatal("unexpected prior conv handle")
			}
		})
	}
}

// Regression test from Slice 3b prepub review: enforce foreground idle check at
// the last practical point before input dispatch on both new-split and retained
// paths, preserving the mutated journal without sending keys to a busy pane.
// A busy pane after the durable replacement writes must return
// seat_replace_indeterminate on both Ghostty write paths.
func TestGhosttyReplaceSeatRefusesDispatchWhenPaneBecomesBusy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paneAbsent bool
		stage      string
	}{
		{name: "new_split", paneAbsent: true, stage: "seat_ghostty_ticket_staged"},
		{name: "retained", paneAbsent: false, stage: "seat_ghostty_dispatched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", tc.paneAbsent)
			beforeOps := len(f.base.fake.ops())
			req := f.replace
			req.CrashHook = func(stage string) error {
				if stage == tc.stage {
					f.base.useIdleShell(t, ghosttyBusyShellRows)
				}
				return nil
			}
			res := ReplaceSeat(req)
			if res.ExitCode != 6 || res.Reason != "seat_replace_indeterminate" {
				t.Fatalf("busy at %s = %+v", tc.stage, res)
			}
			for _, op := range f.base.fake.ops()[beforeOps:] {
				switch op[0] {
				case "send-control-c", "input-text", "send-key-enter":
					t.Fatalf("busy pane received terminal input %v", op)
				}
			}
			if j, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseMutated {
				t.Fatalf("partial mutated journal should be preserved: has=%v j=%+v err=%v", hasJ, j, err)
			}
		})
	}
}

// Regression test from Slice 3b prepub review: an already-dispatched split
// intent whose reply was lost must never auto-roll back as zero effect even
// when the bound window holds only surviving siblings (the new terminal may
// have been moved to another Ghostty window).
func TestGhosttyReplaceSeatDispatchedSplitIntentNeverAutoRollsBack(t *testing.T) {
	f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", true)
	origRun := f.base.backend.run
	var movedID string
	f.base.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "split" {
			out, err := origRun(ctx, args...)
			if err != nil {
				return "", err
			}
			// Simulate reply lost after split succeeded, then operator moved the
			// new terminal into a separate Ghostty window before retry.
			movedID = out
			win := &f.base.fake.windows[0]
			win.terminals = slices.DeleteFunc(win.terminals, func(id string) bool { return id == movedID })
			f.base.fake.windows = append(f.base.fake.windows, fakeGhosttyWindow{
				id:        "other-window",
				tabID:     "other-tab",
				terminals: []string{movedID},
			})
			return "", errors.New("lost split reply")
		}
		return origRun(ctx, args...)
	}

	first := ReplaceSeat(f.replace)
	if first.ExitCode != 6 || first.Reason != "seat_replace_indeterminate" || movedID == "" {
		t.Fatalf("first split = %+v movedID=%q", first, movedID)
	}
	f.base.backend.run = origRun

	retry := ReplaceSeat(f.replace)
	if retry.ExitCode != 6 || retry.Reason != "seat_replace_unfinished" {
		t.Fatalf("retry lost split = %+v", retry)
	}
	if retry.Remedy == nil || !strings.Contains(*retry.Remedy, "amq cleanup --launch-journal") {
		t.Fatalf("remedy should instruct journal inspection: %+v", retry.Remedy)
	}
	if j, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseIntent || !j.SeatOp.Dispatched {
		t.Fatalf("indeterminate intent journal must be preserved: has=%v j=%+v err=%v", hasJ, j, err)
	}
}

func TestGhosttyModelDeclarationPersistence(t *testing.T) {
	exerciseBackendModelDeclaration(t, func(t *testing.T) (SeatReplaceRequest, string) {
		f := newGhosttySeatFixture(t, []string{"lead", "coder"}, "coder", false)
		return f.replace, f.priorConv.Identity.ID
	})
}
