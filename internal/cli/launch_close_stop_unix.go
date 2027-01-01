//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remotePi "github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// Fresh tmux seats record their execing wrapper in ExecutionProcess. Recovered
// or replaced seats also have a backend anchor. The wake checks this same
// process again before it answers the read-only preflight.
func closeStopSeatHolder(ticket *launch.ExecutionTicket) *launch.HolderIdentity {
	if ticket == nil {
		return nil
	}
	if holder := ticket.SeatExecHolder(); holder != nil {
		return holder
	}
	if ticket.Provider == launch.ClaudeProvider || ticket.Provider == launch.CodexProvider && ticket.PreSpawnAcquire {
		return ticket.ExecutionProcess
	}
	return nil
}

func claudeExitRequest(item closeStopWakeItem, deadline time.Time) wakeControlExitRequest {
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: item.expectedGen, Seat: item.holder,
		Provider: item.ticket.Provider, SessionID: item.ticket.ConversationID, NotAfter: deadline,
	}
	request.StopSignal = claudeExitPrefersStopSignal(request)
	return request
}

func claudeDryRunRefusalRemedy(handle, reason string, err error) error {
	text := reason
	if err != nil && err.Error() != "" {
		text = err.Error()
	}
	if strings.HasPrefix(text, "AMQ cannot prove that the input box of ") || strings.Contains(text, "exit or restart the seat yourself") ||
		(reason == "stale_epoch" && strings.Contains(text, "the wake is older and does not support Claude exit")) {
		return errors.New(text) // this refusal already has its next step
	}
	text = strings.TrimSuffix(text, ".")
	if !strings.HasPrefix(text, "seat "+handle+": ") {
		text = strings.TrimSuffix(text, " for seat "+handle)
		text = "seat " + handle + ": " + text
	}
	return errors.New(text + ". Exit the seat yourself, then run close again.")
}

func stopExitRemedy(provider, handle string, stopSignal bool, err error) error {
	if provider == launch.CodexProvider {
		return fmt.Errorf("AMQ sent one stop signal to %s. %w. Check the terminal and quit Codex by hand if it still runs", handle, err)
	}
	if provider != launch.ClaudeProvider {
		return err
	}
	if err != nil && strings.Contains(err.Error(), "has not exited before the stop deadline") {
		if stopSignal {
			return errors.New("AMQ sent one stop signal to " + handle + " but it has not exited. Exit the seat yourself, then run close again.")
		}
		return errors.New("AMQ typed /exit into " + handle + " but it has not exited. Exit the seat yourself, then run close again.")
	}
	return claudeDryRunRefusalRemedy(handle, "", err)
}

func codexCloseRefusal(target *launch.LayoutCloseTarget, err error) (string, error) {
	target.StopPreflight = "stop_preconditions_unproven"
	target.StopState = "still_running"
	target.Outcome = "refused"
	target.ResumeCommand = ""
	target.StopDetail = fmt.Sprintf("seat %s: %s. Quit Codex by hand, then run close again.", target.Handle, strings.TrimSuffix(err.Error(), "."))
	return target.StopPreflight, errors.New(target.StopDetail)
}

// An exec record or the launch ticket alone can prove a live process.
// Both must meet the same provider and ownership rules.
func liveStopHolder(req launch.StopSeatsRequest, target *launch.LayoutCloseTarget, ticket *launch.ExecutionTicket, why string) (*launch.HolderIdentity, string, error) {
	target.StopState = "still_running"
	if ticket == nil {
		return nil, "seat_ownership_unverified", fmt.Errorf("live process for %s has no matching launch execution ticket (%s)", target.Handle, why)
	}
	if !req.CanPlanStop(ticket.Provider) {
		return nil, launch.StopLiveSeatReason(ticket.Provider), fmt.Errorf("live %s seat %s has no native conditional stop seam yet (%s); exit it gracefully, then retry", ticket.Provider, target.Handle, why)
	}
	if ticket.Provider == launch.CodexProvider && (!ticket.PreSpawnAcquire || launch.CodexDaemonSocket(*ticket) == "") {
		reason, err := codexCloseRefusal(target, errors.New("the launch did not bind a local Codex server"))
		return nil, reason, err
	}
	holder := closeStopSeatHolder(ticket)
	if holder == nil {
		return nil, "seat_ownership_unverified", fmt.Errorf("%s seat %s is live (%s), but the launch did not record it as a process that AMQ may stop; exit the seat, then retry", ticket.Provider, target.Handle, why)
	}
	return holder, "", nil
}

