package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
)

func TestDispatchFinishIgnoresClosedForeignTodo(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "builder", "peer")
	assigned := dispatchResult(t, root, dispatchTool, "assign", "work-123", "--me", "lead", "--to", "builder", "--body", "Build", "--tracker", "none")
	foreign := runSendJSONForTest(t, "--root", root, "--me", "peer", "--to", "builder", "--thread", assigned.Thread, "--kind", "todo", "--body", "Unrelated request", "--json")["id"].(string)
	finish := func() (string, error) {
		out, _, err := captureEnvOutput(t, func() error {
			return dispatchWithTools([]string{"finish", "work-123", "--me", "lead", "--root", root, "--disposition", "withdrawn", "--reason", "Duplicate", "--tracker", "none", "--json"}, dispatchTool, syncSharedPR)
		})
		return out, err
	}
	_, err := finish()
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "conflicting request") {
		t.Fatalf("open foreign todo refusal = %v, want conflict", err)
	}
	if !strings.Contains(err.Error(), "amq reply --me peer --id "+foreign+" --kind status --labels closed --notify wake") {
		t.Errorf("open foreign todo refusal lacks requester close remedy: %v", err)
	}
	if err := runReply([]string{"--root", root, "--me", "peer", "--id", foreign, "--kind", "status", "--labels", "closed", "--notify", "wake", "--body", "Closed"}); err != nil {
		t.Fatal(err)
	}
	out, err := finish()
	if err != nil {
		t.Fatalf("closed foreign todo blocked finish: %v", err)
	}
	var result dispatch.Result
	if json.Unmarshal([]byte(out), &result) != nil || !result.BusClosed || result.Opener != assigned.Opener {
		t.Fatalf("finish result = %s, want original assignment closed", out)
	}
}
