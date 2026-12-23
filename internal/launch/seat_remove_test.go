//go:build !windows

package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type removeStopSeatPlan struct {
	apply func(targets []LayoutCloseTarget, checkState func() error) (string, string, error)
}

func (p removeStopSeatPlan) Apply(_ context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
	return p.apply(targets, checkState)
}

type removeSeatFixture struct {
	t           *testing.T
	req         SeatRemoveRequest
	backend     *TmuxBackend
	holder      HolderIdentity
	binding     BindingRecord
	panes       map[string]*tmuxSeatView
	closedPanes []string
	cfg         ProjectConfig
	loadErr     error
	priorConv   ConversationRecord
}

func newRemoveSeatFixture(t *testing.T, handles []string, target string, paneAbsent bool) *removeSeatFixture {
	t.Helper()
	base := newSeatReplaceFixture(t, handles, target)

	// Declaration-first default: remove target from declared ProjectConfig.
	cfg := base.req.Config
	filtered := make([]ProjectAgentConfig, 0, len(cfg.Agents))
	for _, a := range cfg.Agents {
		if a.Handle != target {
			filtered = append(filtered, a)
		}
	}
	cfg.Agents = filtered

	panes := make(map[string]*tmuxSeatView, len(base.panes))
	for k, v := range base.panes {
		if paneAbsent && v.handle == target {
			continue
		}
		cp := *v
		panes[k] = &cp
	}

	priorConv, err := LoadConversation(base.req.Root, target)
	if err != nil {
		t.Fatal(err)
	}

	f := &removeSeatFixture{
		t:         t,
		backend:   base.backend,
		holder:    base.holder,
		binding:   base.binding,
		panes:     panes,
		cfg:       cfg,
		priorConv: priorConv,
	}
	f.backend.run = f.runTmux
	f.req = SeatRemoveRequest{
		Context:      context.Background(),
		ProjectRoot:  base.req.ProjectRoot,
		Session:      base.req.Session,
		Handle:       target,
		Root:         base.req.Root,
		LoadConfig:   func() (ProjectConfig, error) { return f.cfg, f.loadErr },
		Backends:     base.req.Backends,
		HostIdentity: base.req.HostIdentity,
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			return "", nil
		},
	}
	return f
}

func (f *removeSeatFixture) runTmux(_ context.Context, args ...string) (string, error) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "has-session":
			return "", nil
		case "list-sessions":
			format := args[len(args)-1]
			if format == "#{pid}" {
				return strconv.Itoa(f.holder.PID) + "\n", nil
			}
			return "$1|trial\n", nil
		case "show-environment":
			return tmuxNonceEnvironment + "=" + f.binding.LaunchNonce + "\n", nil
		case "display-message":
			format := args[len(args)-1]
			if format == "#{pid}" {
				return strconv.Itoa(f.holder.PID) + "\n", nil
			}
			pane := argValue(args, "-t")
			v, ok := f.panes[pane]
			if !ok {
				return "", errors.New("can't find pane: " + pane)
			}
			dead := "0"
			if v.dead {
				dead = "1"
			}
			if format == "#{window_id}" {
				return v.window + "\n", nil
			}
			if format == tmuxFormat("@amq_pane_agent", "@amq_launch_nonce") {
				return strings.Join([]string{v.handle, v.layout}, tmuxFieldSeparator) + "\n", nil
			}
			if strings.Contains(format, tmuxSeatGenerationOption) {
				return strings.Join([]string{
					v.session, v.window, v.pane, v.handle, v.layout, v.generation,
					strconv.Itoa(v.serverPID), strconv.Itoa(v.panePID), dead, v.deadTime, v.epoch,
				}, tmuxFieldSeparator) + "\n", nil
			}
			return strings.Join([]string{v.pane, v.handle, v.layout, strconv.Itoa(v.serverPID)}, tmuxFieldSeparator) + "\n", nil
		case "list-panes":
			var lines []string
			if args[len(args)-1] == tmuxFormat("session_id", "session_name", "pane_id", "@amq_pane_agent") {
				sessionID, name, err := parseTmuxSessionResource(f.binding)
				if err != nil {
					return "", err
				}
				for _, v := range f.panes {
					lines = append(lines, strings.Join([]string{sessionID, name, v.pane, v.handle}, tmuxFieldSeparator))
				}
			} else {
				for _, v := range f.panes {
					lines = append(lines, strings.Join([]string{strconv.Itoa(v.serverPID), v.epoch, v.pane}, tmuxFieldSeparator))
				}
			}
			return strings.Join(lines, "\n") + "\n", nil
		case "if-shell":
			pane := argValue(args, "-t")
			branch := args[len(args)-2]
			if strings.Contains(branch, "kill-pane") {
				v, ok := f.panes[pane]
				if !ok || !v.dead {
					return "refused\n", nil
				}
				delete(f.panes, pane)
				f.closedPanes = append(f.closedPanes, pane)
				return "closed\n", nil
			}
		}
	}
	return "", errors.New("unexpected tmux command: " + strings.Join(args, " "))
}

