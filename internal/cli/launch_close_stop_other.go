//go:build !darwin && !linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type closeStopPlanOther struct {
	root    string
	handles []string
}

func (p *closeStopPlanOther) Apply(ctx context.Context, targets []launch.LayoutCloseTarget, checkState func() error) (string, string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", "stop_timed_out", ctx.Err()
	}
	if checkState != nil {
		if err := checkState(); err != nil {
			return "", "launch_state_changed", err
		}
	}
	for i, handle := range p.handles {
		wake := inspectWakeLock(p.root, handle)
		if !wake.Exists && wake.Status == wakeLockMissing {
			targets[i].WakeState = "none"
			continue
		}
		targets[i].WakeState = "unknown"
		return handle, "wake_changed", fmt.Errorf("wake state for %s changed after preflight (%s)", handle, wake.Status)
	}
	return "", "", nil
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
		if state, why := launch.InspectHolder(record.Holder); state != launch.LeaseStale {
			if state != launch.LeaseValid {
				req.Targets[idx].StopState = "unknown"
				if launch.HolderFromOtherNamespace(record.Holder) {
					return nil, record.Me, "seat_ownership_unverified", launch.SeatExitRefusal(record.Me, record.Holder, why)
				}
				return nil, record.Me, "seat_ownership_unverified", fmt.Errorf("seat process identity for %s is unverified (%s)", record.Me, why)
			}
			req.Targets[idx].StopState = "still_running"
			ticket := tickets[record.Me]
			if ticket == nil {
				return nil, record.Me, "seat_ownership_unverified", fmt.Errorf("live process for %s has no matching launch execution ticket (%s)", record.Me, why)
			}
			return nil, record.Me, launch.StopLiveSeatReason(ticket.Provider), fmt.Errorf("live %s seat %s has no native conditional stop seam yet (%s); exit it gracefully, then retry", ticket.Provider, record.Me, why)
		}
	}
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
			t.StopState = "still_running"
			return nil, t.Handle, launch.StopLiveSeatReason(ticket.Provider), fmt.Errorf("live %s seat %s has no native conditional stop seam on this platform (%s); exit it gracefully, then retry", ticket.Provider, t.Handle, why)
		default:
			t.StopState = "unknown"
			return nil, t.Handle, "seat_ownership_unverified", fmt.Errorf("process state for %s could not be verified (%s)", t.Handle, why)
		}
	}
	root := req.Root.Base()
	plan := &closeStopPlanOther{root: root, handles: make([]string, len(req.Targets))}
	for i := range req.Targets {
		t := &req.Targets[i]
		plan.handles[i] = t.Handle
		wake := inspectWakeLock(root, t.Handle)
		if !wake.Exists && wake.Status == wakeLockMissing {
			t.WakeState = "none"
			continue
		}
		t.WakeState = "unknown"
		return nil, t.Handle, "wake_unverified", fmt.Errorf("wake retirement is unsupported on this platform and wake absence for %s cannot be proven (%s)", t.Handle, wake.Status)
	}
	return plan, "", "", nil
}
