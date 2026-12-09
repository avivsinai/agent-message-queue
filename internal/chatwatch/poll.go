package chatwatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

var (
	ErrPartialFailure     = errors.New("one or more watched conversations failed")
	ErrSignInRequired     = errors.New("chat reader sign-in required")
	ErrRouteUnavailable   = errors.New("AMQ sender route unavailable")
	ErrHealthNotification = errors.New("health notification delivery failed")
)

type GroupFailure struct {
	Group  string `json:"group"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

type TickSummary struct {
	Active   bool           `json:"active"`
	Busy     bool           `json:"busy,omitempty"`
	Watches  int            `json:"watches"`
	Groups   int            `json:"groups"`
	Reads    int            `json:"reads"`
	Skipped  int            `json:"skipped"`
	Notices  int            `json:"notices"`
	Alerts   int            `json:"alerts"`
	Failures []GroupFailure `json:"failures,omitempty"`
}

type Poller struct {
	Registry    Registry
	AMQ         AMQClient
	Reader      Reader
	ArchiveHost string
	Alert       Recipient
	Interval    time.Duration
	Now         func() time.Time
}

func (p Poller) clock() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Tick is one bounded, non-overlapping pass per base. The per-watch state
// locks allow add/remove while a reader runs. Delivery also rechecks the
// current watch under its own lock before sending, and therefore cannot send
// after remove returned.
func (p Poller) Tick(ctx context.Context) (TickSummary, error) {
	var summary TickSummary
	if err := p.Registry.prepare(); err != nil {
		return summary, err
	}
	release, ok, err := lock.TryExclusive(p.Registry.dir() + "/poll.lock")
	if err != nil {
		return summary, err
	}
	if !ok {
		summary.Busy = true
		return summary, nil
	}
	defer release()
	summary.Active = true
	state, err := p.Registry.Snapshot()
	if err != nil {
		return summary, err
	}
	summary.Watches = len(state.Watches)
	groups := map[string][]Watch{}
	for _, w := range state.Watches {
		key := groupKey(w)
		groups[key] = append(groups[key], w)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	summary.Groups = len(keys)
	outcomes := make(map[string]groupResult)
	due := make(map[string]bool)
	for _, key := range keys {
		if backoff, exists := state.Reads[key]; exists && p.clock().Before(backoff.NextAt) {
			summary.Skipped++
			continue
		}
		due[key] = true
	}
	base := Route{Root: p.Registry.BaseRoot, RootID: p.Registry.BaseRootID,
		BaseRoot: p.Registry.BaseRoot, BaseRootID: p.Registry.BaseRootID}
	if err := p.AMQ.Heartbeat(ctx, base); err != nil {
		if ctx.Err() != nil {
			return p.applyHealth(ctx, summary, outcomes, ctx.Err())
		}
		for key, watches := range groups {
			if !due[key] {
				continue
			}
			detail := preview(err.Error(), 256)
			outcomes[key] = groupResult{Failed: true, Reason: "route_unavailable", Detail: detail}
			summary.Failures = append(summary.Failures, GroupFailure{Group: key, Reason: "route_unavailable", Detail: detail})
			for _, w := range watches {
				if storeErr := p.Registry.FailRead(w.ID, p.clock(), "route_unavailable"); storeErr != nil {
					return summary, storeErr
				}
			}
		}
		return p.applyHealth(ctx, summary, outcomes, fmt.Errorf("%w: %v", ErrRouteUnavailable, err))
	}
	for _, key := range keys {
		if !due[key] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		summary.Reads++
		result, err := p.readGroup(ctx, groups[key], &summary)
		if err != nil {
			if ctx.Err() != nil {
				return p.applyHealth(ctx, summary, outcomes, ctx.Err())
			}
			return p.applyHealth(ctx, summary, outcomes, err)
		}
		outcomes[key] = result
		if result.Failed {
			summary.Failures = append(summary.Failures, GroupFailure{Group: key, Reason: result.Reason, Detail: result.Detail})
		}
	}
	return p.applyHealth(ctx, summary, outcomes, nil)
}

func (p Poller) readGroup(ctx context.Context, watches []Watch, summary *TickSummary) (groupResult, error) {
	if len(watches) == 0 {
		return groupResult{}, nil
	}
	first := watches[0]
	since := first.LastTS
	for _, w := range watches[1:] {
		if compareTS(w.LastTS, since) < 0 {
			since = w.LastTS
		}
	}
	messages, err := p.Reader.Read(ctx, first.Conversation, first.ThreadTS, since)
	if ctx.Err() != nil {
		return groupResult{}, ctx.Err()
	}
	if err != nil {
		result := groupResult{Failed: true, Reason: errorKind(err)}
		var readErr *ReadError
		if errors.As(err, &readErr) {
			result.RetryAfter = readErr.RetryAfter
		}
		for _, w := range watches {
			if storeErr := p.Registry.FailRead(w.ID, p.clock(), result.Reason); storeErr != nil {
				return result, storeErr
			}
		}
		return result, nil
	}
	plan, err := selectReplies(watches, messages)
	if err != nil {
		reason := errorKind(err)
		for _, w := range watches {
			if storeErr := p.Registry.FailRead(w.ID, p.clock(), reason); storeErr != nil {
				return groupResult{}, storeErr
			}
		}
		return groupResult{Failed: true, Reason: reason}, nil
	}
	failed := false
	failureDetail := ""
	for _, w := range watches {
		matching := plan.ByWatch[w.ID]
		if len(matching) == 0 {
			if err := p.Registry.FinishRead(w.ID, w.LastTS, plan.Next[w.ID], p.clock(), 0); err != nil {
				return groupResult{}, err
			}
			continue
		}
		body := noticeBody(w, matching, p.ArchiveHost)
		subject := "Chat replies " + w.Conversation
		if w.ThreadTS != "" {
			subject += " / " + w.ThreadTS
		}
		acknowledged := false
		err := p.Registry.Delivery(w.ID, w.LastTS, func() (string, error) {
			id, err := p.AMQ.Send(ctx, w.Route, w.Notify, subject, body)
			acknowledged = err == nil
			return id, err
		}, plan.Next[w.ID], p.clock(), len(matching))
		if acknowledged {
			summary.Notices++
		}
		if err != nil {
			if !failed {
				failureDetail = preview(err.Error(), 256)
			}
			failed = true
			continue
		}
	}
	if failed {
		return groupResult{Failed: true, Reason: "delivery_failed", Detail: failureDetail}, nil
	}
	return groupResult{}, nil
}

func (p Poller) applyHealth(ctx context.Context, summary TickSummary, outcomes map[string]groupResult, passErr error) (TickSummary, error) {
	var alertErr error
	var notify func(healthNotice) (string, error)
	if ctx.Err() == nil {
		notify = func(notice healthNotice) (string, error) {
			id, err := p.AMQ.Send(ctx, p.Alert.Route, p.Alert.Handle, notice.Subject, notice.Body)
			if err != nil {
				alertErr = err
				return id, err
			}
			summary.Alerts++
			return id, nil
		}
	}
	err := p.Registry.ApplyHealth(outcomes, p.Interval, p.clock(), notify)
	if err != nil {
		return summary, err
	}
	if passErr != nil {
		return summary, passErr
	}
	if alertErr != nil {
		summary.Failures = append(summary.Failures, GroupFailure{Group: "health-alert", Reason: "delivery_failed", Detail: preview(alertErr.Error(), 256)})
		return summary, fmt.Errorf("%w: %v", ErrHealthNotification, alertErr)
	}
	for _, failure := range summary.Failures {
		if failure.Reason == "sign_in_required" {
			return summary, ErrSignInRequired
		}
	}
	if len(summary.Failures) > 0 {
		return summary, ErrPartialFailure
	}
	return summary, nil
}
