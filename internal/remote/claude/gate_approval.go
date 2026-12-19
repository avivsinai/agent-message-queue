package claude

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// gateApproval is present only for a tool call with an existing actiongate
// request. Ordinary permission dialogs keep the receiver's existing behavior.
type gateApproval struct {
	scope    *gateScope
	facts    gate.Facts
	identity actiongate.ToolIdentity
	binding  string
	dialogID string
	request  actiongate.Request
}

func openGateApproval(home string, in permissionInput, name string, req dialog.Request, now time.Time, publish func(dialog.Request) error) (*gateApproval, error) {
	// A PermissionRequest runs for many reasons unrelated to this gate. Do not
	// make its legacy behavior depend on actiongate roots or queue pins.
	policy, policyErr := gateconfig.ForHook(home)
	if policyErr == nil && !policy.Enabled {
		return nil, nil
	}
	facts := gate.Facts{Session: in.SessionID, Harness: harnessClaude, Cwd: in.Cwd,
		OwnerChannel: "terminal", ToolName: in.ToolName, ToolInput: in.ToolInput}
	var match gate.Result
	// Even when policy reading fails, find the exact reservation so the
	// receiver can deny it instead of falling through to an ordinary allow.
	// Only a covered shared-checkout command opens queue scope this early.
	var scope *gateScope
	decision := ""
	if policyErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		needed := gate.NeedsSharedCheckoutFacts(policy, facts)
		var err error
		if needed {
			scope, err = openGateScope(home, in.SessionID)
			if err != nil {
				return nil, err
			}
		}
		queueScope := gatefacts.QueueScope{}
		if scope != nil {
			queueScope = scope.factScope()
		}
		facts, err = gatefacts.DiscoverForCall(ctx, policy, facts, queueScope)
		if err != nil {
			if scope != nil {
				scope.Close()
			}
			return nil, err
		}
		match, _ = gate.Decide(policy, facts)
		if match.PullRequest != nil {
			facts.PullRequestTarget = match.PullRequest.Target
			facts.PullRequestRepo = match.PullRequest.Repo
			facts.PullRequestHead = match.PullRequest.Head
		}
		if !needed && match.Decision == gate.Allow {
			return nil, nil
		}
		decision = match.Decision
	}
	if scope == nil {
		var err error
		scope, err = openGateScope(home, in.SessionID)
		if err != nil {
			if policyErr != nil {
				return nil, nil
			}
			return nil, err
		}
	}
	g := &gateApproval{
		scope: scope, binding: name, dialogID: req.ID, facts: facts,
		identity: actiongate.ToolIdentity{Actor: scope.actor, Session: in.SessionID, Harness: harnessClaude,
			ToolName: in.ToolName, ToolCallID: in.ToolUseID, Input: in.ToolInput},
	}
	if scope.Store() == nil {
		scope.Close()
		return nil, nil
	}
	request, pending, err := scope.Store().PendingDialog(g.identity, now)
	if err != nil || !pending {
		scope.Close()
		// A policy read error alone is not evidence that an ordinary
		// permission dialog belongs to a gated call. A failed lookup is
		// different: it leaves reservation state uncertain and must deny.
		if err != nil {
			return nil, err
		}
		if policyErr != nil {
			return nil, nil
		}
		if scope.readErr != nil {
			return nil, scope.readErr
		}
		if decision == gate.Allow {
			return nil, nil
		}
		return nil, fmt.Errorf("one-way call has no pending approval reservation")
	}
	g.identity.ToolCallID = request.ToolCallID
	g.request = request
	if decision == gate.Allow {
		return g, fmt.Errorf("one-way facts changed after approval; retry the tool")
	}
	if request.Status == actiongate.Expired {
		return g, fmt.Errorf("one-way approval expired")
	}
	if scope.readErr != nil {
		return g, scope.readErr
	}
	if policyErr != nil {
		return g, policyErr
	}
	if scope.policy.Enabled && scope.policyRoot != "" && !scope.queue {
		return g, fmt.Errorf("gate root has no authenticated queue scope")
	}
	req.ApprovalRequest, req.ToolCallID = request.ID, request.ToolCallID
	// Released gate readers recompute this request's digest with their own
	// struct. Board signatures use those same bytes, so board-only metadata
	// must not enter the stored request. The board requires Complete before Allow.
	req.QuestionCount, req.Truncated = 0, false
	req.Text = withGateDetail(req.Text, match.Detail)
	req.Text = pullRequestApprovalText(req.Text, request)
	if name != "" && request.Status != actiongate.Expired {
		if err := scope.verifyBinding(name, in.SessionID); err != nil {
			return g, err
		}
		request, err = scope.Store().BindTool(g.identity, name, req, now)
		if err != nil {
			return g, err
		}
		g.request = request
	}
	if publish == nil {
		return g, fmt.Errorf("approval dialog publisher is unavailable")
	}
	if err := publish(req); err != nil {
		return g, err
	}
	return g, nil
}

