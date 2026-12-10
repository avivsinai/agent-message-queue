package instruction

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestOwnerEvidenceLockSerializesCommits(t *testing.T) {
	f := newOwnerFixture(t, format.KindEvent, "fixture")
	started := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- WithOwnerEvidenceLock(f.root, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	secondDone := make(chan error, 1)
	go func() { secondDone <- WithOwnerEvidenceLock(f.root, func() error { return nil }) }()
	select {
	case err := <-secondDone:
		if err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("concurrent commit error = %v, want a busy refusal", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second commit was not refused while the first held the lock")
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	info, err := f.root.Stat("agents/" + thread.HumanHandle + "/.instruction-capture.lock")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("lock mode = %o, want 600", got)
	}
}
