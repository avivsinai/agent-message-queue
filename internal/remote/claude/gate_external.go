package claude

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

const externalApprovalHelp = "docs/one-way-actions.md#external-approval"

func externalMachineIdentity(home string) (owner, agent string, err error) {
	root := amqhome.Under(home)
	agents, err := machinecred.Agents(root)
	if err != nil {
		return "", "", err
	}
	if len(agents) != 1 {
		return "", "", fmt.Errorf("external approval requires exactly one enrolled machine identity")
	}
	credential, err := machinecred.Load(root, agents[0])
	if err != nil {
		return "", "", err
	}
	return credential.Tag.OwnerPubKey, agents[0], nil
}

func externalBindingVerifier(scope *gateScope, in permissionInput, verify actiongate.ExternalApprovalVerifier) actiongate.ExternalApprovalVerifier {
	return func(request actiongate.Request, opened dialog.Request, signed buzzevent.Event, received, now time.Time) error {
		name, err := (permissionHook{}).dialogName(in)
		if err != nil || name == "" || name != request.DialogBinding {
			return fmt.Errorf("external approval binding does not match this session")
		}
		if err := scope.verifyBinding(name, in.SessionID); err != nil {
			return fmt.Errorf("external approval binding does not match this seat")
		}
		bound, err := binding.ReadNamed(name)
		if err != nil || !bound.SameSession(binding.Binding{Harness: request.Harness, HarnessSession: request.HarnessSession}) {
			return fmt.Errorf("external approval binding does not match this harness session")
		}
		return verify(request, opened, signed, received, now)
	}
}

func externalActionText(in permissionInput, detail string) (string, bool) {
	text, complete := dialogText(in.ToolName, in.Cwd, in.ToolInput)
	return withGateDetail(text, detail), complete
}

func externalApprovalVerifier(home string, in permissionInput, detail string) actiongate.ExternalApprovalVerifier {
	root := amqhome.Under(home)
	return func(request actiongate.Request, dialogRequest dialog.Request, event buzzevent.Event, receivedAt, now time.Time) error {
		if event.PubKey != request.OwnerPubKey {
			return fmt.Errorf("owner does not match the pinned request")
		}
		credential, err := machinecred.Load(root, request.AgentPubKey)
		if err != nil {
			return fmt.Errorf("paired machine credential is unavailable")
		}
		if credential.Tag.OwnerPubKey != request.OwnerPubKey || credential.Key.PublicKeyHex() != request.AgentPubKey {
			return fmt.Errorf("owner or agent does not match the pinned pairing")
		}
		for _, at := range []time.Time{event.CreatedAtTime(), receivedAt, now} {
			if err := credential.Tag.Window(at.Unix()); err != nil {
				return fmt.Errorf("pairing expired: %w", err)
			}
		}
		text, complete := externalActionText(in, detail)
		text = pullRequestApprovalText(text, request)
		if !complete || event.Content != dialog.ExternalCommandText(dialogRequest, text) {
			return fmt.Errorf("signed action differs from the current tool input")
		}
		return nil
	}
}

// requestExternalGate publishes a signed-owner request without waiting. The
// original call stays denied and pending; only a later exact retry may execute.
func requestExternalGate(scope *gateScope, in permissionInput, auth actiongate.Authorization, detail string, now time.Time) gate.Result {
	result := gate.Result{Decision: gate.Deny, Action: auth.Action, Target: auth.Target,
		Reason: "denied; approval requested; wait for the approval notice, then retry the exact same command; do not change it; help: " + externalApprovalHelp}
	deny := func(reason string) gate.Result {
		result.Reason = reason
		if auth.RequestID == "" || in.ToolUseID == "" {
			result.Reason = "approval state unavailable"
			return result
		}
		if err := scope.Store().DenyTool(auth.RequestID, in.ToolUseID, reason, now); err != nil {
			result.Reason = "approval state unavailable"
		}
		return result
	}
	if auth.RequestID == "" || auth.ExpiresAt.IsZero() || !auth.ExpiresAt.After(now) {
		return deny("external approval request is invalid or expired")
	}
	name, err := (permissionHook{}).dialogName(in)
	if err != nil || name == "" {
		return deny("external approval has no verified session binding")
	}
	if err := scope.verifyBinding(name, in.SessionID); err != nil {
		return deny("external approval binding does not match this session")
	}
	bound, err := binding.ReadNamed(name)
	if err != nil {
		return deny("external approval binding does not match this session")
	}
	if scope.queue && bound.Mailbox() && bound.Harness == harnessClaude && in.SessionID != "" &&
		!bound.SameSession(binding.Binding{Harness: harnessClaude, HarnessSession: in.SessionID}) {
		if holder := claudeAncestor(hookAncestors(), in.SessionID); holder.PID > 0 && bound.Holder == holder {
			updated := bound
			updated.HarnessSession = in.SessionID
			if filepath.IsAbs(in.TranscriptPath) {
				updated.Transcript = filepath.Clean(in.TranscriptPath)
			}
			if _, _, err := binding.Replace(bound, updated); err == nil {
				if refreshed, err := binding.ReadNamed(name); err == nil {
					bound = refreshed
				}
			}
		}
	}
	if !bound.SameSession(binding.Binding{Harness: harnessClaude, HarnessSession: in.SessionID}) {
		return deny("external approval binding does not match this session")
	}
	if bound.NativeWithoutQueue() {
		result.Reason = "denied; approval requested; after owner approval, retry the exact same command; do not change it; help: " + externalApprovalHelp
	}
	current, err := scope.Store().View(auth.RequestID, now)
	if err != nil {
		return deny("external approval state is unavailable")
	}
	if current.DialogID != "" {
		return result
	}
	text, complete := externalActionText(in, detail)
	if !complete {
		return deny("external approval cannot show the complete action")
	}
	req := dialog.Request{
		ID: dialog.NewID(), Harness: harnessClaude, Session: in.SessionID, Tool: in.ToolName, Kind: dialog.HistoryKindPermission,
		Options: []dialog.Option{
			{N: 1, Label: "Allow once", Value: valueAllow, Scope: dialog.ScopeOnce},
			{N: 2, Label: "Deny", Value: valueDeny, Deny: true, Scope: dialog.ScopeOnce},
		},
		OpenedAt: now.UTC(), ExpiresAt: auth.ExpiresAt.UTC(), PID: 0,
		Complete: true, ApprovalRequest: auth.RequestID, ToolCallID: in.ToolUseID,
	}
	text = pullRequestApprovalText(text, current)
	req.Text = dialog.ExternalCommandText(req, text)
	if len(req.Text) > maxDialogText {
		return deny("external approval action is too long to show completely")
	}
	dir, err := dialog.DirFor(name)
	if err != nil {
		return deny("external approval dialog is unavailable")
	}
	if err := dialog.Open(dir, req); err != nil {
		return deny("external approval dialog could not be opened")
	}
	if err := scope.Store().BindDialog(auth.RequestID, in.ToolUseID, name, req, in.ToolInput, now); err != nil {
		_, _ = dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeExpired, By: dialog.ByTimeout, At: now.UTC()})
		return deny("external approval dialog could not be bound")
	}
	return result
}
