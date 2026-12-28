package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/gatelog"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const (
	maxGateHookInput       = 1 << 20
	maxGateCompletionInput = 64 << 20
)

// GateHookSelfTestCapability lets doctor distinguish a read-only self-test
// from an older hook before any canned call can reach approval state.
const GateHookSelfTestCapability = `{"schema":"amq-claude-gate-self-test/v1"}`

// RunGateHook classifies a PreToolUse call and reserves approval state.
// PostToolUse spends success; PostToolUseFailure records a harness-reported
// tool failure, not proof that the shell started or the command had no effect.
// An ordinary allow keeps Claude's permission flow. Ask uses its own
// dialog, which follows the existing PermissionRequest/Buzz path. Only a
// recorded approval can allow a failed retry of the exact same action.
func RunGateHook(home string, stdin io.Reader, stdout io.Writer) int {
	return runGateHook(home, stdin, stdout, false)
}

// RunGateHookSelfTest classifies a call without reading or writing approval
// state. It is the read-only path used by amq doctor through the installed
// executable, not an alternate policy or repository-facts implementation.
func RunGateHookSelfTest(home string, stdin io.Reader, stdout io.Writer) int {
	return runGateHook(home, stdin, stdout, true)
}

func runGateHook(home string, stdin io.Reader, stdout io.Writer, selfTest bool) int {
	// An Edit completion can include the entire original file in tool_response.
	limit := maxGateCompletionInput
	if selfTest {
		limit = maxGateHookInput
	}
	data, err := io.ReadAll(io.LimitReader(stdin, int64(limit)+1))
	var in permissionInput
	if err == nil && len(data) <= limit {
		err = json.Unmarshal(data, &in)
	}
	completion := in.HookEventName == gatePostHookType || in.HookEventName == gateFailureHookType
	if len(data) > maxGateHookInput && (err != nil || !completion) {
		// A failed decode can leave a partial event name or tool identity.
		in = permissionInput{}
		err = fmt.Errorf("tool input exceeds 1 MiB")
	}
	var scope *gateScope
	var facts gate.Facts
	matched := false
	writeDecision := func(result gate.Result) int {
		if matched && !selfTest && scope != nil && (result.Decision == gate.Ask || result.Decision == gate.Deny) {
			recordGateLearning(scope, data, result, learningProjectRoot(facts.Repository, in.Cwd))
		}
		if !selfTest {
			gatelog.Log(home, in.ToolName, result)
		}
		return writeGateDecision(stdout, result)
	}
	if selfTest && in.HookEventName != gateHookType {
		return writeGateDecision(stdout, gate.Result{Decision: gate.Deny, Action: "invalid_tool_input", Reason: "self-test requires PreToolUse"})
	}
	if err == nil && completion {
		return runGateCompletion(home, in, err)
	}
	if in.HookEventName == gateDeniedHookType {
		return runGateDeniedHook(home, data, in)
	}
	if in.HookEventName != "" && in.HookEventName != gateHookType {
		return 0
	}
	if err == nil && (in.ToolName == "" || in.Cwd == "") {
		err = fmt.Errorf("PreToolUse requires tool_name and cwd")
	}
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "invalid_tool_input", Reason: err.Error()}
		return writeDecision(result)
	}
	policy, err := gateconfig.ForHook(home)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: "gate policy: " + err.Error()}
		return writeDecision(result)
	}
	if !policy.Enabled {
		return 0
	}
	scope, err = openGateScope(home, in.SessionID)
	if err != nil {
		return writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate scope: " + err.Error()})
	}
	defer scope.Close()
	if scope.readErr != nil {
		return writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate policy: " + scope.readErr.Error()})
	}
	facts, err = gateHookFacts(in, scope.policy, scope.factScope())
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "repository_facts", Reason: err.Error()}
		return writeDecision(result)
	}
	external := gate.PermissionModeExternal(in.PermissionMode)
	if external {
		facts.OwnerChannel = "external"
	}
	scope.refresh()
	if scope.readErr != nil {
		return writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate policy: " + scope.readErr.Error()})
	}
	if scope.policy.Enabled && scope.policyRoot != "" && !scope.queue {
		return writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate root has no authenticated queue scope"})
	}
	result, _ := gate.Decide(scope.policy, facts)
	matched = true
	if result.PullRequestHeadError != "" {
		return writeDecision(result)
	}
	if result.PullRequest != nil {
		facts.PullRequestTarget = result.PullRequest.Target
		facts.PullRequestRepo = result.PullRequest.Repo
		facts.PullRequestHead = result.PullRequest.Head
	}
	if result.Decision == gate.Allow {
		if !selfTest {
			gatelog.Log(home, in.ToolName, result)
		}
		return 0
	}
	if selfTest {
		return writeGateDecision(stdout, result)
	}
	if result.NoOwnerApproval {
		// A local policy refusal: no approval state, learning question or external notice.
		gatelog.Log(home, in.ToolName, result)
		return writeGateDecision(stdout, result)
	}
	now := time.Now()
	call := actiongate.Call{
		Actor: scope.actor, Policy: scope.policy, Facts: facts, Match: result, ToolCallID: in.ToolUseID,
		PermissionMode: gate.CanonicalPermissionMode(in.PermissionMode),
	}
	var auth actiongate.Authorization
	var authErr error
	if external {
		owner, agent, err := externalMachineIdentity(home)
		if err != nil {
			return writeDecision(gate.Result{Decision: gate.Deny, Reason: "external approval pairing is unavailable"})
		}
		call.OwnerPubKey, call.AgentPubKey = owner, agent
		verifier := externalBindingVerifier(scope, in, externalApprovalVerifier(home, in, result.Detail))
		auth, authErr = scope.Store().PrepareExternal(call, now, verifier)
	} else {
		auth, authErr = actiongate.NewEngine(scope.Store(), scope.actor).Authorize(call, now)
	}
	if authErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate approval state: %v\n", authErr)
	}
	if auth.Decision != gate.Allow && auth.Decision != gate.Ask {
		auth.Decision = gate.Deny
	}
	if auth.Decision == gate.Allow && auth.RequestID == "" {
		gatelog.Log(home, in.ToolName, gate.Result{Decision: auth.Decision, Action: auth.Action})
		return 0
	}
	if auth.Decision == gate.Ask && external {
		return writeDecision(requestExternalGate(scope, in, auth, result.Detail, time.Now()))
	}
	if auth.Decision == gate.Ask && in.PermissionMode == "auto" && in.ToolName == "SubagentHandback" {
		return writeDecision(denyNoPromptGate(scope, in, auth, time.Now()))
	}
	reason := auth.Reason
	if auth.Decision == gate.Ask && result.Reason != "" {
		reason = result.Reason
	}
	if external && auth.Decision == gate.Deny && auth.RequestID != "" && auth.AttemptID != "" {
		recordExternalRefusal(in, auth, now)
	}
	if reason == "" {
		if auth.Decision == gate.Ask {
			reason = "one-way owner approval required"
		} else {
			reason = "approval state unavailable"
		}
	}
	return writeDecision(gate.Result{Decision: auth.Decision, Action: auth.Action, Target: auth.Target, Reason: reason})
}

