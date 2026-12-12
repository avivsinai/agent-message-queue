package actiongate

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ToolIdentity is supplied by the harness at both permission and completion
// events. A tool-call ID alone is never sufficient to complete an action.
type ToolIdentity struct {
	Actor, Session, Harness string
	ToolName, ToolCallID    string
	Input                   json.RawMessage
}

func (identity ToolIdentity) toolDigest() (string, error) {
	if !validID(identity.Actor) || !validID(identity.Session) || !validID(identity.Harness) ||
		identity.ToolName == "" || len(identity.ToolName) > 160 {
		return "", fmt.Errorf("invalid tool identity")
	}
	return toolDigestFor(identity.ToolName, identity.Input)
}

func (identity ToolIdentity) digest() (string, error) {
	if !validID(identity.ToolCallID) {
		return "", fmt.Errorf("invalid tool identity")
	}
	return identity.toolDigest()
}

func (c Call) toolIdentity() ToolIdentity {
	return ToolIdentity{Actor: c.Actor, Session: c.Facts.Session, Harness: c.Facts.Harness,
		ToolName: c.Facts.ToolName, ToolCallID: c.ToolCallID, Input: c.Facts.ToolInput}
}

func (s *Store) findTool(identity ToolIdentity, include func(Request) bool) (Request, bool, error) {
	digest, err := identity.digest()
	if err != nil {
		return Request{}, false, nil
	}
	var match Request
	found := false
	err = s.transaction(time.Unix(1, 0).UTC(), func(state *State) error {
		for _, request := range state.Requests {
			if request.Actor != identity.Actor || request.HarnessSession != identity.Session || request.Harness != identity.Harness ||
				request.ToolCallID != identity.ToolCallID || request.ToolDigest != digest || !include(request) {
				continue
			}
			if found {
				return fmt.Errorf("two approval requests match one tool call")
			}
			match, found = request, true
		}
		return errReadOnly
	})
	return match, found, err
}

// PendingDialog resolves the harness's lack of a permission-dialog tool ID by
// actor, session, harness and tool digest. It requires exactly one reservation.
// When the harness supplies a call ID, the ordinary exact lookup is used.
func (s *Store) PendingDialog(identity ToolIdentity, now time.Time) (Request, bool, error) {
	if identity.ToolCallID != "" {
		return s.PendingTool(identity, now)
	}
	if now.IsZero() {
		return Request{}, false, fmt.Errorf("invalid dialog lookup time")
	}
	digest, err := identity.toolDigest()
	if err != nil {
		return Request{}, false, err
	}
	var selected Request
	found := false
	err = s.transaction(time.Unix(1, 0).UTC(), func(state *State) error {
		for _, request := range state.Requests {
			if request.RequestedChannel == "external" {
				continue
			}
			if request.Actor != identity.Actor || request.HarnessSession != identity.Session || request.Harness != identity.Harness ||
				request.ToolDigest != digest || request.StatusAt(now) != Pending {
				continue
			}
			if found {
				return fmt.Errorf("permission dialog matches multiple pending approvals")
			}
			selected, found = request, true
		}
		return errReadOnly
	})
	if err != nil {
		return Request{}, false, err
	}
	if found {
		selected.Status = selected.StatusAt(now)
	}
	return selected, found, nil
}

// PendingTool finds an exact pending call, including an expired request
// that still needs a denial. It does not attach a dialog or grant approval.
func (s *Store) PendingTool(identity ToolIdentity, now time.Time) (Request, bool, error) {
	if now.IsZero() {
		return Request{}, false, fmt.Errorf("invalid pending-tool time")
	}
	r, found, err := s.findTool(identity, func(r Request) bool {
		status := r.StatusAt(now)
		return status == Pending || status == Expired && r.DecidedAt == nil && r.ActiveAttempt == "" && r.EvidenceChannel == ""
	})
	if found {
		r.Status = r.StatusAt(now)
	}
	return r, found, err
}

