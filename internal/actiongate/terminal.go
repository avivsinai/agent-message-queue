package actiongate

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

// CompleteNativeTool consumes the harness's result for a tool-call ID that
// this gate already asked about. A reported success proves that the harness
// let the exact call execute, and is spent immediately, including when it
// arrives after the request TTL. It grants no further execution.
//
// Claude's ordinary terminal reports rejection and tool failure through the
// same error-shaped tool result. Without an earlier owner decision, that does
// not prove an approval; deny rather than turning a rejection into a retry
// cache. A previously approved Buzz or typed callback uses FinishTool instead.
func (s *Store) CompleteNativeTool(identity ToolIdentity, succeeded bool, now time.Time) (bool, error) {
	digest, err := identity.digest()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		return false, fmt.Errorf("invalid native result time")
	}
	var found bool
	if err := s.transaction(now, func(state *State) error {
		r, pending, err := pendingNativeRequest(state, identity, digest)
		if err != nil {
			return err
		}
		if !pending {
			return errReadOnly
		}
		found = true
		if err := checkAttemptResultTime(state, r, now); err != nil {
			return err
		}
		if !succeeded {
			if r.Status == Expired && r.EvidenceChannel != "" {
				// This is a late ambiguous error on an already closed,
				// owner-approved execution. It is not an owner denial and
				// must not reopen failed-retry approval.
				return errReadOnly
			}
			r.Status, r.DecidedAt = Denied, at(now)
			state.Requests[r.ID] = r
			appendAttempt(state, r, identity.ToolCallID, now, gate.Deny,
				"terminal error did not prove an allowed execution", "", r.Attempt)
			return nil
		}
		if r.EvidenceChannel == "" {
			if r.DecidedAt == nil {
				r.DecidedAt = at(now)
			}
			r.EvidenceChannel = "terminal"
			if r.Status == Denied {
				r.EvidenceChannel = "overridden_after_deny"
			}
		}
		r.Status, r.ActiveAttempt, r.SpentAt = Spent, "", at(now)
		state.Requests[r.ID] = r
		appendAttempt(state, r, identity.ToolCallID, now, gate.Allow, "", r.EvidenceChannel, r.Attempt)
		a := state.attempt(r.Attempt)
		a.Outcome, a.Finished = "spent", at(now)
		return nil
	}); err != nil {
		return false, err
	}
	return found, nil
}

// FailStartedNativeTool records a harness-reported tool failure for an exact
// reserved call. The event does not prove that execution started. For a pending
// reservation it records terminal approval and failure atomically. Denied or
// expired requests never become approved retries. Only a harness post-tool
// failure event may call this, not a transcript error, cancellation, or denial.
// A tool-reported timeout can be such an event.
func (s *Store) FailStartedNativeTool(identity ToolIdentity, now time.Time) (bool, error) {
	digest, err := identity.digest()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		return false, fmt.Errorf("invalid native failure time")
	}
	var found bool
	if err := s.transaction(now, func(state *State) error {
		r, pending, err := pendingNativeRequest(state, identity, digest)
		if err != nil {
			return err
		}
		if !pending {
			return errReadOnly
		}
		if r.Status != Pending || !gate.PermissionModeAsks(r.PermissionMode) {
			return errReadOnly
		}
		found = true
		if err := checkAttemptResultTime(state, r, now); err != nil {
			return err
		}
		if r.EvidenceChannel == "" {
			r.DecidedAt, r.EvidenceChannel = at(now), "terminal"
		}
		r.Status, r.ActiveAttempt = Approved, ""
		r.Status = r.StatusAt(now)
		if r.DirectoryEvidenceIncomplete {
			r.Status = Expired
		}
		state.Requests[r.ID] = r
		a := appendAttempt(state, r, identity.ToolCallID, now, gate.Allow, "", r.EvidenceChannel, r.Attempt)
		a.Outcome, a.Finished = "failed", at(now)
		return nil
	}); err != nil {
		return false, err
	}
	return found, nil
}