func TestRemoveSeatHappyPathRetainedDeadAndAbsentPanes(t *testing.T) {
	for _, tc := range []struct {
		name           string
		paneAbsent     bool
		dropTicket     bool
		wantClosedPane int
		wantDryTicket  string
		wantTicket     string
	}{
		{name: "retained dead pane", paneAbsent: false, wantClosedPane: 1, wantDryTicket: "would_remove", wantTicket: "removed"},
		{name: "globally absent pane", paneAbsent: true, wantClosedPane: 0, wantDryTicket: "would_remove", wantTicket: "removed"},
		{name: "no prior ticket", paneAbsent: true, dropTicket: true, wantClosedPane: 0, wantDryTicket: "absent", wantTicket: "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", tc.paneAbsent)
			if tc.dropTicket {
				if err := os.Remove(ExecutionTicketPath(f.req.Root.Base(), "coder")); err != nil {
					t.Fatal(err)
				}
			}
			leadTicketBefore, err := LoadExecutionTicket(f.req.Root, "lead")
			if err != nil {
				t.Fatal(err)
			}
			// Create an evidence blob to verify RetireRemovedSeatTicket preserves evidence/.
			evDir := filepath.Join(f.req.Root.Base(), "meta", "launch", "evidence")
			if err := os.MkdirAll(evDir, 0o700); err != nil {
				t.Fatal(err)
			}
			evFile := filepath.Join(evDir, "keep-me.json")
			if err := os.WriteFile(evFile, []byte(`{"keep":true}`), 0o600); err != nil {
				t.Fatal(err)
			}

			// Dry-run is strictly read-only.
			dry := f.req
			dry.DryRun = true
			dryRes := RemoveSeat(dry)
			if dryRes.ExitCode != 0 || dryRes.Outcome != "would_remove" || dryRes.Binding != "retained" ||
				dryRes.Target.Ticket != tc.wantDryTicket || dryRes.Target.Conversation != "preserved" ||
				dryRes.Target.Mailbox != "preserved" || len(f.closedPanes) != 0 {
				t.Fatalf("dry-run = %+v, closed=%v", dryRes, f.closedPanes)
			}

			// Apply removes target seat, rotates Revision, keeps LaunchNonce & sibling intact.
			res := RemoveSeat(f.req)
			if res.ExitCode != 0 || res.Outcome != "removed" || res.Reason != "removed" ||
				res.Binding != "updated" || res.LayoutGeneration != f.binding.LaunchNonce ||
				res.PreviousGeneration != f.binding.EffectiveGeneration() || res.Generation == f.binding.EffectiveGeneration() ||
				res.Target.Ticket != tc.wantTicket || res.Target.Conversation != "preserved" ||
				res.Target.Mailbox != "preserved" || !reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
				t.Fatalf("apply = %+v", res)
			}
			if len(f.closedPanes) != tc.wantClosedPane {
				t.Fatalf("closedPanes = %v, want %d", f.closedPanes, tc.wantClosedPane)
			}

			// Binding omits coder, keeps lead, keeps LaunchNonce, rotates Revision.
			updated, err := LoadBinding(f.req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if updated.LaunchNonce != f.binding.LaunchNonce || updated.Revision != res.Generation {
				t.Fatalf("updated binding generations = %+v", updated)
			}
			if _, count := findBoundResource(updated, "coder"); count != 0 {
				t.Fatalf("coder still present in updated binding: %+v", updated.Resources)
			}
			if _, count := findBoundResource(updated, "lead"); count != 1 {
				t.Fatalf("lead missing from updated binding: %+v", updated.Resources)
			}

			// Target ticket removed; conversation, evidence, mailbox, and sibling ticket preserved.
			if _, err := LoadExecutionTicket(f.req.Root, "coder"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("coder ticket still exists: %v", err)
			}
			gotConv, err := LoadConversation(f.req.Root, "coder")
			if err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
				t.Fatalf("coder conversation changed = %+v err=%v", gotConv, err)
			}
			if _, err := os.Stat(evFile); err != nil {
				t.Fatalf("evidence file removed: %v", err)
			}
			leadTicketAfter, err := LoadExecutionTicket(f.req.Root, "lead")
			if err != nil || !reflect.DeepEqual(leadTicketAfter, leadTicketBefore) {
				t.Fatalf("sibling lead ticket changed = %+v err=%v", leadTicketAfter, err)
			}
			if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || hasJ {
				t.Fatalf("journal remained after remove: has=%v err=%v", hasJ, err)
			}
		})
	}
}