type closeStopWakeKind int

const (
	closeStopWakeNone closeStopWakeKind = iota
	closeStopWakeRetireInjectVia
	closeStopWakeRecoverStaleOwner
	// closeStopWakeEndsWithSeat is the terminal wake that amq launch starts for
	// the seat. It ends itself when the seat's process exits; AMQ only observes
	// that and never signals it.
	closeStopWakeEndsWithSeat
)

type closeStopWakeItem struct {
	index                int
	handle               string
	ticket               *launch.ExecutionTicket // set only for a live seat to stop
	holder               launch.HolderIdentity   // set only for a live seat to stop
	kind                 closeStopWakeKind
	expectedLockPresent  bool
	expectedGen          string
	requested            wakeTarget
	expectedOwner        wakeOwner
	expectedTargetDigest string
}

type closeStopPlan struct {
	root    string
	items   []closeStopWakeItem
	request launch.StopSeatsRequest
}

// stopPiSeat is the production bridge seam. Keeping the provider client here
// leaves internal/launch independent of internal/remote/pi.
// It asks only the bridge process pid that the preflight proved.
var stopPiSeat = func(ctx context.Context, root, handle string, pid int, deadline time.Time) (string, error) {
	result := remotePi.Shutdown(ctx, root, handle, pid, deadline)
	return result.Reason, result.Err
}

// preflightPiSeat reads the refusals that the bridge already publishes and
// proves that the bridge belongs to the seat process. It sends nothing and
// returns the proven bridge process.
func preflightPiSeat(root, handle string, holder launch.HolderIdentity) (int, string, error) {
	pid, result := remotePi.ShutdownPreflight(root, handle)
	if result.Reason != "" {
		return 0, result.Reason, result.Err
	}
	if !launch.ProcessRunsUnder(pid, holder) {
		return 0, "seat_ownership_unverified", fmt.Errorf("the live pi bridge for %s does not run under the seat process that the launch recorded", handle)
	}
	return pid, "", nil
}

