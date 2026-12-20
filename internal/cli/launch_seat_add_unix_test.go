//go:build !windows

package cli

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func stopSeatAddFakeTerminalProcesses(t *testing.T, path string) {
	t.Helper()
	binDir := filepath.Dir(path)
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		output, _ := exec.Command("pgrep", "-f", binDir).Output()
		for _, line := range strings.Fields(string(output)) {
			var pid int
			if _, err := fmt.Sscanf(line, "%d", &pid); err == nil && pid > 1 {
				_ = syscall.Kill(pid, signal)
			}
		}
		if signal == syscall.SIGTERM {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func waitForSeatAddConversation(t *testing.T, root *fsq.DeliveryRoot, handle string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conversation, err := launch.LoadConversation(root, handle)
		if err == nil && conversation.State == launch.CaptureReady && conversation.Identity.ID != "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	conversation, err := launch.LoadConversation(root, handle)
	ticket, ticketErr := launch.LoadExecutionTicket(root, handle)
	t.Fatalf("conversation = %+v, %v; ticket=%+v, %v", conversation, err, ticket, ticketErr)
}
