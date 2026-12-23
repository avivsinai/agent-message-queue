//go:build !windows

package launch

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"path/filepath"
)

type rexSeatFixture struct {
	t         *testing.T
	base      *rexRecoveryFixture
	replace   SeatReplaceRequest
	remove    SeatRemoveRequest
	removeCfg ProjectConfig
	loadErr   error
	priorConv ConversationRecord
}

func newRexSeatFixture(t *testing.T, handles []string, target string, paneAbsent bool) *rexSeatFixture {
	t.Helper()
	base := newRexRecoveryFixture(t, false, handles...)
	// Mark surviving sibling tickets with a non-ancestor holder so the test
	// runner acts as an independent caller outside all bound seats.
	for _, h := range handles {
		base.editTicket(t, h, func(ticket *ExecutionTicket) {
			if ticket.RexSeat != nil && ticket.RexSeat.Holder != nil {
				ticket.RexSeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.RexSeat.Holder
			} else if ticket.ExecutionProcess != nil {
				ticket.ExecutionProcess = stoppedExecutionProcessForTest(ticket)
			}
		})
	}
	base.exit(t, target)
	if paneAbsent {
		targetBlock := base.pane(t, target)
		tab := base.fake.launched()
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == targetBlock })
	}

	// Open session-scoped TrustStore and authorize the initial declaration's
	// SessionPlanAuthority so unchanged declarations succeed without prompting.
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
			return "wake/" + ticket.LaunchNonce, nil
		},
	}
	req.ReloadConfig = func() (ProjectConfig, error) { return req.Config, nil }

	// Pre-authorize SessionPlanAuthority for the initial config so dry-run works out of the box.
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

	// Declaration-first config for seat remove (target removed from Agents).
	removeCfg := base.request.Config
	filtered := make([]ProjectAgentConfig, 0, len(removeCfg.Agents))
	for _, a := range removeCfg.Agents {
		if a.Handle != target {
			filtered = append(filtered, a)
		}
	}
	removeCfg.Agents = filtered

	f := &rexSeatFixture{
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
	return f
}