// koow: the common remove guard must include execution_process for non-tmux seats.
func TestRemoveTicketHoldersChecksGhosttyExecutionProcess(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	stale := HolderIdentity{PID: 2147483647, ProcessStart: "dead-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	live := HolderIdentity{PID: 2147483645, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket := ExecutionTicket{GhosttySeat: &ghosttyExecution{Holder: &stale}, ProviderProcess: &stale, ExecutionProcess: &live}
	var result SeatReplaceResult
	if verifyRemoveTicketHoldersStale(&ticket, "coder", false, &result) || result.ExitCode != 6 || result.Reason != "seat_live_or_unverified" || result.Target.StopState != "still_running" {
		t.Fatalf("live Ghostty execution process = %+v", result)
	}
	ticket.ExecutionProcess = &stale
	result = SeatReplaceResult{}
	if !verifyRemoveTicketHoldersStale(&ticket, "coder", false, &result) {
		t.Fatalf("stale Ghostty execution process refused removal = %+v", result)
	}
}

// koow: a launch without recover_exited_seats records only execution_process;
// removing its absent pane must not discard that live seat's ticket.
func TestRemoveSeatChecksExecutionProcessAfterPaneExits(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	live := HolderIdentity{PID: 2147483645, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.ExecutionProcess, ticket.TmuxPane = &live, nil
	lease, err := AcquireLease(f.req.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if got := RemoveSeat(f.req); got.ExitCode != 6 || got.Reason != "seat_live_or_unverified" || got.Target.StopState != "still_running" {
		t.Fatalf("remove of live execution process = %+v", got)
	}
	if _, err := LoadExecutionTicket(f.req.Root, "coder"); err != nil {
		t.Fatalf("live seat ticket was removed: %v", err)
	}

	dead := HolderIdentity{PID: 2147483647, ProcessStart: "dead-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.ExecutionProcess = &dead
	lease, err = AcquireLease(f.req.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if got := RemoveSeat(f.req); got.ExitCode != 0 || got.Outcome != "removed" {
		t.Fatalf("remove after execution process exited = %+v", got)
	}
}

func TestRemoveSeatPreflightRefusals(t *testing.T) {
	t.Run("seat_still_declared", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		// Re-add coder to declaration.
		f.cfg.Agents = append(f.cfg.Agents, ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}})
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_still_declared" || len(f.closedPanes) != 0 {
			t.Fatalf("still declared = %+v, closed=%v", res, f.closedPanes)
		}
	})

	t.Run("declaration_unverified", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.loadErr = errors.New("missing .amq/launch.json")
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "declaration_unverified" {
			t.Fatalf("missing declaration = %+v", res)
		}
	})

	t.Run("last_bound_seat", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"coder"}, "coder", false)
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "last_bound_seat" || len(f.closedPanes) != 0 {
			t.Fatalf("last bound seat = %+v", res)
		}
		if _, err := LoadBinding(f.req.Root); err != nil {
			t.Fatalf("binding removed for last seat: %v", err)
		}
	})

	t.Run("live_seat_refused_with_and_without_stop", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.panes["%11"].dead = false
		f.panes["%11"].panePID = f.panes["%10"].panePID
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" || len(f.closedPanes) != 0 {
			t.Fatalf("live without stop = %+v", res)
		}
		stopReq := f.req
		stopReq.Stop = true
		stopRes := RemoveSeat(stopReq)
		if stopRes.ExitCode != 6 || stopRes.Reason != "stop_preconditions_unproven" || len(f.closedPanes) != 0 {
			t.Fatalf("live with stop = %+v", stopRes)
		}
	})

	t.Run("seat_leaf_moved", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		f.panes["%11"].session = "$2"
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_leaf_moved" || len(f.closedPanes) != 0 {
			t.Fatalf("moved leaf = %+v", res)
		}
	})

	t.Run("codex_pre_spawn_acquisition_in_progress", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		ticket, err := LoadExecutionTicket(f.req.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		ticket.Provider = CodexProvider
		ticket.ProviderVersion = CodexDaemonMinimumVersion
		ticket.Mode = AdapterModeCapture
		ticket.PreSpawnAcquire = true
		ticket.State = ExecutionIdentityRequested
		ticket.ConversationID = ""
		ticket.EvidenceRefs = nil
		ticket.Reason = "acquiring"
		ticket.TargetArgv = []string{
			ticket.ProviderExecutable, "--remote", "unix:///tmp/codex.sock",
			"-c", CodexNoUpdatePromptOverride, "resume", "-C", ticket.Cwd, preSpawnConversationPlaceholder,
		}
		ticket.DynamicArgv = []DynamicArg{{Index: len(ticket.TargetArgv) - 1, Kind: DynamicArgConversationID}}
		lease, err := AcquireLease(f.req.Root, ticket.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.LockHandles("coder"); err != nil {
			t.Fatal(err)
		}
		if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "ticket_acquisition_in_progress" {
			t.Fatalf("codex acquisition in progress = %+v", res)
		}
	})

	t.Run("generation_mismatch", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.req
		req.Generation = "019c5a10-75d8-7eef-8db7-5ee77f70e000"
		res := RemoveSeat(req)
		if res.ExitCode != 6 || res.Reason != "generation_mismatch" {
			t.Fatalf("generation mismatch = %+v", res)
		}
	})

	t.Run("seat_backend_unsupported", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		lease, err := AcquireLease(f.req.Root, f.binding.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		b := f.binding
		b.Backend = LauncherCommands
		if err := WriteBinding(f.req.Root, lease, b); err != nil {
			t.Fatal(err)
		}
		_ = lease.Release()
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_backend_unsupported" {
			t.Fatalf("unsupported backend = %+v", res)
		}
	})

	t.Run("caller_in_target_session", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		req := f.req
		req.CheckCaller = func(_ *fsq.DeliveryRoot, _ []string) (string, error) {
			return "caller_in_target_session", errors.New("caller inside seat lead")
		}
		res := RemoveSeat(req)
		if res.ExitCode != 6 || res.Reason != "caller_in_target_session" {
			t.Fatalf("caller inside session = %+v", res)
		}
	})

	t.Run("concurrent_redeclaration_under_lease", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		calls := 0
		f.req.LoadConfig = func() (ProjectConfig, error) {
			calls++
			if calls == 1 {
				return f.cfg, nil
			}
			redecl := f.cfg
			redecl.Agents = append(redecl.Agents, ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}})
			return redecl, nil
		}
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_still_declared" || len(f.closedPanes) != 0 {
			t.Fatalf("concurrent redeclaration = %+v, closed=%v", res, f.closedPanes)
		}
	})
}