func planStopCloseSeats(req launch.StopSeatsRequest) (launch.StopSeatPlan, string, string, error) {
	handles := make(map[string]int, len(req.Targets))
	tickets := make(map[string]*launch.ExecutionTicket, len(req.Targets))
	for i, t := range req.Targets {
		handles[t.Handle] = i
		ticket, err := launch.LoadExecutionTicket(req.Root, t.Handle)
		if err == nil {
			copyTicket := ticket
			tickets[t.Handle] = &copyTicket
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, t.Handle, "ticket_unverified", err
		}
	}

	// Verify no matching live or unverified exec identity process survives for any targeted seat.
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return nil, "", "runtime_unverified", err
	}
	rootID := deliveryRootIdentityToken(req.Root)
	if rootID == "" {
		return nil, "", "runtime_unverified", errors.New("session identity is unavailable")
	}
	for _, entry := range entries {
		record := entry.Record
		idx, ok := handles[record.Me]
		if !ok || !fsq.SamePersistedTreeIdentity(rootID, record.RootID) {
			continue
		}
		if launch.RunsUnderProcess(record.Holder) {
			return nil, record.Me, "caller_in_target_session", errors.New("run close from outside the targeted seat")
		}
		switch state, why := launch.InspectHolder(record.Holder); state {
		case launch.LeaseStale:
			continue
		case launch.LeaseValid:
			ticket := tickets[record.Me]
			holder, reason, err := liveStopHolder(req, &req.Targets[idx], ticket, why)
			if err != nil {
				return nil, record.Me, reason, err
			}
			if *holder != record.Holder {
				return nil, record.Me, "seat_ownership_unverified", fmt.Errorf("live %s seat %s does not match its launch execution holder", ticket.Provider, record.Me)
			}
		default:
			req.Targets[idx].StopState = "unknown"
			if launch.HolderFromOtherNamespace(record.Holder) {
				return nil, record.Me, "seat_ownership_unverified", launch.SeatExitRefusal(record.Me, record.Holder, why)
			}
			return nil, record.Me, "seat_ownership_unverified", fmt.Errorf("process state for %s could not be verified (%s)", record.Me, why)
		}
	}

	// The ticket is the launch's own record of the seat process. coop exec
	// publishes no exec identity for pi, so the records above cannot prove that
	// a pi seat exited. StopState stays as the caller set it when nothing was
	// recorded: only the terminal can then prove the exit.
	live := make(map[string]launch.HolderIdentity)
	for i := range req.Targets {
		t := &req.Targets[i]
		ticket := tickets[t.Handle]
		if ticket == nil || !req.StopLive {
			continue
		}
		switch state, why := ticket.SeatProcessState(); state {
		case launch.LeaseMissing:
		case launch.LeaseStale:
			t.StopState = "already_exited"
		case launch.LeaseValid:
			holder, reason, err := liveStopHolder(req, t, ticket, why)
			if err != nil {
				return nil, t.Handle, reason, err
			}
			if state, why := launch.InspectHolder(*holder); state != launch.LeaseValid {
				return nil, t.Handle, "seat_ownership_unverified", fmt.Errorf("live %s seat %s does not run under its launch execution holder (%s)", ticket.Provider, t.Handle, why)
			}
			switch ticket.Provider {
			case launch.PiProvider:
				t.StopSeam = launch.StopSeamPiBridge
			case launch.ClaudeProvider:
				t.StopSeam = launch.StopSeamClaudeTerminal
			case launch.CodexProvider:
				t.StopSeam = launch.StopSeamCodexSignal
			}
			live[t.Handle] = *holder
		default:
			t.StopState = "unknown"
			return nil, t.Handle, "seat_ownership_unverified", fmt.Errorf("process state for %s could not be verified (%s)", t.Handle, why)
		}
	}

	root := req.Root.Base()
	firstHandle, firstReason := "", ""
	var firstErr error
	items := make([]closeStopWakeItem, 0, len(req.Targets))
	for i := range req.Targets {
		t := &req.Targets[i]
		item, reason, err := classifyCloseStopWake(root, t.Handle, tickets[t.Handle], req.StopLive, live[t.Handle].PID != 0)
		if err != nil {
			switch reason {
			case "stop_preconditions_unproven", "stop_unsupported_provider":
				t.StopState = "still_running"
				t.WakeState = "still_active"
			case "wake_unverified":
				t.WakeState = "unknown"
			default:
				t.WakeState = "refused"
			}
			if ticket := tickets[t.Handle]; ticket != nil {
				if ticket.Provider == launch.CodexProvider && live[t.Handle].PID != 0 {
					reason, err = codexCloseRefusal(t, err)
				}
				t.StopPreflight = reason
				t.StopDetail = err.Error()
				if live[t.Handle].PID != 0 {
					t.StopState = "still_running"
					t.Outcome = "refused"
				}
			}
			if firstHandle == "" {
				firstHandle, firstReason, firstErr = t.Handle, reason, err
			}
			continue
		}
		if req.ModelOnlyReplacement && item.kind == closeStopWakeRetireInjectVia {
			t.WakeState = "still_active"
			return nil, t.Handle, "wake_retire_unsupported", fmt.Errorf("model replacement for %s requires a bridge-owned wake; retire the external inject-via wake, then retry", t.Handle)
		}
		item.index = i
		item.holder = live[t.Handle]
		if item.holder.PID != 0 {
			copyTicket := *tickets[t.Handle]
			item.ticket = &copyTicket
		}
		switch item.kind {
		case closeStopWakeNone:
			t.WakeState = "none"
		case closeStopWakeRetireInjectVia:
			if req.DryRun {
				t.WakeState = "would_retire"
			} else {
				t.WakeState = "still_active"
			}
		case closeStopWakeRecoverStaleOwner:
			if req.DryRun {
				t.WakeState = "would_recover_stale"
			} else {
				t.WakeState = "still_active"
			}
		case closeStopWakeEndsWithSeat:
			t.WakeState = "still_active"
		}
		items = append(items, item)
	}
	if !req.DryRun && firstHandle != "" {
		return nil, firstHandle, firstReason, firstErr
	}
	// Evaluate every seat before a dry-run marks any stop. This keeps all
	// Claude reasons visible and leaves earlier Pi seats still_running on refusal.
	wait := req.Wait
	if wait <= 0 {
		wait = launch.DefaultCloseStopWait
	}
	deadline := time.Now().Add(wait)
	for _, provider := range []string{launch.ClaudeProvider, launch.CodexProvider, launch.PiProvider} {
		for _, item := range items {
			if item.holder.PID == 0 || item.ticket.Provider != provider {
				continue
			}
			var reason string
			var err error
			switch item.ticket.Provider {
			case launch.CodexProvider:
				target := &req.Targets[item.index]
				ctx, cancel := context.WithDeadline(context.Background(), deadline)
				reason, err = closeCodexSeat(ctx, req, item, target, false)
				cancel()
				if reason == "" {
					target.StopPreflight = "ready"
					target.ResumeCommand = "codex resume " + item.ticket.ConversationID
				} else if firstHandle == "" {
					firstHandle, firstReason, firstErr = item.handle, reason, err
				}
			case launch.PiProvider:
				_, reason, err = preflightPiSeat(root, item.handle, item.holder)
				if reason != "" {
					req.Targets[item.index].StopPreflight = reason
					req.Targets[item.index].StopDetail = err.Error()
					req.Targets[item.index].StopState = "still_running"
					req.Targets[item.index].Outcome = "refused"
				}
				if reason != "" && firstHandle == "" {
					firstHandle, firstReason, firstErr = item.handle, reason, err
				}
			case launch.ClaudeProvider:
				if item.kind == closeStopWakeNone {
					reason, err = "wake_unverified", fmt.Errorf("no terminal wake is running for seat %s", item.handle)
				} else {
					reason, err = requestWakeSeatExit(root, item.handle, claudeExitRequest(item, deadline), true)
				}
				req.Targets[item.index].StopPreflight = reason
				if reason == "" {
					req.Targets[item.index].StopPreflight = "ready"
					req.Targets[item.index].ResumeCommand = "claude --resume " + item.ticket.ConversationID
				}
				if reason != "" || err != nil {
					detail := reason
					if err != nil && err.Error() != "" {
						detail = err.Error()
					}
					if !req.DryRun {
						detail = claudeDryRunRefusalRemedy(item.handle, reason, err).Error()
					}
					req.Targets[item.index].StopState = "still_running"
					req.Targets[item.index].Outcome = "refused"
					req.Targets[item.index].StopDetail = detail
					if firstHandle == "" {
						firstHandle, firstReason, firstErr = item.handle, reason, err
						if firstReason == "" {
							firstReason = "stop_preconditions_unproven"
						}
						if !req.DryRun {
							firstErr = errors.New(detail)
						}
					}
				}
			}
		}
	}
	if firstHandle != "" {
		return nil, firstHandle, firstReason, firstErr
	}
	if req.DryRun {
		for _, item := range items {
			if item.holder.PID == 0 {
				continue
			}
			t := &req.Targets[item.index]
			t.StopState = "would_stop"
			switch item.kind {
			case closeStopWakeEndsWithSeat:
				t.WakeState = "would_exit_with_seat"
			case closeStopWakeRecoverStaleOwner:
				t.WakeState = "would_recover_after_exit"
			}
		}
	}
	return &closeStopPlan{root: root, items: items, request: req}, "", "", nil
}

