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

	// gateHookBudget is the time for one whole pre-tool decision: policy, facts
	// and the approval-state write. It is far inside the installed harness
	// timeout, because a harness that stops the hook discards its answer.
	gateHookBudget = 3800 * time.Millisecond
	// gateHookGrace lets work that saw the budget end return its own refusal.
	// Work that cannot be interrupted, such as a disk flush, gets no more.
	gateHookGrace = 100 * time.Millisecond
	// gateDiscoveryBudget keeps the rest of gateHookBudget for the write.
	gateDiscoveryBudget = 3 * time.Second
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
	return answerGateHook(stdout, func(ctx context.Context, answer func(*gate.Result)) {
		decideGateHook(ctx, home, data, in, err, selfTest, answer)
	})
}

// answerGateHook runs decide and writes its answer, or a refusal if none comes
// inside gateHookBudget. A nil answer writes nothing, which keeps the ordinary
// permission flow of Claude. answerGateHook returns on time even if decide is
// stuck in a call that no context can stop; the process exit then ends decide.
func answerGateHook(stdout io.Writer, decide func(context.Context, func(*gate.Result))) int {
	ctx, cancel := context.WithTimeout(context.Background(), gateHookBudget)
	defer cancel()
	late := time.NewTimer(gateHookBudget + gateHookGrace)
	defer late.Stop()
	answers := make(chan *gate.Result, 1)
	go func() {
		defer close(answers)
		decide(ctx, func(result *gate.Result) { answers <- result })
	}()
	select {
	case result, ok := <-answers:
		if !ok {
			return writeGateDecision(stdout, gate.Result{Decision: gate.Deny, Reason: "the one-way-action gate gave no decision"})
		}
		code := 0
		if result != nil {
			code = writeGateDecision(stdout, *result)
		}
		// Learning and the decision log follow the answer and never change it.
		select {
		case <-answers:
		case <-late.C:
		}
		return code
	case <-late.C:
		return writeGateDecision(stdout, gate.Result{Decision: gate.Deny, Reason: "the one-way-action gate did not finish in time; retry the call"})
	}
}

// decideGateHook calls answer exactly once.
func decideGateHook(ctx context.Context, home string, data []byte, in permissionInput, err error, selfTest bool, answer func(*gate.Result)) {
	var scope *gateScope
	var facts gate.Facts
	matched := false
	logDecision := func(result gate.Result) {
		if !selfTest && ctx.Err() == nil {
			gatelog.Log(home, in.ToolName, result)
		}
	}
	writeDecision := func(result gate.Result) {
		answer(&result)
		if selfTest || ctx.Err() != nil {
			return
		}
		if matched && scope != nil && (result.Decision == gate.Ask || result.Decision == gate.Deny) {
			recordGateLearning(scope, data, result, learningProjectRoot(facts.Repository, in.Cwd))
		}
		logDecision(result)
	}
	if err == nil && (in.ToolName == "" || in.Cwd == "") {
		err = fmt.Errorf("PreToolUse requires tool_name and cwd")
	}
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "invalid_tool_input", Reason: err.Error()}
		writeDecision(result)
		return
	}
	policy, err := gateconfig.ForHook(home)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: "gate policy: " + err.Error()}
		writeDecision(result)
		return
	}
	if !policy.Enabled {
		answer(nil)
		return
	}
	scope, err = openGateScope(home, in.SessionID)
	if err != nil {
		writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate scope: " + err.Error()})
		return
	}
	defer scope.Close()
	scope.ctx = ctx
	if scope.readErr != nil {
		writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate policy: " + scope.readErr.Error()})
		return
	}
	facts, err = gateHookFacts(ctx, in, scope.policy, scope.factScope())
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "repository_facts", Reason: err.Error()}
		writeDecision(result)
		return
	}
	external := gate.PermissionModeExternal(in.PermissionMode)
	if external {
		facts.OwnerChannel = "external"
	}
	scope.refresh()
	if scope.readErr != nil {
		writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate policy: " + scope.readErr.Error()})
		return
	}
	if scope.policy.Enabled && scope.policyRoot != "" && !scope.queue {
		writeDecision(gate.Result{Decision: gate.Deny, Reason: "gate root has no authenticated queue scope"})
		return
	}
	result, _ := gate.Decide(scope.policy, facts)
	matched = true
	if result.PullRequestHeadError != "" {
		writeDecision(result)
		return
	}
	if result.PullRequest != nil {
		facts.PullRequestTarget = result.PullRequest.Target
		facts.PullRequestRepo = result.PullRequest.Repo
		facts.PullRequestHead = result.PullRequest.Head
	}
	if result.Decision == gate.Allow {
		answer(nil)
		logDecision(result)
		return
	}
	if selfTest || result.NoOwnerApproval {
		// A local policy refusal: no approval state, learning question or external notice.
		answer(&result)
		logDecision(result)
		return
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
			writeDecision(gate.Result{Decision: gate.Deny, Reason: "external approval pairing is unavailable"})
			return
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
		answer(nil)
		logDecision(gate.Result{Decision: auth.Decision, Action: auth.Action})
		return
	}
	if auth.Decision == gate.Ask && external {
		writeDecision(requestExternalGate(scope, in, auth, result.Detail, time.Now()))
		return
	}
	if auth.Decision == gate.Ask && in.PermissionMode == "auto" && in.ToolName == "SubagentHandback" {
		writeDecision(denyNoPromptGate(scope, in, auth, time.Now()))
		return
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
	writeDecision(gate.Result{Decision: auth.Decision, Action: auth.Action, Target: auth.Target, Reason: reason})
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

func gateHookFacts(ctx context.Context, in permissionInput, policy gate.Policy, queueScope gatefacts.QueueScope) (gate.Facts, error) {
	ctx, cancel := context.WithTimeout(ctx, gateDiscoveryBudget)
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