func TestRemoveSeatStopRetiresLeftoverWake(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
	applied := false
	req := f.req
	req.Stop = true
	req.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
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
	res := RemoveSeat(req)
	if res.ExitCode != 0 || res.Outcome != "removed" || !applied || res.Target.WakeState != "retired" {
		t.Fatalf("stop remove = %+v applied=%v", res, applied)
	}
}

func TestRemoveSeatCrashRecoveryMatrix(t *testing.T) {
	t.Run("crash_after_intent_before_dispatch_rolls_back_cleanly", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_remove_intent_written" {
				return errors.New("crash before kill-pane")
			}
			return nil
		}
		if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}

		// Dry-run returns would_rollback_clean.
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != "would_rollback_clean" {
			t.Fatalf("intent dry-run = %+v, want would_rollback_clean", res)
		}

		// Apply clears journal without touching conversation or binding.
		res := RemoveSeat(f.req)
		if res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("intent rollback apply = %+v, want seat_op_aborted_clean", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || hasJ {
			t.Fatalf("journal not cleared: has=%v err=%v", hasJ, err)
		}
		gotConv, err := LoadConversation(f.req.Root, "coder")
		if err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("conversation altered during remove rollback: %+v err=%v", gotConv, err)
		}
		gotB, err := LoadBinding(f.req.Root)
		if err != nil || !reflect.DeepEqual(gotB, f.binding) {
			t.Fatalf("binding altered during remove rollback: %+v err=%v", gotB, err)
		}
	})

	for _, tc := range []struct {
		name           string
		crashStage     string
		wantDryOutcome string
		useNewGenCAS   bool
	}{
		{name: "crash_after_pane_closed_before_mutated", crashStage: "seat_remove_pane_closed", wantDryOutcome: "would_finish_remove"},
		{name: "crash_after_mutated_before_ticket_retire", crashStage: "seat_remove_mutated", wantDryOutcome: "would_finish_remove"},
		{name: "crash_after_ticket_retired_before_binding", crashStage: "seat_remove_ticket_retired", wantDryOutcome: "would_finish_remove"},
		{name: "crash_after_binding_published_before_clear_journal", crashStage: "seat_remove_binding_published", wantDryOutcome: "would_finish_published", useNewGenCAS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
			crashReq := f.req
			crashReq.CrashHook = func(stage string) error {
				if stage == tc.crashStage {
					return errors.New("injected crash at " + stage)
				}
				return nil
			}
			if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
				t.Fatalf("setup crash = %+v", res)
			}

			j, hasJ, err := loadOptionalJournal(f.req.Root)
			if err != nil || !hasJ || j.SeatOp == nil {
				t.Fatalf("expected journal after %s, has=%v err=%v", tc.crashStage, hasJ, err)
			}

			dry := f.req
			dry.DryRun = true
			if tc.useNewGenCAS {
				dry.Generation = j.SeatOp.TargetRevision
			}
			if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != tc.wantDryOutcome {
				t.Fatalf("recovery dry-run = %+v, want %s", res, tc.wantDryOutcome)
			}

			applyReq := f.req
			if tc.useNewGenCAS {
				applyReq.Generation = j.SeatOp.TargetRevision
			}
			res := RemoveSeat(applyReq)
			if res.ExitCode != 0 || res.Outcome != "removed" || res.Binding != "updated" || res.Generation != j.SeatOp.TargetRevision {
				t.Fatalf("recovery apply = %+v", res)
			}
			if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || hasJ {
				t.Fatalf("journal left behind: has=%v err=%v", hasJ, err)
			}
			if _, err := LoadExecutionTicket(f.req.Root, "coder"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ticket still exists after convergence: %v", err)
			}
			gotConv, err := LoadConversation(f.req.Root, "coder")
			if err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
				t.Fatalf("conversation altered: %+v err=%v", gotConv, err)
			}
		})
	}
}