func (p *closeStopPlan) Apply(
	ctx context.Context,
	targets []launch.LayoutCloseTarget,
	checkState func() error,
) (handle, reason string, err error) {
	if p == nil {
		return "", "", nil
	}
	asked := -1 // the seat that was last asked to stop
	defer func() {
		if err != nil {
			p.reportSeatStates(targets, asked)
		}
	}()
	for _, item := range p.items {
		if ctx != nil && ctx.Err() != nil {
			if item.kind != closeStopWakeNone {
				targets[item.index].WakeState = "still_active"
			}
			err := fmt.Errorf("stop deadline expired before processing wake for %s: %w", item.handle, ctx.Err())
			if item.ticket != nil && item.ticket.Provider == launch.ClaudeProvider {
				err = claudeDryRunRefusalRemedy(item.handle, "stop_timed_out", err)
			}
			return item.handle, "stop_timed_out", err
		}
		if checkState != nil {
			if err := checkState(); err != nil {
				return item.handle, "launch_state_changed", err
			}
		}
		if item.holder.PID != 0 {
			deadline := time.Now().Add(launch.DefaultCloseStopWait)
			if ctx != nil {
				if d, ok := ctx.Deadline(); ok {
					deadline = d
				}
			}
			var reason string
			var err error
			stopSignal := false
			provider := launch.PiProvider
			if item.ticket != nil {
				provider = item.ticket.Provider
			}
			switch provider {
			case launch.CodexProvider:
				reason, err = closeCodexSeat(ctx, p.request, item, &targets[item.index], true)
				if reason == "" {
					asked = item.index
				}
			case launch.PiProvider:
				var pid int
				pid, reason, err = preflightPiSeat(p.root, item.handle, item.holder)
				if reason == "" {
					asked = item.index
					reason, err = stopPiSeat(ctx, p.root, item.handle, pid, deadline)
				}
			case launch.ClaudeProvider:
				asked = item.index
				request := claudeExitRequest(item, deadline)
				stopSignal = request.StopSignal
				reason, err = requestWakeSeatExit(p.root, item.handle, request, false)
			}
			var replyLost *wakeExitReplyLostError
			waitAfterReplyLoss := provider == launch.ClaudeProvider && reason == "stop_indeterminate" && errors.As(err, &replyLost)
			if (err != nil || reason != "") && !waitAfterReplyLoss {
				if err == nil {
					err = fmt.Errorf("%s seat %s refused shutdown (%s)", provider, item.handle, reason)
				}
				if provider == launch.ClaudeProvider {
					err = claudeDryRunRefusalRemedy(item.handle, reason, err)
				}
				return item.handle, reason, err
			}
			for {
				state, why := launch.InspectHolder(item.holder)
				if state == launch.LeaseStale {
					break
				}
				if state != launch.LeaseValid {
					return item.handle, "stop_indeterminate", stopExitRemedy(provider, item.handle, stopSignal, fmt.Errorf("process exit for %s could not be verified (%s)", item.handle, why))
				}
				if (ctx != nil && ctx.Err() != nil) || !time.Now().Before(deadline) {
					if waitAfterReplyLoss {
						return item.handle, reason, err
					}
					return item.handle, "stop_timed_out", stopExitRemedy(provider, item.handle, stopSignal, fmt.Errorf("%s seat %s has not exited before the stop deadline", provider, item.handle))
				}
				if ctx != nil {
					select {
					case <-ctx.Done():
						if waitAfterReplyLoss {
							return item.handle, reason, err
						}
						return item.handle, "stop_timed_out", stopExitRemedy(provider, item.handle, stopSignal, fmt.Errorf("%s seat %s has not exited before the stop deadline", provider, item.handle))
					case <-time.After(25 * time.Millisecond):
					}
				} else {
					time.Sleep(25 * time.Millisecond)
				}
			}
			targets[item.index].StopState = "stopped"
		}
		switch item.kind {
		case closeStopWakeNone:
			wake := inspectWakeLock(p.root, item.handle)
			if !item.expectedLockPresent {
				if !wake.Exists && wake.Status == wakeLockMissing {
					targets[item.index].WakeState = "none"
					continue
				}
				targets[item.index].WakeState = "unknown"
				if !wake.Exists {
					return item.handle, "wake_unverified", fmt.Errorf("wake absence for %s could not be verified after preflight (%s)", item.handle, wake.Status)
				}
				return item.handle, "wake_changed", fmt.Errorf("wake appeared for %s after preflight; retry", item.handle)
			}
			if (!wake.Exists && wake.Status == wakeLockMissing) ||
				(wake.Exists && wakeLockStaleFromProcessExamination(wake) && wake.Lock.Generation == item.expectedGen) {
				targets[item.index].WakeState = "none"
				continue
			}
			targets[item.index].WakeState = "unknown"
			if !wake.Exists {
				return item.handle, "wake_unverified", fmt.Errorf("wake absence for %s could not be verified after preflight (%s)", item.handle, wake.Status)
			}
			return item.handle, "wake_changed", fmt.Errorf("wake changed for %s after preflight; retry", item.handle)
		case closeStopWakeRetireInjectVia:
			if _, err := retireWakeIfGenerationContext(ctx, p.root, item.handle, item.requested, item.expectedGen); err != nil {
				if errors.Is(err, errWakeStopOutcomeIndeterminate) {
					targets[item.index].WakeState = "unknown"
					return item.handle, "stop_indeterminate", err
				}
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
					targets[item.index].WakeState = "still_active"
					return item.handle, "stop_timed_out", err
				}
				targets[item.index].WakeState = "refused"
				if wakeRetireDriftError(err) {
					return item.handle, "wake_changed", err
				}
				return item.handle, "wake_retire_failed", err
			}
			targets[item.index].WakeState = "retired"
		case closeStopWakeRecoverStaleOwner:
			if _, err := recoverOwnerWakeIfMatch(ctx, p.root, item.handle, wakeOwnerRecoverExpect{
				Owner:        item.expectedOwner,
				Generation:   item.expectedGen,
				TargetDigest: item.expectedTargetDigest,
			}); err != nil {
				if errors.Is(err, errWakeStopOutcomeIndeterminate) {
					targets[item.index].WakeState = "unknown"
					return item.handle, "stop_indeterminate", err
				}
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
					targets[item.index].WakeState = "still_active"
					return item.handle, "stop_timed_out", err
				}
				targets[item.index].WakeState = "refused"
				if strings.Contains(err.Error(), "changed before recovery") {
					return item.handle, "wake_changed", err
				}
				return item.handle, "wake_retire_failed", err
			}
			targets[item.index].WakeState = "recovered"
		case closeStopWakeEndsWithSeat:
			if reason, err := p.waitWakeEnd(ctx, item, targets); err != nil {
				return item.handle, reason, err
			}
		}
	}
	return "", "", nil
}

