//go:build unix

package cli

import (
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestPictureRollbackAfterMessageWrites(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failDir   func(string) string
		wantInbox bool
	}{
		{"inbox", func(root string) string { return fsq.AgentInboxNew(root, reservedHumanHandle) }, false},
		{"outbox", func(root string) string { return fsq.AgentOutboxSent(root, "alice") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
			path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
			blocked := tc.failDir(root)
			if err := os.Chmod(blocked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
			err := runSend([]string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
				"--kind", "question", "--body", "Pick", "--picture", path})
			if err == nil && !tc.wantInbox {
				t.Fatal("inbox send succeeded despite blocked message write")
			}
			entries, readErr := os.ReadDir(fsq.AgentRemoteFiles(root, "alice"))
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("stored pictures after rollback = %v, err=%v", entries, readErr)
			}
			inboxEntries, readErr := os.ReadDir(fsq.AgentInboxNew(root, reservedHumanHandle))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantInbox != (len(inboxEntries) == 1) {
				t.Fatalf("inbox entries = %v, want delivered=%t", inboxEntries, tc.wantInbox)
			}
		})
	}
}