func TestRexReplaceSeatEmbeddedCodexConfirmsSpawn(t *testing.T) {
	f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
	_, executable := testExecutable(t, CodexProvider)
	t.Setenv("PATH", filepath.Dir(executable)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.replace.Adapters = map[string]HarnessAdapter{CodexProvider: seatReplaceCodexAdapter{NewCodexAdapter(CodexProvider)}}
	for i := range f.replace.Config.Agents {
		f.replace.Config.Agents[i].Adapter = CodexProvider
		f.replace.Config.Agents[i].Command = []string{CodexProvider}
	}
	oldExecutable := readProcessExecutable
	readProcessExecutable = func(int) (string, error) { return executable, nil }
	t.Cleanup(func() { readProcessExecutable = oldExecutable })
	f.base.wrapper = func(handle, block string) {
		t.Setenv("REX_BLOCK", block)
		ticket, err := LoadExecutionTicket(f.replace.Root, handle)
		if err != nil {
			t.Fatal(err)
		}
		env := []string{}
		for k, v := range ticket.TargetEnv {
			env = append(env, k+"="+v)
		}
		env = append(env, executionTestIdentity(ticket.SessionRoot, f.replace.ProjectRoot, handle)...)
		envelope := ExecutionEnvelope{Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
			ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution}
		if _, err := PrepareExecution(f.replace.Root, handle, ticket.LaunchNonce, envelope); err != nil {
			t.Fatal(err)
		}
	}
	res := ReplaceSeat(f.replace)
	if res.ExitCode != 0 || res.Outcome != "replaced" {
		t.Fatalf("Rex embedded Codex replacement = %+v, want replaced", res)
	}
	ticket, err := LoadExecutionTicket(f.replace.Root, "coder")
	if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.RexSeat == nil || ticket.ProviderProcess == nil || !sameProcessHolder(*ticket.ProviderProcess, *ticket.RexSeat.Holder) {
		t.Fatalf("Rex embedded Codex ticket = %+v, err=%v", ticket, err)
	}
}

func TestRexReplaceSeatHappyPathRetainedAndAbsentPanes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paneAbsent bool
	}{
		{name: "retained_exited_pane", paneAbsent: false},
		{name: "globally_absent_pane", paneAbsent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", tc.paneAbsent)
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
				dryRes.Backend == nil || *dryRes.Backend != LauncherRex || !reflect.DeepEqual(dryRes.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("dry-run = %+v", dryRes)
			}
			if b := f.base.binding(t); !reflect.DeepEqual(b, origBinding) {
				t.Fatalf("dry-run mutated binding: %+v", b)
			}

			// Apply replaces coder with a fresh conversation and new Rex pane while
			// rotating Revision, preserving LaunchNonce, and leaving lead untouched.
			res := ReplaceSeat(f.replace)
			if res.ExitCode != 0 || res.Outcome != "replaced" || res.Reason != "replaced" ||
				res.Binding != "updated" || res.LayoutGeneration != origBinding.LaunchNonce ||
				res.PreviousGeneration != origBinding.EffectiveGeneration() ||
				res.Generation == origBinding.EffectiveGeneration() ||
				res.Target.Resource == "" || res.Target.Resource == res.Target.PreviousResource ||
				res.Target.ConversationDisposition != "fresh" || res.Target.Mailbox != "preserved" ||
				!reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("apply = %+v", res)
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

			// Fresh conversation was promoted for coder; lead ticket and conversation untouched.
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

func TestRexReplaceSeatKeepConversationResumesSavedID(t *testing.T) {
	f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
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

func TestRexReplaceSeatPreflightRefusalsAndStop(t *testing.T) {
	t.Run("live_seat_refused_with_and_without_stop", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		// Mark target pane live again.
		tab := f.base.fake.launched()
		block := f.base.pane(t, "coder")
		i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
		tab.Panes[i].Exit, tab.Panes[i].PID = nil, os.Getpid()

		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("live without --stop = %+v", res)
		}
		stopReq := f.replace
		stopReq.Stop = true
		if res := ReplaceSeat(stopReq); res.ExitCode != 6 || res.Reason != "stop_preconditions_unproven" {
			t.Fatalf("live with --stop = %+v", res)
		}
	})

	t.Run("moved_detached_pane_refused", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		tab := f.base.fake.launched()
		block := f.base.pane(t, "coder")
		i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
		detached := tab.Panes[i]
		tab.Panes = slices.Delete(tab.Panes, i, i+1)
		f.base.fake.sessions[0].Detached = append(f.base.fake.sessions[0].Detached, detached)

		dry := f.replace
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("detached pane = %+v, want seat_leaf_moved", res)
		}
	})

	t.Run("sole_seat_vanished_tab_refused", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"coder"}, "coder", true)
		f.base.fake.sessions[0].Windows = f.base.fake.sessions[0].Windows[:1]
		dry := f.replace
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 6 || res.Reason != "seat_terminal_absent" {
			t.Fatalf("vanished sole tab = %+v, want seat_terminal_absent", res)
		}
	})

	t.Run("stop_retires_leftover_wake_under_lease", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		applied := false
		stopReq := f.replace
		stopReq.Stop = true
		stopReq.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
			return removeStopSeatPlan{
				apply: func(targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
					if err := checkState(); err != nil {
						return "", "launch_state_changed", err
					}
					applied = true
					targets[0].WakeState = "retired"
					return "", "", nil
				},
			}, "", "", nil
		}
		res := ReplaceSeat(stopReq)
		if res.ExitCode != 0 || res.Outcome != "replaced" || !applied || res.Target.WakeState != "retired" {
			t.Fatalf("--stop replace = %+v applied=%v", res, applied)
		}
	})
}