// waitWakeEnd observes the exit of a wake that ends with its seat.
func (p *closeStopPlan) waitWakeEnd(ctx context.Context, item closeStopWakeItem, targets []launch.LayoutCloseTarget) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		bounded, cancel := context.WithTimeout(ctx, launch.DefaultCloseStopWait)
		defer cancel()
		ctx = bounded
	}
	for {
		wake := inspectWakeLock(p.root, item.handle)
		switch {
		case !wake.Exists && wake.Status == wakeLockMissing:
			targets[item.index].WakeState = "none"
			return "", nil
		case wake.Exists && wake.Lock.Generation != "" && wake.Lock.Generation != item.expectedGen:
			targets[item.index].WakeState = "unknown"
			return "wake_changed", fmt.Errorf("wake changed for %s after preflight; retry", item.handle)
		case wake.Exists && wakeLockStaleFromProcessExamination(wake):
			targets[item.index].WakeState = "none"
			return "", nil
		}
		select {
		case <-ctx.Done():
			if wake.Status != wakeLockValid || !wake.IdentityConfirmed {
				targets[item.index].WakeState = "unknown"
			}
			return "wake_unverified", fmt.Errorf("the wake for %s did not exit with its seat before the stop deadline; inspect %s", item.handle, wakeInspectRemedy(p.root, item.handle))
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// reportSeatStates reads every planned seat again after a stop that did not
// finish, so each target names what its own process does now.
func (p *closeStopPlan) reportSeatStates(targets []launch.LayoutCloseTarget, asked int) {
	for _, item := range p.items {
		t := &targets[item.index]
		if item.holder.PID == 0 || t.StopState == "stopped" {
			continue
		}
		switch state, _ := launch.InspectHolder(item.holder); state {
		case launch.LeaseValid:
			t.StopState = "still_running"
		case launch.LeaseStale:
			t.StopState = "already_exited"
			if item.index == asked {
				t.StopState = "stopped"
			}
		default:
			t.StopState = "unknown"
		}
	}
}

// wakeEndsWithSeat reports whether a terminal wake names the live seat process
// as its owner. Its lock carries the seat only as resume_owner.
func wakeEndsWithSeat(lock wakeLock, handle string, ticket *launch.ExecutionTicket) bool {
	if ticket == nil || lock.ResumeSchema != wakelock.ResumeSchemaV2 || lock.ResumeOwner == nil {
		return false
	}
	managedCodex := ticket.Provider == launch.CodexProvider && ticket.PreSpawnAcquire
	if !managedCodex && !launch.HasConditionalStopSeam(ticket.Provider) {
		return false
	}
	holder, owner := closeStopSeatHolder(ticket), *lock.ResumeOwner
	return holder != nil && wakelock.ValidateAuthoritativeOwner(owner) == nil &&
		owner.PID == holder.PID && owner.ProcessStart == holder.ProcessStart &&
		launch.CompareBootID(owner.BootID, holder.BootID) == launch.BootIDMatch &&
		lock.Agent == handle && lock.Generation != ""
}

func wakeRetireDriftError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "changed before retirement") ||
		strings.Contains(msg, "changed before cooperative stop") ||
		strings.Contains(msg, "no wake lock present") ||
		strings.Contains(msg, "disappeared before")
}

