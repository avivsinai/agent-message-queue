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
	request  actiongate.Request
}

func openGateApproval(home string, in permissionInput, name string, req dialog.Request, now time.Time) (*gateApproval, error) {
	// A PermissionRequest runs for many reasons unrelated to this gate. Do not
	// make its legacy behavior depend on actiongate roots or queue pins.
	policy, err := gateconfig.ForHook(home)
	if err != nil || !policy.Enabled {
		return nil, nil
	}
	facts := gate.Facts{Session: in.SessionID, Harness: harnessClaude, Cwd: in.Cwd,
		OwnerChannel: "terminal", ToolName: in.ToolName, ToolInput: in.ToolInput}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	repository, err := gatefacts.Discover(ctx, in.Cwd)
	if err != nil {
		return nil, err
	}
	facts.Repository = repository
	match, _ := gate.Decide(policy, facts)
	if match.Decision == gate.Allow {
		return nil, nil
	}
	scope, err := openGateScope(home, in.SessionID)
	if err != nil {
		return nil, err
	}
	if scope.readErr != nil {
		scope.Close()
		return nil, scope.readErr
	}
	g := &gateApproval{
		scope: scope, binding: name, facts: facts,
		identity: actiongate.ToolIdentity{Actor: scope.actor, Session: in.SessionID, Harness: harnessClaude,
			ToolName: in.ToolName, ToolCallID: in.ToolUseID, Input: in.ToolInput},
	}
	if scope.Store() == nil {
		scope.Close()
		return nil, nil
	}
	request, pending, err := scope.Store().PendingDialog(g.identity, now)
	if err != nil {
		scope.Close()
		return nil, err
	}
	if !pending {
		scope.Close()
		return nil, fmt.Errorf("one-way call has no pending approval reservation")
	}
	g.identity.ToolCallID = request.ToolCallID
	g.request = request
	if name != "" && request.Status != actiongate.Expired {
		if err := scope.verifyBinding(name, in.SessionID); err != nil {
			scope.Close()
			return nil, err
		}
		request, err = scope.Store().BindTool(g.identity, name, req, now)
		if err != nil {
			scope.Close()
			return nil, err
		}
		g.request = request
	}
	return g, nil
}

func (g *gateApproval) Close() { g.scope.Close() }

func (g *gateApproval) deny(reason string, now time.Time) (bool, bool, string) {
	if err := g.scope.Store().DenyTool(g.request.ID, g.identity.ToolCallID, reason, now); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate denial: %v\n", err)
		return true, false, "approval state unavailable"
	}
	return true, false, reason
}

// answer consumes the already-resolved dialog. handled is false only when the
// gate is now disabled, so the receiver's ordinary permission choice stands.
func (g *gateApproval) answer(opt dialog.Option, now time.Time) (handled, allowed bool, reason string) {
	if g.request.StatusAt(now) == actiongate.Expired {
		return g.deny("one-way approval expired; retry the tool", now)
	}
	if opt.Deny {
		auth, err := g.scope.Store().ResolveOwner(g.request.ID, g.identity.ToolCallID, now)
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
	repository, err := gatefacts.Discover(ctx, g.facts.Cwd)
	if err != nil {
		return g.deny("repository facts changed or became unreadable; retry the tool", now)
	}
	g.facts.Repository = repository
	_, fingerprint, err := actiongate.Fingerprint(g.scope.policy, g.identity.Actor, g.scope.membership, g.facts)
	if err != nil || fingerprint != g.request.Fingerprint {
		return g.deny("one-way policy or repository changed; retry the tool", now)
	}
	auth, err := g.scope.Store().ResolveOwner(g.request.ID, g.identity.ToolCallID, now)
	if err != nil {
		return g.deny("owner decision could not be verified", now)
	}
	if auth.Decision != gate.Allow {
		return true, false, auth.Reason
	}
	return true, true, auth.Reason
}

func (g *gateApproval) nativeResult(succeeded bool, now time.Time) {
	if err := completeHarnessTool(g.scope.Store(), g.identity, succeeded, false, now); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate tool completion: %v\n", err)
	}
}
