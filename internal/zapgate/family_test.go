//go:build unix

package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// Review found that slot add silently registered the parent of a session.
func TestSlotAddRequiresFamilyBase(t *testing.T) {
	b, c := probeFamily(t, "child")
	control := filepath.Join(c, "unused")
	err := SlotAdd(filepath.Join(b, "child"), control, "e", "i")
	if err == nil || !strings.Contains(err.Error(), "NOT_FAMILY_BASE") {
		t.Fatalf("child registration: %v", err)
	}
	if _, err := os.Stat(control); !os.IsNotExist(err) {
		t.Fatalf("control created: %v", err)
	}
}

// Review found that a released lease still authorized paused writes.
func TestWriterReleaseRemovesAdmission(t *testing.T) {
	b, c := probeFamily(t)
	if err := SlotAdd(b, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireWriterLease(b)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if err := Pause(b); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(b, "late"); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Fatalf("write after release: %v", err)
	}
}

// Review found that the marker and gate could disagree on the incarnation.
func TestGateRequiresMatchingIncarnation(t *testing.T) {
	b, c := probeFamily(t)
	if err := SlotAdd(b, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	g, err := ReadGate(c)
	if err != nil {
		t.Fatal(err)
	}
	g.Incarnation = "other"
	if err := WriteGate(c, g); err != nil {
		t.Fatal(err)
	}
	if h, err := Admit(b); err == nil {
		h.Release()
		t.Fatal("admitted mismatched incarnation")
	}
}

// Review found relative status rejected the actual registered directory.
func TestRelativeSlotStatus(t *testing.T) {
	b, c := probeFamily(t)
	// macOS CI has a symlink in the temporary directory prefix.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(b), alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(alias)
	root := filepath.Base(b)
	if err := SlotAdd(root, c, "e", "i"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Status(root); err != nil {
		t.Fatal(err)
	}
}