// classifyCloseStopWake plans how a seat's wake ends. stopLive is set for a
// layout close and for a model replacement. liveSeat also means that the plan
// stops the seat itself.
func classifyCloseStopWake(root, handle string, ticket *launch.ExecutionTicket, stopLive, liveSeat bool) (closeStopWakeItem, string, error) {
	wake := inspectWakeLock(root, handle)
	if !wake.Exists && wake.Status == wakeLockMissing {
		return closeStopWakeItem{handle: handle, kind: closeStopWakeNone, expectedLockPresent: false}, "", nil
	}
	if wakeLockHasOwnerMarkers(wake) {
		if classifyPersistedWakeClaim(wake) != wakeClaimAuthoritative || wake.Lock.Owner == nil || wake.Lock.Generation == "" {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("owner-bound wake for %s is unverified; inspect %s", handle, wakeInspectRemedy(root, handle))
		}
		if ticket == nil || ticket.SeatExecHolder() == nil {
			return closeStopWakeItem{}, "wake_foreign_owner", fmt.Errorf("owner-bound wake for %s has no matching launch execution ticket", handle)
		}
		holder := ticket.SeatExecHolder()
		owner := *wake.Lock.Owner
		if wakelock.ValidateAuthoritativeOwner(owner) != nil ||
			owner.PID != holder.PID ||
			owner.ProcessStart != holder.ProcessStart ||
			launch.CompareBootID(owner.BootID, holder.BootID) != launch.BootIDMatch ||
			wake.Lock.Agent != handle {
			return closeStopWakeItem{}, "wake_foreign_owner", fmt.Errorf("owner-bound wake for %s does not match this launch's seat process", handle)
		}
		saved, exists, err := readWakeTarget(root, handle)
		if err != nil || !exists {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("owner-bound wake target for %s is missing or unverified; inspect %s", handle, wakeInspectRemedy(root, handle))
		}
		if err := validateAuthoritativeWakeTarget(saved, root, handle); err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("owner-bound wake target for %s is unverified: %w", handle, err)
		}
		if err := validateWakeTargetMatchesLock(wake.Lock, saved); err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("owner-bound wake target for %s does not match lock: %w", handle, err)
		}
		if !sameWakeOwner(saved.Owner, &owner) {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("owner-bound wake target owner for %s does not match lock", handle)
		}
		targetDigest, err := wakeTargetDigest(saved)
		if err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("digest owner-bound wake target for %s: %w", handle, err)
		}
		observation, err := observeAuthoritativeWakeOwner(owner)
		if err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("observe wake owner for %s: %w", handle, err)
		}
		obsState := observation.State
		obsReason := observation.Reason
		if closeErr := observation.Close(); closeErr != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("close wake owner observation for %s: %w", handle, closeErr)
		}
		switch obsState {
		case wakeOwnerDead:
			return closeStopWakeItem{
				handle:               handle,
				kind:                 closeStopWakeRecoverStaleOwner,
				expectedGen:          wake.Lock.Generation,
				expectedOwner:        owner,
				expectedTargetDigest: targetDigest,
			}, "", nil
		case wakeOwnerSame:
			if ticket.Provider == launch.PiProvider {
				return closeStopWakeItem{handle: handle, kind: closeStopWakeRecoverStaleOwner, expectedGen: wake.Lock.Generation, expectedOwner: owner, expectedTargetDigest: targetDigest}, "", nil
			}
			return closeStopWakeItem{}, launch.StopLiveSeatReason(ticket.Provider), fmt.Errorf("live %s seat %s has no native conditional stop seam yet; exit it gracefully, then retry", ticket.Provider, handle)
		default:
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("wake owner for %s is unknown (%s); inspect %s", handle, obsReason, wakeInspectRemedy(root, handle))
		}
	}
	if wakeLockStaleFromProcessExamination(wake) {
		return closeStopWakeItem{
			handle:              handle,
			kind:                closeStopWakeNone,
			expectedLockPresent: true,
			expectedGen:         wake.Lock.Generation,
		}, "", nil
	}
	if wake.Status == wakeLockValid {
		if !wake.IdentityConfirmed {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("wake process identity for %s is not confirmed; inspect %s", handle, wakeInspectRemedy(root, handle))
		}
		if wake.Lock.WakeMode != wakeTargetInjectVia {
			if liveSeat && wakeEndsWithSeat(wake.Lock, handle, ticket) {
				return closeStopWakeItem{handle: handle, kind: closeStopWakeEndsWithSeat, expectedGen: wake.Lock.Generation}, "", nil
			}
			if stopLive && ticket != nil && wake.Lock.ResumeOwner != nil && closeStopSeatHolder(ticket) == nil {
				if state, why := ticket.SeatProcessState(); state != launch.LeaseStale {
					return closeStopWakeItem{}, "seat_ownership_unverified", fmt.Errorf("the terminal wake of seat %s is live, and AMQ cannot prove which process it serves (%s); exit the seat, then retry", handle, why)
				}
			}
			return closeStopWakeItem{}, "wake_retire_unsupported", fmt.Errorf("live raw wake for %s is owned by its terminal or supervisor", handle)
		}
		if wake.Lock.Generation == "" {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("wake lock for %s has no generation for CAS retirement", handle)
		}
		saved, exists, err := readWakeTarget(root, handle)
		if err != nil || !exists || saved.Owner != nil || strings.TrimSpace(saved.InjectVia) == "" {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("saved wake target for %s is missing or unverified; inspect %s", handle, wakeInspectRemedy(root, handle))
		}
		if err := validateWakeTargetMatchesLock(wake.Lock, saved); err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("saved wake target for %s does not match lock: %w", handle, err)
		}
		if ticket != nil && ticket.InjectorExecutable != "" {
			if saved.InjectVia != ticket.InjectorExecutable {
				return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("saved wake injector for %s does not match the launch ticket", handle)
			}
			if ticket.Execution != nil && !slices.Equal(saved.InjectArgs, ticket.Execution.InjectorArgs) {
				return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("saved wake injector arguments for %s do not match the launch ticket", handle)
			}
		}
		requested, err := newWakeTarget(root, handle, saved.InjectVia, saved.InjectArgs)
		if err != nil {
			return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("validate saved wake target for %s: %w", handle, err)
		}
		requested.RetryUntil = saved.RetryUntil
		return closeStopWakeItem{
			handle:      handle,
			kind:        closeStopWakeRetireInjectVia,
			expectedGen: wake.Lock.Generation,
			requested:   requested,
		}, "", nil
	}
	return closeStopWakeItem{}, "wake_unverified", fmt.Errorf("wake for %s is %s; inspect %s", handle, wake.Status, wakeInspectRemedy(root, handle))
}
