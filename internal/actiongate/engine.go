package actiongate

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

// Engine composes pure policy results with approval state. It does not read
// policy, discover repositories, or create owner decisions.
type Engine struct {
	store *Store
	actor string
}

func NewEngine(store *Store, actor string) *Engine {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = NativeActor
	}
	return &Engine{store: store, actor: actor}
}

func ordinary(result gate.Result) Authorization {
	return Authorization{Decision: result.Decision, Action: result.Action, Target: result.Target, Reason: result.Reason}
}

func (e *Engine) Authorize(call Call, now time.Time) (Authorization, error) {
	call.Actor = e.actor
	if !call.Policy.Enabled || call.Match.Decision == gate.Allow {
		return ordinary(call.Match), nil
	}
	if call.Match.NoOwnerApproval {
		return e.store.denyInvalid(call, now)
	}
	if e.store != nil && call.Match.Action != "" && (call.Match.Decision == gate.Ask || call.Match.Decision == gate.Deny) {
		if _, _, _, err := fingerprintParts(call.Policy, call.Actor, e.store.scope, call.Facts); err == nil && validID(call.ToolCallID) {
			return e.store.Prepare(call, now)
		}
	}
	return e.store.denyInvalid(call, now)
}

func fallbackIdentity(value string) string {
	if validID(value) {
		return value
	}
	return "unknown"
}

func (s *Store) denyInvalid(call Call, now time.Time) (Authorization, error) {
	if s == nil {
		return denied("approval state unavailable")
	}
	if now.IsZero() {
		return denied("invalid tool-call metadata")
	}
	id, err := newID()
	if err != nil {
		return Authorization{Decision: gate.Deny, Reason: "approval state unavailable"}, err
	}
	attempt, err := newAttemptID()
	if err != nil {
		return Authorization{Decision: gate.Deny, Reason: "approval state unavailable"}, err
	}
	policy, policyErr := call.Policy.Normalize()
	if policyErr != nil {
		policy = gate.Policy{ApprovalTTLSeconds: 3600}
	}
	encodedPolicy, _ := json.Marshal(policy)
	revision := hex.EncodeToString(sum(encodedPolicy))
	rawInput := call.Facts.ToolInput
	if len(rawInput) > maxToolInputBytes {
		rawInput = rawInput[:maxToolInputBytes]
	}
	fp := hex.EncodeToString(sum([]byte("amq-actiongate/invalid-step-v1\x00" + string(rawInput))))
	toolDigest, err := toolDigestFor(call.Facts.ToolName, call.Facts.ToolInput)
	if err != nil {
		toolDigest = hex.EncodeToString(sum([]byte("amq-actiongate/invalid-tool-v1\x00" + call.Facts.ToolName + "\x00" + string(rawInput))))
	}
	action := call.Match.Action
	if action == "" {
		action = "invalid_tool_call"
	}
	target := boundedSummary(call.Match.Target)
	r := Request{ID: id, Attempt: attempt, Fingerprint: fp, ToolName: fallbackIdentity(call.Facts.ToolName), ToolDigest: toolDigest, PolicyRevision: revision,
		Actor: fallbackIdentity(call.Actor), BaseRoot: s.scope.BaseRoot, QueueSession: s.scope.QueueSession,
		HarnessSession: fallbackIdentity(call.Facts.Session), Harness: fallbackIdentity(call.Facts.Harness),
		Action: action, Target: target, Status: Denied, ToolCallID: fallbackIdentity(call.ToolCallID), PermissionMode: call.PermissionMode,
		RequestedAt: now.UTC(), DecidedAt: at(now), ExpiresAt: now.Add(time.Duration(policy.ApprovalTTLSeconds) * time.Second).UTC()}
	result := Authorization{Decision: gate.Deny, Action: action, Target: target, Reason: call.Match.Reason,
		RequestID: id, AttemptID: attempt, Fingerprint: fp, ExpiresAt: r.ExpiresAt}
	if result.Reason == "" {
		result.Reason = "invalid one-way tool-call metadata"
	}
	err = s.transaction(now, func(state *State) error {
		state.Requests[id] = r
		appendAttempt(state, r, r.ToolCallID, now, gate.Deny, "invalid one-way tool-call metadata", "", attempt)
		return nil
	})
	if err != nil {
		return Authorization{Decision: gate.Deny, Action: action, Target: target, Reason: "approval state unavailable"},
			fmt.Errorf("record denied tool call: %w", err)
	}
	return result, nil
}
