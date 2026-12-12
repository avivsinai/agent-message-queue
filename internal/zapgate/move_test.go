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

// Linux CI exposed a stale hold. Release must remove the original identity
// even if its pathname disappears while a caller owns admission.
func TestAdmissionReleaseAfterMove(t *testing.T) {
	base, c := probeFamily(t)
	if err := SlotAdd(base, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	h, err := Admit(base)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(base, moved); err != nil {
		t.Fatal(err)
	}
	h.Release()
	if err := os.Rename(moved, base); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(base, "late"); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Fatalf("stale admission: %v", err)
	}
}
