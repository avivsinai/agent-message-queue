//go:build unix

package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// Review reproduced a write through agents/bob after the owning queue paused.
func TestPausedQueueProtectsPinnedDescendants(t *testing.T) {
	base, control := probeFamily(t)
	if err := fsq.EnsureAgentDirs(base, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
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
	a, err := r.OpenDirectChild("agents")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := a.OpenDirectChild("bob")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if _, err := b.WriteFileAtomic(".", "probe.json", []byte("{}"), 0600); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Errorf("write: %v", err)
	}
	if child, err := a.OpenOrCreateDirectChild("late", 0700); !errors.Is(err, zapfence.ErrUnadmitted) {
		if child != nil {
			_ = child.Close()
		}
		t.Errorf("create: %v", err)
	}
	if err := r.EnsureAgentDirs("new"); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Errorf("provision: %v", err)
	}
	for _, name := range []string{"bob/probe.json", "late", "new"} {
		if _, err := os.Lstat(filepath.Join(base, "agents", name)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", name, err)
		}
	}
}