// denyNoPromptGate closes a request for the one tool that auto mode runs
// without a prompt although the hook asks. The approval store refuses the
// permission modes. It creates no external dialog and no retry approval.
func denyNoPromptGate(scope *gateScope, in permissionInput, auth actiongate.Authorization, now time.Time) gate.Result {
	result := gate.Result{Decision: gate.Deny, Action: auth.Action, Target: auth.Target,
		Reason: "one-way action blocked: in auto mode Claude Code runs SubagentHandback without a permission prompt"}
	if err := scope.Store().DenyTool(auth.RequestID, in.ToolUseID, result.Reason, now); err != nil {
		result.Reason = "approval state unavailable"
	}
	return result
}

func recordExternalRefusal(in permissionInput, auth actiongate.Authorization, now time.Time) {
	name, err := (permissionHook{}).dialogName(in)
	if err != nil {
		return
	}
	dir, err := dialog.DirFor(name)
	if err != nil {
		return
	}
	if err := dialog.RecordExternalRefusal(dir, dialog.ExternalRefusal{
		Request: auth.RequestID, Attempt: auth.AttemptID, Reason: gate.Redact(auth.Reason), At: now.UTC(),
	}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "external approval refusal notice: %v\n", err)
	}
}

func gateHookFacts(in permissionInput, policy gate.Policy, queueScope gatefacts.QueueScope) (gate.Facts, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	facts := gate.Facts{
		Session: in.SessionID, Harness: harnessClaude, Cwd: in.Cwd,
		// The channel comes from the hook, never from tool_input.
		OwnerChannel: "terminal", ToolName: in.ToolName, ToolInput: in.ToolInput,
	}
	return gatefacts.DiscoverForCall(ctx, policy, facts, queueScope)
}

func writeGateDecision(stdout io.Writer, result gate.Result) int {
	result.Target = gate.Redact(result.Target)
	result.Reason = gate.Redact(result.Reason)
	var output struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      string `json:"permissionDecision"`
			Reason        string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	output.HookSpecificOutput.HookEventName = gateHookType
	output.HookSpecificOutput.Decision = result.Decision
	output.HookSpecificOutput.Reason = result.Reason
	data, err := json.Marshal(output)
	if err == nil {
		data = append(data, '\n')
		_, err = stdout.Write(data)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate hook output: %v\n", err)
		return 2 // a missing denial must not silently become an allow
	}
	return 0
}
