//go:build darwin || linux

package zaptx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestRecoverDestinationAbortRemovesReceivedCopy(t *testing.T) {
	root := t.TempDir()
	control := filepath.Join(t.TempDir(), "control")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, control, "demo", "b"); err != nil {
		t.Fatal(err)
	}
	tx := strings.Repeat("1", 32)
	local := Begin{Env: "demo", Role: Destination, SrcSlot: "a", DstSlot: "b", Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	hello := Hello{Proto: 1, Tx: tx, Env: local.Env, Role: Source, SrcSlot: local.SrcSlot, DstSlot: local.DstSlot, Epoch: local.Epoch, Predecessor: local.Predecessor, Nonce: local.Nonce}
	if err := Start(root, local.Peer, hello, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: local.Env, Local: local.local(), Remote: local.remote(), Peer: local.Peer, Role: Destination}, History{GrantHash: local.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := RecoverDestination(root, tx); err != nil {
		t.Fatal(err)
	}
	received := filepath.Join(control, "receive-"+tx)
	if err := os.MkdirAll(filepath.Join(received, "agents", "a"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(received, "agents", "a", "message"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(control, "receive-"+tx+".partial-1")
	if err := os.Mkdir(partial, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Append(root, tx, Record{Phase: "aborted", Reason: "operator"}); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := RecoverDestination(root, tx); err != nil {
			t.Fatalf("recovery attempt %d: %v", attempt, err)
		}
		for _, path := range []string{received, partial} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("attempt %d left %s: %v", attempt, path, err)
			}
		}
	}
	gate, _, err := zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	if gate.State != zapgate.StateOpen || gate.Reason != "" || gate.GrantHash != "" {
		t.Fatalf("abort did not reopen destination: %+v", gate)
	}
}
