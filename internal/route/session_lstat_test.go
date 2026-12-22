package route

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// TestNonEnoentSessionLstatIsTransient verifies that a non-ENOENT Lstat
// failure on the session directory (e.g. EACCES) is classified as
// ErrPeerRootUnreachable (transient, retryable) rather than
// ContextMismatchError (permanent, DLQs the command).
// Regression: #780.
func TestNonEnoentSessionLstatIsTransient(t *testing.T) {
	// chmod(000) is the mechanism to produce a non-ENOENT Lstat failure
	// (EACCES). It cannot revoke directory traversal on Windows (Chmod only
	// toggles the read-only attribute) and is bypassed by privileged POSIX
	// execution (root). Skip on those environments; keep active on normal
	// Linux/macOS CI where the denial is enforceable.
	if runtime.GOOS == "windows" {
		t.Skip("chmod cannot revoke directory traversal on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses filesystem permission denials")
	}

	base := t.TempDir()
	session := "victim"

	// Create the session directory, then remove its parent's read permission
	// so Lstat fails with EACCES (not ENOENT).
	sessionDir := filepath.Join(base, session)
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Revoke read+execute on the BASE so Lstat(sessionDir) fails.
	// (On POSIX this gives EACCES; restore before cleanup.)
	if err := os.Chmod(base, 0o000); err != nil {
		t.Fatalf("chmod base: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(base, 0o755)
	})

	_, err := (Walker{}).ResolveSessionRoot(base, session)
	if err == nil {
		t.Fatal("expected error from resolveSessionRoot, got nil")
	}
	if !errors.Is(err, ErrPeerRootUnreachable) {
		t.Fatalf("expected ErrPeerRootUnreachable, got %T: %v", err, err)
	}

	// Verify retryableRouteError rescues it (the carrier retries, not DLQs).
	routed := retryableRouteError(err)
	if !errors.Is(routed, ErrPeerRootUnreachable) {
		t.Fatalf("retryableRouteError did not preserve ErrPeerRootUnreachable: %v", routed)
	}
}

// TestEnoentSessionLstatIsStillNotFound verifies ENOENT stays NotFound
// (not ErrPeerRootUnreachable — the session genuinely doesn't exist yet).
func TestEnoentSessionLstatIsStillNotFound(t *testing.T) {
	base := t.TempDir()
	session := "nonexistent"

	_, err := (Walker{}).ResolveSessionRoot(base, session)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if errors.Is(err, ErrPeerRootUnreachable) {
		t.Fatalf("ENOENT must not be ErrPeerRootUnreachable (it IS NotFound): %v", err)
	}
	var ecerr *exitcode.ExitCodeError
	if !errors.As(err, &ecerr) || ecerr.Code != exitcode.ExitNotFound {
		t.Fatalf("expected exitcode.ExitNotFound, got %T: %v", err, err)
	}
}

// A malformed --session or one with no session context is a usage error (audit 2026-11-10).
func TestPlanDeliveryBadSessionIsUsageError(t *testing.T) {
	for _, session := range []string{"Bad Name", "ok"} {
		_, err := Walker{}.PlanDelivery(t.TempDir(), "", session, DeliveryOptions{})
		if code := exitcode.GetExitCode(err); code != exitcode.ExitUsage {
			t.Fatalf("session %q: exit=%d err=%v, want usage", session, code, err)
		}
	}
}

func TestPlanDeliveryBaseSourceRequiresImportOptIn(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "qa")
	if err := os.MkdirAll(filepath.Join(target, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Review finding: the import route fallback also reached ordinary sends.
	opts := DeliveryOptions{SourceBaseRoot: base}
	if _, err := (Walker{}).PlanDelivery(base, "", "qa", opts); exitcode.GetExitCode(err) != exitcode.ExitUsage {
		t.Fatalf("ordinary source-base route error = %v", err)
	}
	opts.AllowSourceBaseRoot = true
	plan, err := (Walker{}).PlanDelivery(base, "", "qa", opts)
	if err != nil || plan.DeliveryRoot != target {
		t.Fatalf("import source-base route = %#v, %v", plan, err)
	}
}

// A project whose .amqrc root reaches its queue through a symlink still owns
// that queue when the source root is given in its physical form
// (audit 2026-11-10).
func TestFederationSourceOwnershipAcceptsSymlinkedConfiguredRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	dir := t.TempDir()
	physical := filepath.Join(dir, "physical")
	if err := os.MkdirAll(filepath.Join(physical, "collab"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	cfg := AmqrcFile{Config: Amqrc{Project: "proj", Root: link}, Dir: dir}
	for _, source := range []string{physical, filepath.Join(physical, "collab")} {
		if _, err := (Walker{}).requireFederationSourceProject(cfg, source); err != nil {
			t.Errorf("source %s refused: %v", source, err)
		}
	}
	if _, err := (Walker{}).requireFederationSourceProject(cfg, dir); err == nil {
		t.Error("unrelated source root accepted")
	}
}