func TestRexReplaceSeatCrashPartialAndAbandonFailed(t *testing.T) {
	t.Run("old_still_open_refuses_partial_then_settles_absent", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.fake.closeRefused = true

		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_partial" || res.Target.Resource == "" {
			t.Fatalf("old_still_open = %+v", res)
		}
		j, hasJ, err := loadOptionalJournal(f.replace.Root)
		if err != nil || !hasJ || j.SeatOp == nil || !j.SeatOp.OldStillOpen || j.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("journal = %+v has=%v err=%v", j, hasJ, err)
		}
		// Must NOT have overwritten the prior ticket with SeatNonce.
		if tk, err := LoadExecutionTicket(f.replace.Root, "coder"); err != nil || tk.LaunchNonce == j.SeatOp.SeatNonce {
			t.Fatalf("ticket must remain untouched on OldStillOpen: %+v err=%v", tk, err)
		}
		// Rerun while old pane is still open continues refusing partial.
		if res2 := ReplaceSeat(f.replace); res2.ExitCode != 6 || res2.Reason != "seat_replace_partial" {
			t.Fatalf("rerun while old open = %+v", res2)
		}
		// Operator closes both old and new panes -> rerun settles absent cleanly.
		oldBlock := f.base.pane(t, "coder")
		newBlock := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab := f.base.fake.launched()
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == oldBlock || p.ID == newBlock })

		dry := f.replace
		dry.DryRun = true
		if dryRes := ReplaceSeat(dry); dryRes.ExitCode != 0 || dryRes.Outcome != "would_settle_absent" {
			t.Fatalf("settle absent dry-run = %+v", dryRes)
		}
		settleRes := ReplaceSeat(f.replace)
		if settleRes.ExitCode != 6 || settleRes.Reason != "seat_replace_settled_absent" || settleRes.Binding != "updated" {
			t.Fatalf("settle absent apply = %+v", settleRes)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || hasJ {
			t.Fatalf("journal not cleared after settle absent: has=%v err=%v", hasJ, err)
		}
		if _, count := findBoundResource(f.base.binding(t), "coder"); count != 0 {
			t.Fatalf("coder still bound after settle absent: %+v", f.base.binding(t))
		}
	})

	t.Run("crash_after_mutated_before_ticket_never_writes_late_ticket", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		// Crash occurs before SeatNonce ticket is written, so the new pane's
		// wrapper never sees a pending SeatNonce ticket.
		f.base.wrapper = func(_, _ string) {}
		crashReq := f.replace
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash before writing ticket")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("setup crash = %+v", res)
		}
		// Rerun while new pane is live MUST refuse seat_replace_partial and NEVER write late ticket.
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_partial" {
			t.Fatalf("live new pane without ticket = %+v", res)
		}
		j, _, err := loadOptionalJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		if tk, err := LoadExecutionTicket(f.replace.Root, "coder"); err != nil || tk.LaunchNonce == j.SeatOp.SeatNonce {
			t.Fatalf("late ticket must not be written: %+v err=%v", tk, err)
		}
		// After operator closes new pane, --abandon-failed settles cleanly with exit 0.
		newBlock := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab := f.base.fake.launched()
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == newBlock })

		failProviderExecForTest(t, f.replace.Root, "coder", j.SeatOp.SeatNonce)

		ab := f.replace
		ab.AbandonFailed = true
		if res := ReplaceSeat(ab); res.ExitCode != 0 || res.Outcome != "abandoned_failed" || res.Binding != "updated" {
			t.Fatalf("abandon-failed = %+v", res)
		}
		if conv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
			t.Fatalf("prior conversation not preserved: %+v err=%v", conv, err)
		}
	})

	t.Run("crash_after_intent_rolls_back_and_binding_published_finishes", func(t *testing.T) {
		// Intent before dispatch -> clean rollback.
		f1 := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		crash1 := f1.replace
		crash1.CrashHook = func(stage string) error {
			if stage == "seat_rex_intent_written" {
				return errors.New("crash at intent")
			}
			return nil
		}
		if res := ReplaceSeat(crash1); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("intent crash = %+v", res)
		}
		dry1 := f1.replace
		dry1.DryRun = true
		if res := ReplaceSeat(dry1); res.ExitCode != 0 || res.Outcome != "would_rollback_clean" {
			t.Fatalf("intent dry-run = %+v", res)
		}
		if res := ReplaceSeat(f1.replace); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("intent rollback = %+v", res)
		}
		if _, hasJ, _ := loadOptionalJournal(f1.replace.Root); hasJ {
			t.Fatal("intent journal not cleared")
		}

		// Published binding before ClearJournal -> finishes idempotently.
		f2 := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		crash2 := f2.replace
		crash2.CrashHook = func(stage string) error {
			if stage == "seat_rex_binding_published" {
				return errors.New("crash after publish")
			}
			return nil
		}
		if res := ReplaceSeat(crash2); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("publish crash = %+v", res)
		}
		// Simulate independent caller outside the newly spawned replacement seat.
		f2.base.editTicket(t, "coder", func(ticket *ExecutionTicket) {
			if ticket.RexSeat != nil && ticket.RexSeat.Holder != nil {
				ticket.RexSeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.RexSeat.Holder
			}
		})
		dry2 := f2.replace
		dry2.DryRun = true
		if res := ReplaceSeat(dry2); res.ExitCode != 0 || res.Outcome != "would_finish_published" {
			t.Fatalf("publish dry-run = %+v", res)
		}
		if res := ReplaceSeat(f2.replace); res.ExitCode != 0 || res.Outcome != "replaced" {
			t.Fatalf("publish finish = %+v", res)
		}
	})

	t.Run("abandon_failed_closes_dead_unprogressed_pane_and_unlinks_sole_seat", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"coder"}, "coder", false)
		// Wrapper never acknowledges; replacement pane exits dead right away.
		f.base.wrapper = func(_, block string) {
			tab := f.base.fake.launched()
			i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
			if i >= 0 {
				code := 1
				tab.Panes[i].Exit, tab.Panes[i].PID = &code, 0
			}
		}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
			t.Fatalf("unconfirmed exit = %+v", res)
		}
		ab := f.replace
		ab.AbandonFailed = true
		dry := ab
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != "would_abandon_failed" {
			t.Fatalf("abandon dry-run = %+v", res)
		}
		if res := ReplaceSeat(ab); res.ExitCode != 0 || res.Outcome != "abandoned_failed" || res.Binding != "absent" {
			t.Fatalf("abandon sole-seat apply = %+v", res)
		}
		if _, hasB, err := loadOptionalBinding(f.replace.Root); err != nil || hasB {
			t.Fatalf("sole-seat binding should be unlinked: has=%v err=%v", hasB, err)
		}
		if conv, err := LoadConversation(f.replace.Root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
			t.Fatalf("prior conversation not restored: %+v err=%v", conv, err)
		}
	})
}

