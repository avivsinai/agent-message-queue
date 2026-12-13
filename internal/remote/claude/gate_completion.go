package claude

import (
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
)

// runGateCompletion consumes only harness post-tool events. It finishes a
// reservation made under the pre-tool policy, even if the policy was changed
// while the tool ran. This path never creates a new execution.
func runGateCompletion(home string, in permissionInput, decodeErr error) int {
	if decodeErr == nil && (in.SessionID == "" || in.ToolName == "" || in.ToolUseID == "" || len(in.ToolInput) == 0) {
		decodeErr = fmt.Errorf("post-tool completion requires session_id, tool_use_id, tool_name and tool_input")
	}
	if decodeErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate completion input: %v\n", decodeErr)
		return 1
	}
	scope, err := openGateScope(home, in.SessionID)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate completion scope: %v\n", err)
		return 1
	}
	defer scope.Close()
	store := scope.Store()
	if store == nil {
		// An ordinary native session without an AMQ home cannot have a gate
		// reservation. Do not create one for an unrelated tool result.
		return 0
	}
	identity := actiongate.ToolIdentity{Actor: scope.actor, Session: in.SessionID,
		Harness: harnessClaude, ToolName: in.ToolName, ToolCallID: in.ToolUseID, Input: in.ToolInput}
	if err := completeHarnessTool(store, identity, in.HookEventName == gatePostHookType,
		in.HookEventName == gateFailureHookType, in.HookEventName == gateFailureHookType && in.IsInterrupt, time.Now()); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gate completion: %v\n", err)
		return 1
	}
	return 0
}

// completeHarnessTool keeps native transcript evidence distinct from the
// harness's post-tool events. In particular, a transcript error neither
// proves a started execution nor releases an already-approved call for retry.
func completeHarnessTool(store *actiongate.Store, identity actiongate.ToolIdentity, succeeded, startedFailure, interrupted bool, now time.Time) error {
	var (
		done bool
		err  error
	)
	switch {
	case succeeded && (startedFailure || interrupted):
		return fmt.Errorf("conflicting tool completion evidence")
	case interrupted:
		done, err = store.CancelNativeTool(identity, now)
	case startedFailure:
		done, err = store.FailStartedNativeTool(identity, now)
	default:
		done, err = store.CompleteNativeTool(identity, succeeded, now)
	}
	if err != nil || done || interrupted || !succeeded && !startedFailure {
		return err
	}
	_, err = store.FinishTool(identity, succeeded, now)
	return err
}