func TestRetireRemovedSeatTicketExactIdentityAndDrift(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	orig, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(f.req.Root, "019c5a10-75d8-7eef-8db7-5ee77f70e777")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}

	// Drift in expected ticket refuses with ErrTicketChanged and leaves ticket intact.
	wrong := orig
	wrong.LaunchNonce = "019c5a10-75d8-7eef-8db7-5ee77f70e123"
	if _, err := RetireRemovedSeatTicket(f.req.Root, lease, "coder", &wrong); !errors.Is(err, ErrTicketChanged) {
		t.Fatalf("drift error = %v, want ErrTicketChanged", err)
	}
	if _, err := LoadExecutionTicket(f.req.Root, "coder"); err != nil {
		t.Fatalf("ticket removed despite drift: %v", err)
	}

	// Exact match removes ticket and idempotent second call returns removed=false, err=nil.
	removed, err := RetireRemovedSeatTicket(f.req.Root, lease, "coder", &orig)
	if err != nil || !removed {
		t.Fatalf("exact retire = removed=%v err=%v", removed, err)
	}
	removedAgain, err := RetireRemovedSeatTicket(f.req.Root, lease, "coder", &orig)
	if err != nil || removedAgain {
		t.Fatalf("idempotent retire = removed=%v err=%v", removedAgain, err)
	}
}