// Regression (review of #2651): the settlement of a failed replace lost track
// of the replacement pane in a tab that the layout shares with the user.
func TestRexAbandonFailedSettlesBesideTheLaunchingPane(t *testing.T) {
	f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
	tab := f.base.fake.launched()
	launcher := fakeRexPane{ID: f.base.fake.nextID("block"), Label: "shell", Creator: rexTerminalCreator, PID: os.Getpid()}
	tab.Panes = append(tab.Panes, launcher)
	binding := f.base.binding(t)
	binding.Placement.Effective = Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: launcher.ID}
	lease, err := AcquireLease(f.replace.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(WriteBinding(f.replace.Root, lease, binding), lease.Release()); err != nil {
		t.Fatal(err)
	}
	f.base.wrapper = func(_, block string) {
		i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
		code := 1
		tab.Panes[i].Exit, tab.Panes[i].PID = &code, 0
	}
	if res := ReplaceSeat(f.replace); res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("failed replace = %+v", res)
	}
	abandon := f.replace
	abandon.AbandonFailed = true
	if res := ReplaceSeat(abandon); res.ExitCode != 0 || res.Outcome != "abandoned_failed" {
		t.Fatalf("abandon = %+v", res)
	}
	if !tab.holds([]string{f.base.pane(t, "lead"), launcher.ID}, false) {
		t.Fatalf("tab after abandon = %+v", tab.Panes)
	}
}

// Regression: t-rex-local-fail; success fixtures have a generous budget,
// while the acknowledgement-timeout path remains bounded and observable.
func TestRexReplaceSeatReportsAcknowledgementTimeout(t *testing.T) {
	f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
	f.base.wrapper = func(string, string) {} // The replacement never acknowledges.
	polls := 0
	f.base.backend.sleep = func(context.Context, time.Duration) error {
		polls++
		if polls > 1 {
			t.Fatal("acknowledgement timeout did not stop polling")
		}
		return context.DeadlineExceeded
	}
	if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_unconfirmed" {
		t.Fatalf("unacknowledged replacement = %+v", res)
	}
}