// DenyTool closes a pending call when the gate, rather than an owner approval,
// refuses it. It never cancels a granted approval or an active execution.
func (s *Store) DenyTool(requestID, toolCallID, reason string, now time.Time) error {
	return s.denyTool(requestID, toolCallID, "", reason, now)
}

// DenyToolDialog closes a reservation only if its currently bound dialog is
// dialogID. An unbound reservation can be denied by the hook that selected it.
// A different bound dialog means another hook owns the live owner question.
func (s *Store) DenyToolDialog(requestID, toolCallID, dialogID, reason string, now time.Time) error {
	if !validID(dialogID) {
		return fmt.Errorf("invalid denial dialog")
	}
	return s.denyTool(requestID, toolCallID, dialogID, reason, now)
}

func (s *Store) denyTool(requestID, toolCallID, dialogID, reason string, now time.Time) error {
	if now.IsZero() || !validID(requestID) || !validID(toolCallID) {
		return fmt.Errorf("invalid denial metadata")
	}
	reason = boundedSummary(reason)
	if reason == "" {
		return fmt.Errorf("missing denial reason")
	}
	return s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID {
			return fmt.Errorf("pending approval and tool call do not match")
		}
		if dialogID != "" && r.DialogID != "" && r.DialogID != dialogID {
			return nil
		}
		if r.Status == Denied {
			return nil
		}
		if r.Status != Pending && (r.Status != Expired || r.DecidedAt != nil || r.ActiveAttempt != "" || r.EvidenceChannel != "") {
			return fmt.Errorf("approval is not pending")
		}
		r.Status, r.DecidedAt = Denied, at(now)
		state.Requests[requestID] = r
		appendAttempt(state, r, toolCallID, now, "deny", reason, "", r.Attempt)
		return nil
	})
}

// BindTool attaches an already-open receiver dialog to the matching pending
// call. The receiver still owns writing the decision; this method only binds
// the identity used later to read that trusted resolution.
func (s *Store) BindTool(identity ToolIdentity, bindingName string, req dialog.Request, now time.Time) (Request, error) {
	r, found, err := s.findTool(identity, func(r Request) bool {
		return r.StatusAt(now) == Pending && r.RequestedChannel != "external"
	})
	if err != nil || !found {
		return Request{}, fmt.Errorf("no pending approval for the tool call")
	}
	if err := s.BindDialog(r.ID, identity.ToolCallID, bindingName, req, identity.Input, now); err != nil {
		return Request{}, err
	}
	r.DialogBinding, r.DialogID = bindingName, req.ID
	return r, nil
}

// FinishTool completes only an active attempt or a no-result expired request
// whose tool identity matches. Late settlement of an expired request never
// makes its approval reusable. Other tools' post-tool events are a no-op.
func (s *Store) FinishTool(identity ToolIdentity, succeeded bool, now time.Time) (bool, error) {
	digest, err := identity.toolDigest()
	if err != nil || identity.ToolCallID != "" && !validID(identity.ToolCallID) {
		return false, err
	}
	var requestID, toolCallID string
	found := false
	if err := s.transaction(time.Unix(1, 0).UTC(), func(state *State) error {
		for _, request := range state.Requests {
			if request.Actor != identity.Actor || request.HarnessSession != identity.Session || request.Harness != identity.Harness ||
				request.ToolDigest != digest {
				continue
			}
			active := request.Status == Approved && request.ActiveAttempt != "" && request.ActiveAttempt == request.Attempt
			if !active && !unresolvedExpiredAttempt(state, request) {
				continue
			}
			attempt := state.attempt(request.Attempt)
			if attempt == nil {
				return fmt.Errorf("approval has no audit attempt for completion")
			}
			if identity.ToolCallID != "" && attempt.ToolCall != identity.ToolCallID {
				continue
			}
			if found {
				return fmt.Errorf("two active approvals match one tool result")
			}
			requestID, toolCallID, found = request.ID, attempt.ToolCall, true
		}
		return errReadOnly
	}); err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	return true, s.Finish(requestID, toolCallID, succeeded, now)
}
