package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const wakeReadyPoll = 100 * time.Millisecond

type resumeSeatRow struct {
	Handle    string                  `json:"handle"`
	Status    string                  `json:"status"`
	Reason    string                  `json:"reason,omitempty"`
	PhoneLink *launch.PhoneLinkResult `json:"phone_link,omitempty"`
}

type resumeSeatTarget struct {
	Session int
	Root    string
	Handle  string
	Result  launch.AgentReconcileResult
}

func seatWakeReadyContext(ctx context.Context, root, handle string, now time.Time) (bool, string) {
	holds := inspectWakeHolds(root, handle, now, recipientHoldView)
	if holds.startup != nil {
		reason := holds.startup.summary(handle)
		if holds.startup.Release != "" {
			reason += ". " + holds.startup.Release
		}
		return false, reason
	}
	if holds.delivery != nil {
		reason := fmt.Sprintf("%s is held by %s", handle, holds.delivery.description())
		if holds.delivery.Release != "" {
			reason += ". " + holds.delivery.Release
		}
		return false, reason
	}
	return wakeLive(ctx, root, handle)
}

// WaitSeatWakeReady polls one seat until it is ready or deadline passes.
// It shares the resume batch path so the helper files also stand alone.
func WaitSeatWakeReady(ctx context.Context, root, handle string, deadline time.Time) (bool, string) {
	targets := []resumeSeatTarget{{Root: root, Handle: handle, Result: launch.AgentReconcileResult{}}}
	rows := waitResumeWakeBatch(ctx, targets, deadline, seatWakeReadyContext)
	if reason, failed := resumeSeatFailure(rows); failed {
		return false, reason
	}
	return true, ""
}

func waitWakeReadyPoll(ctx context.Context, deadline time.Time) error {
	delay := wakeReadyPoll
	if remaining := time.Until(deadline); remaining < delay {
		delay = remaining
	}
	if delay < 0 {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func waitResumeWakeBatch(ctx context.Context, targets []resumeSeatTarget, deadline time.Time, ready func(context.Context, string, string, time.Time) (bool, string)) []resumeSeatRow {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	rows := make([]resumeSeatRow, len(targets))
	baseReasons := make([]string, len(targets))
	pending := make([]int, 0, len(targets))
	for i, target := range targets {
		rows[i] = resumeSeatRow{Handle: target.Handle, Reason: target.Result.Reason, PhoneLink: target.Result.PhoneLink}
		baseReasons[i] = target.Result.Reason
		switch {
		case target.Result.ConversationDisposition == launch.DispositionNotAttempted:
			rows[i].Status = "not_attempted"
		case target.Result.ConversationDisposition == launch.DispositionUnsupported:
			rows[i].Status = "failed"
			if rows[i].Reason == "" {
				rows[i].Reason = "seat is unsupported"
			}
		case target.Result.Code != 0:
			rows[i].Status = "failed"
			if rows[i].Reason == "" {
				rows[i].Reason = "launch did not recover this seat"
			}
		default:
			pending = append(pending, i)
		}
	}
	failExpired := func(i int, reason string) {
		if reason == "" {
			reason = context.DeadlineExceeded.Error()
		}
		if baseReasons[i] != "" && reason != baseReasons[i] {
			reason = baseReasons[i] + ": " + reason
		}
		rows[i].Status, rows[i].Reason = "failed", reason
	}
	for len(pending) > 0 {
		next := pending[:0]
		for _, i := range pending {
			if !time.Now().Before(deadline) {
				failExpired(i, "")
				continue
			}
			ok, reason := ready(ctx, targets[i].Root, targets[i].Handle, time.Now())
			switch {
			case ok && time.Now().Before(deadline):
				rows[i].Status, rows[i].Reason = "ready", ""
			case !time.Now().Before(deadline):
				failExpired(i, reason)
			default:
				rows[i].Reason = reason
				next = append(next, i)
			}
		}
		pending = next
		if len(pending) == 0 {
			break
		}
		if err := waitWakeReadyPoll(ctx, deadline); err != nil {
			for _, i := range pending {
				rows[i].Status = "failed"
				if rows[i].Reason == "" {
					rows[i].Reason = err.Error()
				}
			}
			break
		}
	}
	return rows
}

func resumeSeatFailure(rows []resumeSeatRow) (string, bool) {
	for _, row := range rows {
		if row.Status == "failed" {
			parts := []string{row.Handle + " failed (look at the pane)"}
			if strings.TrimSpace(row.Reason) != "" {
				parts = append(parts, row.Reason)
			}
			return strings.Join(parts, ": "), true
		}
	}
	for _, row := range rows {
		if row.Status == "not_attempted" {
			return row.Handle + " was not attempted; inspect the earlier failed seat", true
		}
	}
	return "", false
}