func TestRexRemoveSeatHappyPathPreflightAndRecovery(t *testing.T) {
	t.Run("happy_path_retained_and_absent", func(t *testing.T) {
		for _, paneAbsent := range []bool{false, true} {
			name := "retained"
			if paneAbsent {
				name = "absent"
			}
			t.Run(name, func(t *testing.T) {
				f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", paneAbsent)
				origBinding := f.base.binding(t)
				evDir := filepath.Join(f.remove.Root.Base(), "meta", "launch", "evidence")
				if err := os.MkdirAll(evDir, 0o700); err != nil {
					t.Fatal(err)
				}
				evFile := filepath.Join(evDir, "keep-rex.json")
				if err := os.WriteFile(evFile, []byte(`{"keep":true}`), 0o600); err != nil {
					t.Fatal(err)
				}

				dry := f.remove
				dry.DryRun = true
				if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != "would_remove" || res.Target.Ticket != "would_remove" {
					t.Fatalf("dry-run = %+v", res)
				}

				res := RemoveSeat(f.remove)
				if res.ExitCode != 0 || res.Outcome != "removed" || res.Binding != "updated" ||
					res.LayoutGeneration != origBinding.LaunchNonce || res.Generation == origBinding.EffectiveGeneration() ||
					res.Target.Ticket != "removed" || res.Target.Conversation != "preserved" ||
					res.Target.Mailbox != "preserved" || !reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
					t.Fatalf("remove = %+v", res)
				}
				if _, count := findBoundResource(f.base.binding(t), "coder"); count != 0 {
					t.Fatalf("coder still bound: %+v", f.base.binding(t))
				}
				if _, hasT, _ := loadOptionalExecutionTicket(f.remove.Root, "coder"); hasT {
					t.Fatal("coder ticket not retired")
				}
				if conv, err := LoadConversation(f.remove.Root, "coder"); err != nil || !reflect.DeepEqual(conv, f.priorConv) {
					t.Fatalf("conversation not preserved: %+v err=%v", conv, err)
				}
				if _, err := os.Stat(evFile); err != nil {
					t.Fatalf("evidence file removed: %v", err)
				}
			})
		}
	})

	t.Run("preflight_refusals", func(t *testing.T) {
		// Still declared.
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.removeCfg = f.base.request.Config
		if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("still declared = %+v", res)
		}

		// Last bound seat.
		fSole := newRexSeatFixture(t, []string{"coder"}, "coder", false)
		if res := RemoveSeat(fSole.remove); res.ExitCode != 6 || res.Reason != "last_bound_seat" {
			t.Fatalf("last bound seat = %+v", res)
		}

		// Moved detached pane.
		fMoved := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		tab := fMoved.base.fake.launched()
		block := fMoved.base.pane(t, "coder")
		i := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == block })
		detached := tab.Panes[i]
		tab.Panes = slices.Delete(tab.Panes, i, i+1)
		fMoved.base.fake.sessions[0].Detached = append(fMoved.base.fake.sessions[0].Detached, detached)
		if res := RemoveSeat(fMoved.remove); res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("moved pane = %+v", res)
		}

		// Live pane refused with and without --stop.
		fLive := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		tabLive := fLive.base.fake.launched()
		blockLive := fLive.base.pane(t, "coder")
		idx := slices.IndexFunc(tabLive.Panes, func(p fakeRexPane) bool { return p.ID == blockLive })
		tabLive.Panes[idx].Exit, tabLive.Panes[idx].PID = nil, os.Getpid()
		if res := RemoveSeat(fLive.remove); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("live remove = %+v", res)
		}
		stopReq := fLive.remove
		stopReq.Stop = true
		if res := RemoveSeat(stopReq); res.ExitCode != 6 || res.Reason != "stop_preconditions_unproven" {
			t.Fatalf("live remove --stop = %+v", res)
		}
	})

	t.Run("crash_recovery_matrix_and_prepublish_rechecks", func(t *testing.T) {
		for _, tc := range []struct {
			stage       string
			wantDry     string
			wantOutcome string
			wantExit    int
		}{
			{stage: "seat_remove_intent_written", wantDry: "would_rollback_clean", wantOutcome: "action_required", wantExit: 6},
			{stage: "seat_remove_pane_closed", wantDry: "would_finish_remove", wantOutcome: "removed", wantExit: 0},
			{stage: "seat_remove_mutated", wantDry: "would_finish_remove", wantOutcome: "removed", wantExit: 0},
			{stage: "seat_remove_binding_published", wantDry: "would_finish_published", wantOutcome: "removed", wantExit: 0},
		} {
			t.Run(tc.stage, func(t *testing.T) {
				f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
				crashReq := f.remove
				crashReq.CrashHook = func(stage string) error {
					if stage == tc.stage {
						return errors.New("crash at " + stage)
					}
					return nil
				}
				if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
					t.Fatalf("setup crash = %+v", res)
				}
				if tc.stage == "seat_remove_mutated" {
					// Verify pre-publication redeclaration & active wake rechecks refuse and preserve journal.
					f.removeCfg = f.base.request.Config
					if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
						t.Fatalf("redeclared recovery = %+v", res)
					}
					f.removeCfg = f.base.request.Config
					f.removeCfg.Agents = f.base.request.Config.Agents[:1]
					f.remove.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
						return "wake_active_or_unverified", errors.New("wake active")
					}
					if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
						t.Fatalf("active wake recovery = %+v", res)
					}
					f.remove.CheckTargetVacant = nil
				}

				dry := f.remove
				dry.DryRun = true
				if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != tc.wantDry {
					t.Fatalf("dry-run = %+v want %s", res, tc.wantDry)
				}
				res := RemoveSeat(f.remove)
				if res.ExitCode != tc.wantExit || res.Outcome != tc.wantOutcome {
					t.Fatalf("apply = %+v want exit=%d outcome=%s", res, tc.wantExit, tc.wantOutcome)
				}
				if _, hasJ, _ := loadOptionalJournal(f.remove.Root); hasJ {
					t.Fatal("journal not cleared after recovery")
				}
			})
		}
	})

	t.Run("old_still_open_journal_validation", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		seatNonce, _ := generateNonce()
		targetRev, _ := generateNonce()
		j, err := newPathBSeatOpJournal(f.replace, f.base.binding(t), nil, nil, seatNonce, targetRev, f.base.pane(t, "coder"), "sha256:"+strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		j.SeatOp.OldStillOpen = true
		if err := j.Validate(); err == nil {
			t.Fatal("OldStillOpen on intent phase unexpectedly validated")
		}
		j.Backend = LauncherTMux
		j.SeatOp.Baseline.Backend = LauncherTMux
		j.SeatOp.Phase = SeatOpPhaseMutated
		j.SeatOp.NewResource = "tmux:v1:pane:%99"
		cand := j.SeatOp.Baseline
		cand.Revision = targetRev
		cand.Resources.Resources[1].OpaqueID = j.SeatOp.NewResource
		j.SeatOp.CandidateBinding = &cand
		if err := j.Validate(); err == nil {
			t.Fatal("OldStillOpen on non-Rex backend unexpectedly validated")
		}
		_ = time.Second
	})
}

