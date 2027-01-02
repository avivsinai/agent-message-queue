//go:build darwin || linux

package cli

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Exact-candidate review regression: participant folders must be watched even
// when no user mailbox changes during an A-to-B answer.
func TestOwnerFollowWatchDirsIncludeRequestParticipants(t *testing.T) {
	payments, _ := requestBetweenAgents(t)
	roots, err := thread.ProjectRoots(filepath.Dir(payments))
	if err != nil {
		t.Fatal(err)
	}
	found := ownerask.Open(roots, time.Time{}, nil)
	dirs := ownerFollowWatchDirs(found, roots)
	for _, want := range []string{fsq.AgentInboxNew(payments, "alice"), fsq.AgentOutboxSent(payments, "bob")} {
		if !slices.Contains(dirs, want) {
			t.Errorf("watch dirs do not contain %s: %v", want, dirs)
		}
	}
}

// Exact-candidate review regression: a request between two agents closes
// through the recipient's sent answer and the requester's inbox, not user mail.
func TestOwnerWatchPrintsARequestResultFromRecipientOutbox(t *testing.T) {
	payments, requestID := requestBetweenAgents(t)
	next := startOwnerWatch(t, filepath.Dir(payments), 0, time.Hour, time.Hour)
	if first := next(); first.Event != "snapshot" || first.Open != 0 || first.Followed != 0 {
		t.Fatalf("first line = %+v", first)
	}
	time.Sleep(250 * time.Millisecond) // let startup directory events drain
	stdout, _ := captureOutput(t, func() error {
		return runReply([]string{"--root", payments, "--me", "bob", "--id", requestID, "--kind", "answer", "--body", "done", "--json"})
	})
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("reply output %q: %v", stdout, err)
	}
	if line := next(); line.Event != "followed" || line.Followed != 1 || len(line.Follows) != 1 || line.Follows[0].Result == nil || line.Follows[0].Result.ID != result["id"] {
		t.Fatalf("line = %+v", line)
	}
}

func requestBetweenAgents(t *testing.T) (string, string) {
	t.Helper()
	payments := ownerListSession(t)
	ensureSendSessionAgent(t, payments, "alice")
	ensureSendSessionAgent(t, payments, "bob")
	request := runSendJSONForTest(t, "--root", payments, "--me", "alice", "--to", "bob", "--kind", "question", "--subject", "Ship the fix", "--body", "Please do it.", "--json")
	requestID := request["id"].(string)
	runOwnerFollowJSON(t, "follow", "--root", payments, "--me", "builder", "--json", requestID)
	return payments, requestID
}
