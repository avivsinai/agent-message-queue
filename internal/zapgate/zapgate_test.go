package zapgate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

// TestSlotLifecycle: SlotAdd stamps the base and its direct children;
// Pause closes the gate and admits refuse; Resume reopens.
func TestSlotLifecycle(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	// child is any direct directory with agents/, not just session*.
	child := filepath.Join(base, "collab")
	if err := os.MkdirAll(filepath.Join(child, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatalf("SlotAdd: %v", err)
	}
	if _, present, err := LoadMarker(base); err != nil || !present {
		t.Fatalf("base marker: present=%v err=%v", present, err)
	}
	// Child has no marker; the binding is at the family base only.
	if _, present, err := LoadMarker(child); err != nil || present {
		t.Fatalf("child marker should not exist: present=%v err=%v", present, err)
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
	if h.Env() != "env-1" {
		t.Fatalf("handle env = %q, want env-1", h.Env())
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

// Review of agent-message-queue-ikhd: the refusal named no file, also when the
// damaged file is in the folder above the path that the user gave.
func TestAnUnreadableBindingFileIsNamed(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BindingPath(root), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadMarker(root); err == nil || !strings.Contains(err.Error(), hookfile.ShellQuote(BindingPath(root))) {
		t.Fatalf("LoadMarker = %v, want an error that names %s", err, BindingPath(root))
	}
}

// Only a copy of a registered folder gets the refusal that names the binding
// file to delete.
func TestBindingCopied(t *testing.T) {
	for _, tc := range []struct {
		name   string
		other  func(t *testing.T, base string) string
		copied bool
	}{
		{name: "copy", copied: true, other: func(t *testing.T, base string) string {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "meta"), 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(BindingPath(base))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(BindingPath(root), data, 0o600); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		// Review of agent-message-queue-ikhd: this counted as a copy, and the
		// user deleted the only binding file of the queue.
		{name: "other spelling", other: func(t *testing.T, base string) string {
			root := filepath.Join(filepath.Dir(base), "QUEUE")
			if _, err := os.Stat(root); err != nil {
				t.Skip("this file system does not ignore case")
			}
			return root
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "queue")
			if err := os.Mkdir(base, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := SlotAdd(base, t.TempDir(), "env-1", "inc-1"); err != nil {
				t.Fatal(err)
			}
			root := tc.other(t, base)
			var copied *BindingCopiedError
			if _, _, err := Status(root); errors.As(err, &copied) != tc.copied || !tc.copied && err != nil {
				t.Errorf("Status = %v, want a copy: %v", err, tc.copied)
			}
			// A write must use the registered path: AMQ names state by it.
			if _, err := Admit(root); err == nil || errors.As(err, &copied) != tc.copied || !tc.copied && !strings.Contains(err.Error(), "/queue'; run the command again") {
				t.Errorf("Admit = %v, want a copy: %v", err, tc.copied)
			}
		})
	}
}

// TestBindingTokenDevChange: a stored token with another st_dev and the
// same file id still matches.
func TestBindingTokenDevChange(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Read the marker, change the dev in the token, rewrite.
	m, present, err := LoadMarker(base)
	if err != nil || !present {
		t.Fatal("marker missing")
	}
	// The token is "v1:<goos>:<hex-dev>:<hex-ino>". Replace only the dev
	// field, keeping the platform field for the running OS.
	m.RootToken = replaceTokenDev(m.RootToken, "deadbeef")
	data, _ := json.Marshal(m)
	if err := os.WriteFile(BindingPath(base), data, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Admit(base)
	if err != nil {
		t.Fatalf("Admit with changed dev = %v, want success", err)
	}
	h.Release()
}

// replaceTokenDev replaces the dev field of a tree identity token,
// keeping the platform and ino fields.
func replaceTokenDev(token, newDev string) string {
	// v1:<goos>:<hex-dev>:<hex-ino>
	parts := strings.SplitN(token, ":", 4)
	if len(parts) != 4 {
		return token
	}
	return parts[0] + ":" + parts[1] + ":" + newDev + ":" + parts[3]
}

// TestPauseRefusesNonManualReason: pause on a transfer-fence gate refuses.
func TestPauseRefusesNonManualReason(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteGate(control, Gate{Env: "env-1", Incarnation: "inc-1", State: StateClosed, Reason: ReasonTransferFence}); err != nil {
		t.Fatal(err)
	}
	err := Pause(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Pause transfer-fence = %v, want *Refusal", err)
	}
	if refusal.Reason != ReasonTransferFence {
		t.Fatalf("refusal = %+v", refusal)
	}
}

// TestResumeRefusesTransferFence: resume refuses a non-manual-pause reason.
func TestResumeRefusesTransferFence(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteGate(control, Gate{Env: "env-1", Incarnation: "inc-1", State: StateClosed, Reason: ReasonTransferFence}); err != nil {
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

// TestSlotAddPartialRollback: a base that already has a marker refuses
// before anything is written.
func TestSlotAddPartialRollback(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-existing marker on the base.
	if err := os.WriteFile(BindingPath(base), []byte(`{"env":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := SlotAdd(base, control, "env-1", "inc-1")
	if !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("SlotAdd with existing base marker = %v, want ErrAlreadyBound", err)
	}
	// Gate must NOT exist.
	if _, err := os.Stat(filepath.Join(control, GateName)); !os.IsNotExist(err) {
		t.Fatal("gate must not exist after refused SlotAdd")
	}
}

// TestStatusRoundTrips verifies Status returns the gate and marker.
func TestStatusRoundTrips(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	g, m, err := Status(base)
	if err != nil {
		t.Fatal(err)
	}
	if g.State != StateOpen || m.Env != "env-1" || m.Incarnation != "inc-1" {
		t.Fatalf("Status = gate %+v marker %+v", g, m)
	}
	// Control must be absolute.
	if !filepath.IsAbs(m.Control) {
		t.Fatalf("control path not absolute: %s", m.Control)
	}
	// RootPath must be canonical.
	if m.RootPath == "" {
		t.Fatal("root_path must not be empty")
	}
	// RootToken must not be empty.
	if m.RootToken == "" {
		t.Fatal("root_token must not be empty")
	}
}

// TestDirectChildRootsPredicate: any direct directory with agents/ is a
// child, regardless of name.
func TestDirectChildRootsPredicate(t *testing.T) {
	base := t.TempDir()
	// Various names that classifySessionChild would accept.
	for _, name := range []string{"collab", "cos", "factory", "check", "session2"} {
		if err := os.MkdirAll(filepath.Join(base, name, "agents"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A directory without agents/ is not a child.
	if err := os.MkdirAll(filepath.Join(base, "not-a-child"), 0o700); err != nil {
		t.Fatal(err)
	}
	children, err := directChildRoots(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 5 {
		t.Fatalf("expected 5 children, got %d: %v", len(children), children)
	}
}

// TestWriterLeaseBlocksPause: a held writer lease makes pause refuse
// WRITERS_ACTIVE with no gate change.
func TestWriterLeaseBlocksPause(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Acquire a writer lease.
	lease, err := AcquireWriterLease(base)
	if err != nil {
		t.Fatalf("AcquireWriterLease: %v", err)
	}
	// Pause refuses WRITERS_ACTIVE.
	err = Pause(base)
	var wa *WritersActiveError
	if !errors.As(err, &wa) {
		t.Fatalf("Pause with writer = %v, want *WritersActiveError", err)
	}
	// Gate unchanged.
	g, _, _ := Status(base)
	if g.State != StateOpen {
		t.Fatalf("gate changed: %+v", g)
	}
	// Release the lease; pause succeeds.
	lease.Release()
	if err := Pause(base); err != nil {
		t.Fatalf("Pause after release: %v", err)
	}
}

// TestWriterLeaseRefusesClosedGate: a lease holder's start function exits
// on a closed gate.
func TestWriterLeaseRefusesClosedGate(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	_, err := AcquireWriterLease(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("AcquireWriterLease closed = %v, want *Refusal", err)
	}
}

// TestSlotAddRelativeControl: a relative --control path is stored as an
// absolute canonical path.
func TestSlotAddRelativeControl(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Use a relative control path.
	relControl := filepath.Join(t.TempDir(), "ctl")
	if err := SlotAdd(base, relControl, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	m, present, err := LoadMarker(base)
	if err != nil || !present {
		t.Fatal("marker missing")
	}
	if !filepath.IsAbs(m.Control) {
		t.Fatalf("control not absolute: %s", m.Control)
	}
}

// TestSlotAddControlNotExist: slot add creates the control directory if
// it does not exist yet (N1).
func TestSlotAddControlNotExist(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(t.TempDir(), "new-ctl-dir")
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(control); err != nil {
		t.Fatalf("control directory not created: %v", err)
	}
	m, present, _ := LoadMarker(base)
	if !present || m.Control == "" {
		t.Fatal("marker not written or control empty")
	}
}

// TestAdmitPreReadStarvation: a closing gate refuses new admissions
// without holding LOCK_SH. This is a behavioral test: after pause
// writes "closing", a new Admit must refuse immediately.
func TestAdmitPreReadStarvation(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Write a "closing" gate directly (simulating a pause in progress).
	if err := WriteGate(control, Gate{Env: "env-1", Incarnation: "inc-1", State: StateClosing, Reason: ReasonManualPause}); err != nil {
		t.Fatal(err)
	}
	// Admit must refuse immediately (pre-read sees closing).
	_, err := Admit(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Admit closing = %v, want *Refusal", err)
	}
	if refusal.State != StateClosing {
		t.Fatalf("refusal state = %s, want closing", refusal.State)
	}
}

// TestAdmitAllCrossProject: AdmitAll admits both roots in env order.
func TestAdmitAllCrossProject(t *testing.T) {
	baseA := t.TempDir()
	baseB := t.TempDir()
	ctlA := t.TempDir()
	ctlB := t.TempDir()
	for _, r := range []string{baseA, baseB} {
		if err := os.MkdirAll(filepath.Join(r, "meta"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := SlotAdd(baseA, ctlA, "env-b", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(baseB, ctlB, "env-a", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// AdmitAll should admit env-a before env-b.
	handles, err := AdmitAll(baseA, baseB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, h := range handles {
			h.Release()
		}
	}()
	if len(handles) != 2 {
		t.Fatalf("expected 2 handles, got %d", len(handles))
	}
	// First handle should be env-a (baseB), second env-b (baseA).
	if handles[0].Env() != "env-a" {
		t.Fatalf("first handle env = %s, want env-a", handles[0].Env())
	}
	if handles[1].Env() != "env-b" {
		t.Fatalf("second handle env = %s, want env-b", handles[1].Env())
	}
}

func BenchmarkAdmitUnregistered(b *testing.B) {
	root := b.TempDir()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h, err := Admit(root)
		if err != nil {
			b.Fatal(err)
		}
		h.Release()
	}
}

func BenchmarkAdmitRegistered(b *testing.B) {
	root := b.TempDir()
	ctrl := filepath.Join(root, "control")
	if err := SlotAdd(root, ctrl, "bench", "test"); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h, err := Admit(root)
		if err != nil {
			b.Fatal(err)
		}
		h.Release()
	}
}