// CancelNativeTool closes an exact pending reservation or active execution
// after the harness reports an owner interrupt. It never records a started
// failure and never releases a retry.
func (s *Store) CancelNativeTool(identity ToolIdentity, now time.Time) (bool, error) {
	digest, err := identity.digest()
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		return false, fmt.Errorf("invalid native cancellation time")
	}
	var found bool
	if err := s.transaction(now, func(state *State) error {
		var selected Request
		for _, request := range state.Requests {
			if request.Actor != identity.Actor || request.HarnessSession != identity.Session || request.Harness != identity.Harness ||
				request.ToolDigest != digest {
				continue
			}
			attempt := state.attempt(request.Attempt)
			pending := request.Status == Pending && request.EvidenceChannel == "" && request.ToolCallID == identity.ToolCallID
			active := request.Status == Approved && request.ActiveAttempt != "" && request.ActiveAttempt == request.Attempt &&
				attempt != nil && attempt.ToolCall == identity.ToolCallID
			if !pending && !active {
				continue
			}
			if found {
				return fmt.Errorf("two native requests match one tool cancellation")
			}
			selected, found = request, true
		}
		if !found {
			return errReadOnly
		}
		if err := checkAttemptResultTime(state, selected, now); err != nil {
			return err
		}
		attempt := state.attempt(selected.Attempt)
		attempt.Outcome, attempt.Finished, attempt.Reason = outcomeCanceled, at(now), "tool execution interrupted"
		selected.ActiveAttempt = ""
		if selected.Status == Pending {
			selected.Status, selected.DecidedAt = Denied, at(now)
		} else {
			selected.Status = Expired
		}
		state.Requests[selected.ID] = selected
		return nil
	}); err != nil {
		return false, err
	}
	return found, nil
}

func checkAttemptResultTime(state *State, request Request, now time.Time) error {
	attempt := state.attempt(request.Attempt)
	if attempt == nil {
		return fmt.Errorf("tool result has no current audit attempt")
	}
	if now.Before(attempt.Started) || attempt.Finished != nil && now.Before(*attempt.Finished) {
		return fmt.Errorf("tool result time predates the recorded attempt timeline")
	}
	return nil
}

func pendingNativeRequest(state *State, identity ToolIdentity, digest string) (Request, bool, error) {
	var selected Request
	found := false
	for _, request := range state.Requests {
		// A closed gate dialog may later produce the harness's exact tool
		// result. Verified owner evidence, including an owner denial, is
		// immutable and cannot be replaced by that result.
		if request.Actor != identity.Actor || request.HarnessSession != identity.Session || request.Harness != identity.Harness ||
			request.ToolCallID != identity.ToolCallID || request.ToolDigest != digest ||
			(request.Status != Pending && request.Status != Expired && request.Status != Denied) ||
			request.EvidenceChannel != "" && !unresolvedExpiredAttempt(state, request) {
			continue
		}
		if found {
			return Request{}, false, fmt.Errorf("two native requests match one tool call")
		}
		selected, found = request, true
	}
	return selected, found, nil
}

// expireAtDeadline closes a pending or approved request without granting a
// retry. Only an unfinished execution gains the no-result outcome. A known
// failure remains failure evidence and expires normally.
func expireAtDeadline(state *State, request Request, now time.Time) error {
	if request.Status != Pending && request.Status != Approved && request.Status != Expired {
		return nil
	}
	if request.Status == Expired && (request.DecidedAt != nil || request.EvidenceChannel != "") {
		return nil
	}
	request.Status = Expired
	request.ActiveAttempt = ""
	attempt := state.attempt(request.Attempt)
	if attempt == nil {
		return fmt.Errorf("expired approval has no audit attempt")
	}
	if attempt.Outcome == "" {
		attempt.Outcome, attempt.Finished = outcomeNoResult, at(now)
		attempt.Reason = "no result reported before approval expired"
		if now.After(attempt.ExpiresAt) {
			attempt.ExpiresAt = now.UTC()
		}
	}
	state.Requests[request.ID] = request
	return nil
}

// unresolvedExpiredAttempt identifies a closed request whose exact late tool
// result can still settle its history. Expiry does not make its approval
// reusable, and this predicate never selects a known-finished attempt.
func unresolvedExpiredAttempt(state *State, request Request) bool {
	if request.Status != Expired || request.ActiveAttempt != "" {
		return false
	}
	attempt := state.attempt(request.Attempt)
	return attempt != nil && attempt.Outcome == outcomeNoResult
}
