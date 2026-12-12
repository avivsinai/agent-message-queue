package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestThreadSettleByOwnerChat(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, envMe, "", false)
	root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
	question := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--subject", "Which path?", "--body", "Use the existing path?", "--json")
	chat := runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "alpha",
		"--thread", "terminal-chat", "--kind", "status", "--body", "Use the existing path.", "--json")

	stdout, stderr := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", reservedHumanHandle,
			"--requester", "alpha", "--thread", "choose", "--superseded-by", chat["id"].(string),
			"--reason", "answered in the terminal", "--json"})
	})
	if stderr != "" {
		t.Fatalf("settle stderr: %s", stderr)
	}
	var result threadSettleResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("settle output: %v\n%s", err, stdout)
	}
	if len(result.Settled) != 1 || result.Settled[0].Count != 1 || result.Settled[0].MessageID == "" ||
		len(result.Settled[0].OpenerIDs) != 1 || result.Settled[0].OpenerIDs[0] != question["id"] {
		t.Fatalf("settled result = %+v", result)
	}
	marker, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), result.Settled[0].MessageID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if marker.Header.Context["settled_in_chat"] != chat["id"] || marker.Header.Context["settled_for"] != "alpha" {
		t.Fatalf("chat settlement context = %#v", marker.Header.Context)
	}
	if _, replacement := marker.Header.Context["superseded_by"]; replacement {
		t.Fatalf("chat message became a request replacement: %#v", marker.Header.Context)
	}

	stdout, stderr = captureOutput(t, func() error {
		return runThread([]string{"open", "--root", root, "--json"})
	})
	var open threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &open); err != nil {
		t.Fatal(err)
	}
	if stderr != "" || len(open.Obligations) != 0 {
		t.Fatalf("question remains open: %s; stderr: %s", stdout, stderr)
	}
}
