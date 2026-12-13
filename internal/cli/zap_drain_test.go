//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found the fence blocked the local presence refresh for the receiver.
func TestRegisteredDrainPresence(t *testing.T) {
	for _, turn := range []bool{false, true} {
		root, _ := probeZapRoot(t)
		if err := runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--body", "hello"}); err != nil {
			t.Fatal(err)
		}
		args := []string{"--root", root, "--me", "bob"}
		if turn {
			args = append(args, "--for-turn")
		}
		if err := runDrain(args); err != nil {
			t.Fatal(err)
		}
		if _, err := presence.Read(root, "bob"); err != nil {
			t.Errorf("for-turn=%v: %v", turn, err)
		}
	}
}

// Review found gate, fence and lease failures returned generic error status.
func TestSlotRefusalExitCodes(t *testing.T) {
	root, c := probeZapRoot(t)
	check := func(name string, err error) {
		if GetExitCode(err) != ExitActionRequired {
			t.Errorf("%s: exit %d, %v", name, GetExitCode(err), err)
		}
	}
	_, err := fsq.WriteStateFile(root, filepath.Join("agents", "bob", "inbox", "new", "mail"), nil, 0600)
	check("fence", err)
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	check("swarm", runSwarmBridge([]string{"--root", root, "--me", "bob", "--team", "demo"}))
	for _, path := range []string{filepath.Join(c, "gate"), zapgate.BindingPath(root)} {
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		h, err := admitZapGate(root)
		h.Release()
		check(path, err)
	}
}
