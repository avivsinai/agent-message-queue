package zapgate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// Review found registration could race a write before its last durable step.
func TestSlotAddWaitsForRegisterLock(t *testing.T) {
	base, control := probeFamily(t)
	// Registration could pass an in-flight write when meta was initially absent.
	if err := os.RemoveAll(filepath.Join(base, "meta")); err != nil {
		t.Fatal(err)
	}
	id, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	r, err := fsq.OpenDeliveryRoot(base, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	child, err := r.PublishInitializedDirectChildExclusive("session", 0700, func(*fsq.DeliveryRoot) error {
		f, err := os.OpenFile(filepath.Join(base, "meta", RegisterLockName), os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if ok, err := lock.TryLock(f); err != nil || ok {
			t.Errorf("exclusive register lock during initialization = %v, %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Close() }()
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
}