func TestSeatOpRemoveJournalValidation(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
	targetRev := "019c5a10-75d8-7eef-8db7-5ee77f70e999"
	j, err := newSeatRemoveJournal(f.req, f.binding, nil, targetRev, "tmux:v1:pane:%11")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Validate(); err != nil {
		t.Fatalf("valid remove intent journal failed validation: %v", err)
	}

	// Replace-only SeatNonce must be rejected on SeatOpRemove.
	badNonce := j
	badOp := *j.SeatOp
	badOp.SeatNonce = targetRev
	badNonce.SeatOp = &badOp
	if err := badNonce.Validate(); err == nil {
		t.Fatal("remove journal with SeatNonce unexpectedly validated")
	}

	// Mutated without CandidateBinding must fail closed.
	badMut := j
	mutOp := *j.SeatOp
	mutOp.Phase = SeatOpPhaseMutated
	badMut.Phase = JournalCreated
	badMut.SeatOp = &mutOp
	if err := badMut.Validate(); err == nil {
		t.Fatal("mutated remove journal without CandidateBinding unexpectedly validated")
	}

	// Mutated with exact CandidateBinding passes validation.
	cand := buildSeatRemoveCandidateBinding(f.binding, "coder", targetRev)
	mutOp.CandidateBinding = &cand
	badMut.SeatOp = &mutOp
	if err := badMut.Validate(); err != nil {
		t.Fatalf("valid mutated remove journal failed validation: %v", err)
	}
}

// Regression (codex-lead review of fe8ef4de, finding 3): every surviving sibling
// pane must still belong to the bound tmux session/window and server generation.
func TestRemoveSeatRefusesMovedSurvivingSibling(t *testing.T) {
	f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	f.panes["%10"].session = "$2"

	dry := f.req
	dry.DryRun = true
	if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "layout_unverified" {
		t.Fatalf("moved sibling preview = %+v, want layout_unverified exit 6", res)
	}
	if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "layout_unverified" {
		t.Fatalf("moved sibling apply = %+v, want layout_unverified exit 6", res)
	}
}

// Regression (codex-lead review of fe8ef4de, findings 1 & 2): pre-publication
// recovery from Phase: "mutated" must recheck declaration-first and target
// vacancy/wake preconditions on both preview and under the recovery lease,
// preserving the journal on refusal and honoring --stop when passed.
func TestRemoveSeatPrePublishRecoveryRechecksDeclarationAndWake(t *testing.T) {
	t.Run("redeclared_handle_refuses_and_preserves_journal", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_remove_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}

		// Re-declare coder in .amq/launch.json before resuming.
		f.cfg.Agents = append(f.cfg.Agents, ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}})
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("redeclared preview = %+v, want seat_still_declared exit 6", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("redeclared apply = %+v, want seat_still_declared exit 6", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
			t.Fatalf("journal not preserved on redeclaration refusal: has=%v err=%v", hasJ, err)
		}
		if b, err := LoadBinding(f.req.Root); err != nil || !reflect.DeepEqual(b, f.binding) {
			t.Fatalf("binding changed on redeclaration refusal: %+v err=%v", b, err)
		}
	})

	t.Run("active_wake_refuses_without_stop_and_retires_with_stop", func(t *testing.T) {
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_remove_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}

		// Newly active wake blocks both preview and apply without --stop.
		f.req.CheckTargetVacant = func(_ *fsq.DeliveryRoot, handle string) (string, error) {
			return "wake_active_or_unverified", errors.New("active wake for " + handle)
		}
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
			t.Fatalf("active wake preview = %+v, want wake_active_or_unverified exit 6", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
			t.Fatalf("active wake apply = %+v, want wake_active_or_unverified exit 6", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
			t.Fatalf("journal not preserved on active wake refusal: has=%v err=%v", hasJ, err)
		}

		// With --stop, recovery retires the leftover wake under lease and completes.
		stopApplied := false
		stopReq := f.req
		stopReq.Stop = true
		stopReq.CheckTargetVacant = nil
		stopReq.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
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
		res := RemoveSeat(stopReq)
		if res.ExitCode != 0 || res.Outcome != "removed" || !stopApplied || res.Target.WakeState != "retired" {
			t.Fatalf("stop recovery = %+v stopApplied=%v", res, stopApplied)
		}
	})
}

