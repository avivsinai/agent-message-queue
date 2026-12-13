//go:build unix

package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// Review found notification preparation created a mailbox before admission.
// Local presence can create the handle directory during pause.
func TestPausedRawWritersLeaveMailboxAbsent(t *testing.T) {
	base, control := probeFamily(t)
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	if _, err := notificationattempt.NewWriter(base, "bob").Prepare([]string{"msg"}, "wake"); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Errorf("notification: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "agents", "bob")); !os.IsNotExist(err) {
		t.Errorf("unexpected mailbox: %v", err)
	}

	if _, err := presence.Update(base, "bob", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Read(base, "bob"); err != nil {
		t.Fatal(err)
	}
}