func withGateDetail(text, detail string) string {
	if detail == "" {
		return text
	}
	return text + "\n\n" + detail
}

func (g *gateApproval) Close() { g.scope.Close() }

func (g *gateApproval) deny(reason string, now time.Time) (bool, bool, string) {
	if err := g.scope.Store().DenyToolDialog(g.request.ID, g.identity.ToolCallID, g.dialogID, reason, now); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate denial: %v\n", err)
		return true, false, "approval state unavailable"
	}
	return true, false, reason
}

// answer consumes private owner proof. handled is false only when the gate is
// now disabled, so the receiver's ordinary permission choice stands.
func (g *gateApproval) answer(opt dialog.Option, now time.Time) (handled, allowed bool, reason string) {
	if g.request.StatusAt(now) == actiongate.Expired {
		return g.deny("one-way approval expired; retry the tool", now)
	}
	if opt.Deny {
		auth, err := g.scope.Store().ResolveOwnerPrivate(g.request.ID, g.identity.ToolCallID, now)
		if err != nil || auth.Decision != gate.Deny {
			return g.deny("owner denial could not be verified", now)
		}
		return true, false, auth.Reason
	}
	g.scope.refresh()
	if g.scope.readErr != nil {
		return g.deny("one-way policy is unreadable; retry the tool", now)
	}
	if !g.scope.policy.Enabled {
		// An explicit disable restores the receiver's ordinary choice. The
		// pending gate request is denied so it cannot supply a later grant.
		g.deny("one-way gate was disabled before approval was used", now)
		return false, false, ""
	}
	if opt.Value != valueAllow {
		return g.deny("one-way gate permits only an exact allow-once choice", now)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	g.facts, err = gatefacts.DiscoverForCall(ctx, g.scope.policy, g.facts, g.scope.factScope())
	if err != nil {
		return g.deny("repository facts changed or became unreadable; retry the tool", now)
	}
	_, fingerprint, err := actiongate.Fingerprint(g.scope.policy, g.identity.Actor, g.scope.membership, g.facts)
	if err != nil || fingerprint != g.request.Fingerprint {
		return g.deny("one-way policy or repository changed; retry the tool", now)
	}
	auth, err := g.scope.Store().ResolveOwnerPrivate(g.request.ID, g.identity.ToolCallID, now)
	if err != nil {
		return g.deny("owner decision could not be verified", now)
	}
	if auth.Decision != gate.Allow {
		return true, false, auth.Reason
	}
	return true, true, auth.Reason
}

func (g *gateApproval) cancelExecution(now time.Time) {
	if err := completeHarnessTool(g.scope.Store(), g.identity, false, false, true, now); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate outcome cancellation: %v\n", err)
	}
}

func (g *gateApproval) nativeResult(succeeded bool, now time.Time) {
	if err := completeHarnessTool(g.scope.Store(), g.identity, succeeded, false, false, now); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate tool completion: %v\n", err)
	}
}
