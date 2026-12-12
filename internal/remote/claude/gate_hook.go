package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/gatelog"
)

const maxGateHookInput = 1 << 20

// RunGateHook classifies a PreToolUse call. Allow means no gate decision,
// so Claude keeps its ordinary permission flow. Ask forces Claude's own
// dialog, which can then use the existing PermissionRequest/Buzz path.
func RunGateHook(home string, stdin io.Reader, stdout io.Writer) int {
	data, err := io.ReadAll(io.LimitReader(stdin, maxGateHookInput+1))
	if err == nil && len(data) > maxGateHookInput {
		err = fmt.Errorf("tool input exceeds 1 MiB")
	}
	var in permissionInput
	if err == nil {
		err = json.Unmarshal(data, &in)
	}
	if in.HookEventName != "" && in.HookEventName != gateHookType {
		return 0
	}
	if err == nil && (in.ToolName == "" || in.Cwd == "") {
		err = fmt.Errorf("PreToolUse requires tool_name and cwd")
	}
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "invalid_tool_input", Reason: err.Error()}
		gatelog.Log(home, in.ToolName, result)
		return writeGateDecision(stdout, result)
	}
	policy, err := gateconfig.ForHook(home)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: "gate policy: " + err.Error()}
		gatelog.Log(home, in.ToolName, result)
		return writeGateDecision(stdout, result)
	}
	if !policy.Enabled {
		gatelog.Log(home, in.ToolName, gate.Result{Decision: gate.Allow})
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	repository, err := gatefacts.Discover(ctx, in.Cwd)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "repository_facts", Reason: err.Error()}
		gatelog.Log(home, in.ToolName, result)
		return writeGateDecision(stdout, result)
	}
	result, _ := gate.Decide(policy, gate.Facts{
		Session: in.SessionID, Harness: harnessClaude, Cwd: in.Cwd,
		// Claude's own terminal dialog is the owner channel. Buzz, when
		// available, mirrors that dialog; neither reads agent approval text.
		OwnerChannel: "terminal", ToolName: in.ToolName, ToolInput: in.ToolInput, Repository: repository,
	})
	gatelog.Log(home, in.ToolName, result)
	if result.Decision == gate.Allow {
		return 0
	}
	return writeGateDecision(stdout, result)
}

func writeGateDecision(stdout io.Writer, result gate.Result) int {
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
