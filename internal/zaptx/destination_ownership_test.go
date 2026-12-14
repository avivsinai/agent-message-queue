package zaptx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Zap Z7: plain launch accepts foreign launch history only when this root's
// active destination grant proves that ownership moved here.
func TestDestinationOwnsRequiresActiveDestinationGrant(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if owned, err := DestinationOwns(root); err != nil || owned {
		t.Fatalf("unregistered root: owned=%v err=%v", owned, err)
	}
	control := filepath.Join(t.TempDir(), "control")
	local := Begin{Env: "demo", SrcSlot: strings.Repeat("a", 32), DstSlot: strings.Repeat("b", 32), Role: Destination, Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("1", 32)}
	if err := zapgate.SlotAdd(root, control, local.Env, local.local()); err != nil {
		t.Fatal(err)
	}
	if owned, err := DestinationOwns(root); err != nil || owned {
		t.Fatalf("registered but inactive root: owned=%v err=%v", owned, err)
	}
	tx := strings.Repeat("2", 32)
	h := Hello{Proto: 1, Tx: tx, Env: local.Env, SrcSlot: local.SrcSlot, DstSlot: local.DstSlot, Role: Source, Epoch: local.Epoch, Predecessor: local.Predecessor, Nonce: local.Nonce}
	if err := Start(root, local.Peer, h, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: local.Env, Local: local.local(), Remote: local.remote(), Peer: local.Peer, Role: local.Role}, History{GrantHash: local.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	prepared := Prepared{Tx: tx, Digest: strings.Repeat("3", 64), Nonce: strings.Repeat("4", 32)}
	for _, record := range []Record{
		{Phase: "prepared", Plan: strings.Repeat("5", 64), Digest: prepared.Digest, Nonce: prepared.Nonce},
		{Phase: "granted", GrantHash: GrantDigest(tx, local, prepared)},
		{Phase: "active", Epoch: local.Epoch, At: time.Now().UTC()},
	} {
		if err := Append(root, tx, record); err != nil {
			t.Fatal(err)
		}
	}
	if owned, err := DestinationOwns(root); err != nil || owned {
		t.Fatalf("journal active before gate activation: owned=%v err=%v", owned, err)
	}
	if err := RecoverDestination(root, tx); err != nil {
		t.Fatal(err)
	}
	if owned, err := DestinationOwns(root); err != nil || !owned {
		t.Fatalf("active destination grant: owned=%v err=%v", owned, err)
	}
	child := filepath.Join(root, "session7")
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	// FamilyBase returns the physical parent even when TMPDIR is a symlink.
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	base, err := zapgate.FamilyBase(child)
	if err != nil || base != want {
		t.Fatalf("base %s want %s err %v", base, want, err)
	}
	if owned, err := DestinationOwns(child); err != nil || !owned {
		t.Fatalf("session under activated family: owned=%v err=%v", owned, err)
	}
}
