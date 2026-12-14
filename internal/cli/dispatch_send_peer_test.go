package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestDispatchMovePreflightsOldOwnerBeforeReplacement(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first", "second")
	setPeerSender(t, root, "lead")
	dispatchResult(t, root, dispatchTool, "assign", "item", "--me", "lead", "--to", "first", "--body", "Build", "--tracker", "none")
	writePeerTestRules(t, root, config.SendPeers{"first": {"second"}})
	before, err := os.ReadDir(fsq.AgentInboxNew(root, "first"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "item", "--me", "lead", "--to", "second", "--reason", "rebalance", "--tracker", "none", "--root", root, "--json"}, dispatchTool, syncSharedPR)
	})
	if err == nil || !strings.Contains(err.Error(), "send refused") {
		t.Fatalf("move refusal = %v", err)
	}
	second, readErr := os.ReadDir(fsq.AgentInboxNew(root, "second"))
	if readErr != nil || len(second) != 0 {
		t.Fatalf("replacement was delivered before refusal: entries=%d err=%v", len(second), readErr)
	}
	first, readErr := os.ReadDir(fsq.AgentInboxNew(root, "first"))
	if readErr != nil || len(first) != len(before) {
		t.Fatalf("old owner changed: before=%d after=%d err=%v", len(before), len(first), readErr)
	}
}

func TestDispatchLandPreflightsFinishBeforeMerge(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "builder", "reviewer")
	setPeerSender(t, root, "lead")
	assigned := dispatchResult(t, root, dispatchTool, "assign", "item", "--me", "lead", "--to", "builder", "--body", "Build", "--tracker", "none")
	setPeerSender(t, root, "reviewer")
	runSendJSONForTest(t, "--root", root, "--me", "reviewer", "--to", "builder", "--thread", assigned.Thread, "--kind", "review_response", "--body", "GO "+landingTestHead, "--json")
	writePeerTestRules(t, root, config.SendPeers{"builder": {"reviewer"}})
	setPeerSender(t, root, "lead")
	forge := landingTestForge{state: "OPEN"}
	before, err := os.ReadDir(fsq.AgentInboxNew(root, "builder"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"land", "item", "--me", "lead", "--root", root, "--pr", "7", "--head", landingTestHead, "--tracker", "none", "--json"}, forge.run, syncSharedPR)
	})
	if err == nil || !strings.Contains(err.Error(), "send refused") {
		t.Fatalf("land refusal = %v", err)
	}
	if forge.state != "OPEN" || len(forge.steps) != 0 {
		t.Fatalf("merge happened before finish authorization: state=%s steps=%v", forge.state, forge.steps)
	}
	after, readErr := os.ReadDir(fsq.AgentInboxNew(root, "builder"))
	if readErr != nil || len(after) != len(before) {
		t.Fatalf("builder inbox changed: before=%d after=%d err=%v", len(before), len(after), readErr)
	}
}