func TestRemoveSeatCurrentWindowContainerValidation(t *testing.T) {
	setupCurrentWindow := func(t *testing.T, launcherPane string) *removeSeatFixture {
		t.Helper()
		f := newRemoveSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		binding := f.binding
		binding.Resources.Resources = binding.Resources.Resources[1:] // current_window owns agent panes only
		binding.Placement = PlacementPreview{
			Supported: true,
			Effective: Placement{
				Target:       PlacementTargetCurrentWindow,
				Layout:       PlacementLayoutColumns,
				LauncherPane: launcherPane,
			},
		}
		for _, v := range f.panes {
			v.window = "@1"
		}
		if launcherPane != "" {
			launcher := *f.panes["%10"]
			launcher.handle, launcher.layout, launcher.generation = "", "", ""
			launcher.pane, launcher.window = launcherPane, "@1"
			f.panes[launcherPane] = &launcher
		}
		lease, err := AcquireLease(f.req.Root, testLaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteBinding(f.req.Root, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		f.binding = binding
		return f
	}

	t.Run("same_launcher_window_succeeds", func(t *testing.T) {
		f := setupCurrentWindow(t, "%1")
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != "would_remove" {
			t.Fatalf("dry-run = %+v, want would_remove", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 0 || res.Outcome != "removed" {
			t.Fatalf("apply = %+v, want removed", res)
		}
	})

	t.Run("moved_sibling_refused", func(t *testing.T) {
		f := setupCurrentWindow(t, "%1")
		f.panes["%10"].window = "@2"
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("dry-run = %+v, want layout_unverified exit 6", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("apply = %+v, want layout_unverified exit 6", res)
		}
	})

	t.Run("moved_target_refused", func(t *testing.T) {
		f := setupCurrentWindow(t, "%1")
		f.panes["%11"].window = "@2"
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("dry-run = %+v, want seat_leaf_moved exit 6", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_leaf_moved" {
			t.Fatalf("apply = %+v, want seat_leaf_moved exit 6", res)
		}
	})

	t.Run("missing_launcher_window_fails_closed", func(t *testing.T) {
		f := setupCurrentWindow(t, "%1")
		delete(f.panes, "%1")
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("absent launcher pane = %+v, want layout_unverified exit 6", res)
		}

		fNoLauncher := setupCurrentWindow(t, "")
		dry2 := fNoLauncher.req
		dry2.DryRun = true
		if res := RemoveSeat(dry2); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("empty launcher pane = %+v, want layout_unverified exit 6", res)
		}
	})

	t.Run("recovery_enforces_launcher_window", func(t *testing.T) {
		f := setupCurrentWindow(t, "%1")
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_remove_mutated" {
				return errors.New("crash at mutated")
			}
			return nil
		}
		if res := RemoveSeat(crashReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("setup = %+v", res)
		}

		// Moving surviving sibling outside launcher window refuses recovery and preserves journal.
		f.panes["%10"].window = "@2"
		dry := f.req
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("recovery preview = %+v, want layout_unverified exit 6", res)
		}
		if res := RemoveSeat(f.req); res.ExitCode != 6 || res.Reason != "layout_unverified" {
			t.Fatalf("recovery apply = %+v, want layout_unverified exit 6", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
			t.Fatalf("journal not preserved: has=%v err=%v", hasJ, err)
		}
	})
}
