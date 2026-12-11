package zapgate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// SlotAdd stamps the base and its direct children; Pause closes the gate
// and admits refuse; Resume reopens; Rebind refreshes a copied marker.
func TestSlotLifecycle(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	child := filepath.Join(base, ".agent-mail", "session-test")
	if err := os.MkdirAll(filepath.Join(child, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatalf("SlotAdd: %v", err)
	}
	if _, present, err := LoadMarker(base); err != nil || !present {
		t.Fatalf("base marker: present=%v err=%v", present, err)
	}
	if _, present, err := LoadMarker(child); err != nil || !present {
		t.Fatalf("child marker: present=%v err=%v", present, err)
	}

	// Second add refuses.
	if err := SlotAdd(base, t.TempDir(), "env-2", "inc-2"); !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("second SlotAdd = %v, want ErrAlreadyBound", err)
	}

	// Admission on the base and the child succeeds while open.
	h, err := Admit(base)
	if err != nil {
		t.Fatalf("Admit open base: %v", err)
	}
	h.Release()
	h, err = Admit(child)
	if err != nil {
		t.Fatalf("Admit open child: %v", err)
	}
	h.Release()

	// Pause closes.
	if err := Pause(base); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	_, err = Admit(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Admit closed = %v, want *Refusal", err)
	}
	if refusal.State != StateClosed || refusal.Reason != ReasonManualPause {
		t.Fatalf("refusal = %+v", refusal)
	}

	// Resume reopens.
	if err := Resume(base); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	h, err = Admit(base)
	if err != nil {
		t.Fatalf("Admit resumed: %v", err)
	}
	h.Release()

	// An unregistered root admits with no marker.
	plain := t.TempDir()
	h, err = Admit(plain)
	if err != nil {
		t.Fatalf("Admit unregistered: %v", err)
	}
	h.Release()
}

// A copied root's marker dev+ino mismatches; Rebind refreshes it.
func TestRebindCopiedRoot(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Copy the root by reading + recreating the marker in a fresh directory.
	copyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(copyDir, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(BindingPath(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BindingPath(copyDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Admit(copyDir); !errors.Is(err, ErrBindingCopied) {
		t.Fatalf("Admit copied = %v, want ErrBindingCopied", err)
	}
	if err := Rebind(copyDir); err != nil {
		t.Fatalf("Rebind: %v", err)
	}
	h, err := Admit(copyDir)
	if err != nil {
		t.Fatalf("Admit rebound: %v", err)
	}
	h.Release()
}

// Resume refuses a non-manual-pause reason.
func TestResumeRefusesTransferFence(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteGate(control, Gate{State: StateClosed, Reason: ReasonTransferFence}); err != nil {
		t.Fatal(err)
	}
	err := Resume(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Resume transfer-fence = %v, want *Refusal", err)
	}
	if refusal.Reason != ReasonTransferFence {
		t.Fatalf("refusal = %+v", refusal)
	}
}

// Status reports the gate and marker as JSON.
func TestStatusRoundTrips(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	g, m, err := Status(base)
	if err != nil {
		t.Fatal(err)
	}
	if g.State != StateOpen || m.Env != "env-1" || m.Incarnation != "inc-1" || m.Control != control {
		t.Fatalf("Status = gate %+v marker %+v", g, m)
	}
	if _, err := json.Marshal(g); err != nil {
		t.Fatal(err)
	}
}
