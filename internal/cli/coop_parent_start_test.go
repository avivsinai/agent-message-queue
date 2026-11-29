//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestCoopParentStartPrintsParentToken(t *testing.T) {
	holder, err := launch.HolderOf(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := captureStdout(t, func() error { return runCoop([]string{"parent-start", "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal([]byte(stdout), &got); err != nil || got != holder.ProcessStart {
		t.Fatalf("parent start token = %q, error %v", stdout, err)
	}
}