// Regression (codex-lead review of c55493c7, findings 1–3): absent-target
// settlement must enforce wake/vacancy checks (at admission and on resume),
// revalidate surviving siblings before durable artifact writes, and normal Rex
// remove must recheck declaration-first after pane close before commit.
func TestRexSettlementVacancySiblingsAndRemovePostCloseRecheck(t *testing.T) {
	t.Run("absent_target_abandon_failed_refuses_active_wake_and_honors_stop", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.wrapper = func(_, _ string) {}
		crashReq := f.replace
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		tab := f.base.fake.launched()
		target := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == target })

		ab := f.replace
		ab.AbandonFailed = true
		ab.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
			return "wake_active_or_unverified", errors.New("target wake active")
		}
		if res := ReplaceSeat(ab); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" || res.Binding == "updated" {
			t.Fatalf("active wake abandon = %+v, want wake_active_or_unverified", res)
		}

		// With --stop, wake is retired under lease and absent settlement completes.
		stopApplied := false
		abStop := f.replace
		abStop.AbandonFailed = true
		abStop.Stop = true
		abStop.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
			return removeStopSeatPlan{
				apply: func(targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
					if err := checkState(); err != nil {
						return "", "launch_state_changed", err
					}
					stopApplied = true
					targets[0].WakeState = "retired"
					return "", "", nil
				},
			}, "", "", nil
		}
		if res := ReplaceSeat(abStop); res.ExitCode != 0 || res.Outcome != "abandoned_failed" || !stopApplied {
			t.Fatalf("--stop abandon = %+v stopApplied=%v", res, stopApplied)
		}
	})

	t.Run("settling_absent_refuses_when_surviving_sibling_lost_after_journal", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.base.wrapper = func(_, _ string) {}
		crashReq := f.replace
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}
		j, err := LoadJournal(f.replace.Root)
		if err != nil {
			t.Fatal(err)
		}
		tab := f.base.fake.launched()
		target := "block:" + strings.TrimPrefix(j.SeatOp.NewResource, rexBlockPrefix)
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == target })

		ab := f.replace
		ab.AbandonFailed = true
		ab.CrashHook = func(stage string) error {
			if stage == "seat_rex_settling_written" {
				tab.Panes = nil
			}
			return nil
		}
		if res := ReplaceSeat(ab); res.ExitCode != 6 || res.Reason != "layout_changed" || res.Binding == "updated" {
			t.Fatalf("lost sibling settlement = %+v, want layout_changed exit 6", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.replace.Root); err != nil || !hasJ {
			t.Fatalf("settlement journal must be preserved on layout_changed: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("remove_rechecks_declaration_after_pane_closed_before_commit", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.remove
		req.CrashHook = func(stage string) error {
			if stage == "seat_remove_pane_closed" {
				f.removeCfg = f.base.request.Config
			}
			return nil
		}
		if res := RemoveSeat(req); res.ExitCode != 6 || res.Reason != "seat_still_declared" || res.Binding == "updated" {
			t.Fatalf("post-close redeclaration = %+v, want seat_still_declared exit 6", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.remove.Root); err != nil || !hasJ {
			t.Fatalf("mutated remove journal must be preserved for retry: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("remove_stop_refuses_new_wake_after_close_and_preserves_journal", func(t *testing.T) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.remove
		req.Stop = true
		active := false
		check := func() (string, error) {
			if active {
				return "wake_changed", errors.New("a different wake appeared after the pane closed")
			}
			return "", nil
		}
		req.CrashHook = func(stage string) error {
			if stage == "seat_remove_pane_closed" {
				active = true
			}
			return nil
		}
		req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
			if reason, err := check(); err != nil {
				return nil, "coder", reason, err
			}
			return removeStopSeatPlan{apply: func(_ []LayoutCloseTarget, verify func() error) (string, string, error) {
				if err := verify(); err != nil {
					return "coder", "launch_state_changed", err
				}
				reason, err := check()
				return "coder", reason, err
			}}, "", "", nil
		}
		req.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) { return check() }
		req.CheckSeatRuntime = func(_ ExecutionTicket, _ SeatRuntimeState) (string, error) { return check() }

		got := RemoveSeat(req)
		_, hasTicket, err := loadOptionalExecutionTicket(req.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		_, hasJournal, err := loadOptionalJournal(req.Root)
		if err != nil {
			t.Fatal(err)
		}
		if got.ExitCode != 6 || got.Binding == "updated" || !hasTicket || !hasJournal {
			t.Fatalf("post-close --stop new wake = %+v ticket=%v journal=%v, want refusal with ticket+journal preserved", got, hasTicket, hasJournal)
		}
	})
}

func TestRexModelDeclarationPersistence(t *testing.T) {
	exerciseBackendModelDeclaration(t, func(t *testing.T) (SeatReplaceRequest, string) {
		f := newRexSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		return f.replace, f.priorConv.Identity.ID
	})
}
