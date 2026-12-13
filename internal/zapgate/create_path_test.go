//go:build darwin || linux

package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// Review found coop's exclusive root creator could create a child before
// its first guarded write.
func TestExclusiveSessionCreationChecksParent(t *testing.T) {
	base, c := probeFamily(t)
	if err := SlotAdd(base, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(base, "late")
	r, err := fsq.CreateDirectoryPathExclusive(child)
	if r != nil {
		_ = r.Close()
	}
	if !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Errorf("creation: %v", err)
	}
	if _, err := os.Lstat(child); !os.IsNotExist(err) {
		t.Fatalf("child present: %v", err)
	}
}
