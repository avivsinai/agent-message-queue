package binding

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// Regression: #885, an off for session A must not remove a binding that a
// concurrent attach already moved to session B.
func TestRemoveLeavesAnotherSessionsBinding(t *testing.T) {
	t.Setenv(EnvPath, filepath.Join(canonicalTempDir(t), "remote", "binding.json"))
	a := Binding{Root: "/r", Target: "claude:1", NativeSession: "s-a"}
	b := Binding{Root: "/r", Target: "claude:1", NativeSession: "s-b", Name: "claude-1"}
	if err := WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	if removed, err := Retire(RemovedDetached, a.Same); err != nil || len(removed) != 0 {
		t.Fatalf("removed=%v err=%v; A's off removed B's binding", removed, err)
	}
	if got, err := ReadNamed(b.Name); err != nil || !got.Same(b) {
		t.Fatalf("binding = %+v %v", got, err)
	}
}

// Regression: #885, a symlinked binding directory was followed.
func TestSymlinkedBindingDirectoryIsRefused(t *testing.T) {
	base := canonicalTempDir(t)
	real := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "remote")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvPath, filepath.Join(base, "remote", "binding.json"))
	if err := WriteNamed(Binding{Root: "/r", Target: "claude:1", NativeSession: "s", Name: "claude-1"}); err == nil {
		t.Fatal("wrote through a symlinked binding directory")
	}
	if _, err := Read(); err == nil {
		t.Fatal("read through a symlinked binding directory")
	}
	if err := os.WriteFile(filepath.Join(real, "binding.json"), []byte(`{"root":"/r","target":"claude:1","native_session":"s"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadNamedIncarnation(LegacyName); err == nil {
		t.Fatal("incarnation read through a symlinked binding directory")
	}
}

// canonicalTempDir is t.TempDir with symlinks resolved: the override refuses
// a symlinked path, and macOS temp dirs live under the /var symlink.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Regression: #885, the override followed a symlink above its own directory.
func TestOverrideWithSymlinkedAncestorIsRefused(t *testing.T) {
	base := canonicalTempDir(t)
	if err := os.MkdirAll(filepath.Join(base, "real", "remote"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvPath, filepath.Join(base, "link", "remote", "binding.json"))
	if err := WriteNamed(Binding{Root: "/r", Target: "claude:1", NativeSession: "s", Name: "claude-1"}); err == nil {
		t.Fatal("wrote through a symlinked ancestor")
	}
}

// Regression: a trailing slash on the same root was refused as a
// collision when the same session attached again.
func TestSameIgnoresRootSpelling(t *testing.T) {
	a := Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/a", Handle: "claude"}
	if !a.Same(Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/a/", Handle: "claude"}) {
		t.Fatal("trailing-slash root not Same as the clean root")
	}
}

// Regression: EnsureDir refuses a group-writable ~/.amq. With umask 0002
// the amq-remote skill's mkdir -p makes ~/.amq 0775, and attach refused it.
func TestWriteAcceptsGroupWritableAMQHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mode bits; HOME does not isolate the Windows home")
	}
	home := canonicalTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv(EnvPath, "")
	amq := filepath.Join(home, ".amq")
	if err := os.Mkdir(amq, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(amq, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := WriteNamed(Binding{Root: "/r", Target: "claude:1", NativeSession: "s", Name: "claude-1"}); err != nil {
		t.Fatal(err)
	}
}

// Regression (merged-code e2e finding 1): an AMQ_REMOTE_BINDING whose
// directory's parent did not exist yet was refused as "must have no symlink
// on its path", although no symlink was involved. The missing directories are
// now created (0700) below a canonical ancestor.
func TestBindingOverrideCreatesMissingDirectories(t *testing.T) {
	base := canonicalTempDir(t)
	t.Setenv(EnvPath, filepath.Join(base, "home", ".amq", "remote", "binding.json"))
	b := Binding{Root: "/r", Target: "claude:1", NativeSession: "s", Name: "claude-1"}
	if err := WriteNamed(b); err != nil {
		t.Fatalf("WriteNamed = %v, want the missing directories created", err)
	}
	if got, err := ReadNamed(b.Name); err != nil || !got.Same(b) {
		t.Fatalf("binding = %+v %v", got, err)
	}
}

// Regression: #1041, a symlink swapped in for a missing level after the
// ancestor check must not redirect the binding (MkdirAll followed it): Write
// refuses and creates nothing under the link's target. An ancestor others can
// write is refused too.
func TestBindingOverrideRefusesASymlinkSwappedInAfterTheCheck(t *testing.T) {
	base, elsewhere := canonicalTempDir(t), canonicalTempDir(t)
	t.Setenv(EnvPath, filepath.Join(base, "home", ".amq", "remote", "binding.json"))
	overrideCheckedHook = func() {
		if err := os.Symlink(elsewhere, filepath.Join(base, "home")); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { overrideCheckedHook = nil })
	b := Binding{Root: "/r", Target: "claude:1", NativeSession: "s", Name: "claude-1"}
	if err := WriteNamed(b); err == nil {
		t.Fatal("WriteNamed followed a symlink swapped in after the check")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("created %v under the link's target", entries)
	}
	overrideCheckedHook = nil
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil || os.Chmod(shared, 0o777) != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvPath, filepath.Join(shared, "remote", "binding.json"))
	if err := WriteNamed(b); err == nil {
		t.Fatal("WriteNamed created the binding below a world-writable directory")
	}
}

// Regression: with the bindings directory readable but not
// searchable, every Lstat failed, so WriteSession searched for a free name
// forever while it held the binding lock. It now fails closed.
func TestWriteSessionFailsOnAnUnsearchableBindingsDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mode bits")
	}
	base := canonicalTempDir(t)
	t.Setenv(EnvPath, filepath.Join(base, "remote", "binding.json"))
	held := Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/a", Handle: "claude", Name: "claude-p"}
	if err := WriteNamed(held); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "remote", "bindings")
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	other := Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/b", Handle: "claude"}
	if name, _, err := WriteSession(other, "claude-p", Binding.Liveness); err == nil {
		t.Fatalf("WriteSession wrote %q into an unsearchable bindings directory; want an error", name)
	}
}

// A session whose name sanitizes to the legacy name gets its own name, so
// List and ReadNamed never see two bindings called "default"
// (audit 2026-11-10).
func TestWriteSessionNeverTakesTheLegacyName(t *testing.T) {
	t.Setenv(EnvPath, filepath.Join(canonicalTempDir(t), "remote", "binding.json"))
	// The single legacy binding, as an older binary wrote it.
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"root":"/r","target":"claude:1","native_session":"s-legacy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/a", Handle: "claude"}
	name, _, err := WriteSession(b, SanitizeName("?"), Binding.Liveness)
	if err != nil || name != LegacyName+"-2" {
		t.Fatalf("WriteSession = %q, %v; want %q", name, err, LegacyName+"-2")
	}
	all, err := List()
	if err != nil || len(all) != 2 {
		t.Fatalf("List = %+v, %v; want the legacy binding and %q", all, err, name)
	}
	if err := WriteNamed(Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/b", Handle: "claude", Name: LegacyName}); err == nil {
		t.Fatal("WriteNamed wrote a named binding called default")
	}
}

func TestWriteSessionReusesNativeCodexAppServerName(t *testing.T) {
	t.Setenv(EnvPath, filepath.Join(canonicalTempDir(t), "remote", "binding.json"))
	live := func(Binding) (State, string) { return Live, "loaded in app-server" }
	b := Binding{
		Root:          "/machine-root",
		Target:        "codex:t-1",
		NativeSession: "t-1",
		Harness:       "codex",
		Identity:      NativeIdentity("codex", "/machine-root", "/workspace/app"),
		AppServer:     AppServerThread{Socket: "/tmp/codex.sock", Thread: "t-1"},
	}
	first, reused1, err := WriteSession(b, "codex-app", live)
	if err != nil || first != "codex-app" || reused1 {
		t.Fatalf("first WriteSession = %q, %t, %v", first, reused1, err)
	}
	second, reused2, err := WriteSession(b, "codex-app", live)
	if err != nil || second != first || !reused2 {
		t.Fatalf("second WriteSession = %q, %t, %v; want %q, true", second, reused2, err, first)
	}
}

func TestWriteLaunchSessionPrefersNewestEndedTombstone(t *testing.T) {
	t.Setenv(EnvPath, filepath.Join(canonicalTempDir(t), "remote", "binding.json"))
	root := "/p/.agent-mail/a"
	mk := func(name, boundAt string) Binding {
		return Binding{Carrier: CarrierMailbox, Root: root, Handle: "claude", Name: name, BoundAt: boundAt}
	}
	moved := mk("claude-a-moved", "2026-01-03T00:00:00Z")
	if err := WriteNamed(moved); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(RemovedMoved, func(b Binding) bool { return b.Name == moved.Name }); err != nil {
		t.Fatal(err)
	}
	olderEnded := mk("claude-b-older", "2026-01-01T00:00:00Z")
	newerEnded := mk("claude-z-newer", "2026-01-02T00:00:00Z")
	for _, b := range []Binding{olderEnded, newerEnded} {
		if err := WriteNamed(b); err != nil {
			t.Fatal(err)
		}
		if _, err := Retire(RemovedEnded, func(o Binding) bool { return o.Name == b.Name }); err != nil {
			t.Fatal(err)
		}
	}
	got, reused, err := WriteLaunchSession(Binding{Carrier: CarrierMailbox, Root: root, Handle: "claude"}, "claude-p-a", Binding.Liveness, nil, false)
	if err != nil || !reused || got != newerEnded.Name {
		t.Fatalf("WriteLaunchSession = %q, %t, %v; want %q, true", got, reused, err, newerEnded.Name)
	}
}

func TestWriteLaunchSessionTimesOutOnHeldLock(t *testing.T) {
	if !lock.AdvisoryLockAvailable() {
		t.Skip("advisory locks unavailable")
	}
	dir := canonicalTempDir(t)
	bindingPath := filepath.Join(dir, "remote", "binding.json")
	if err := os.MkdirAll(filepath.Dir(bindingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvPath, bindingPath)
	oldTimeout := launchLockTimeout
	launchLockTimeout = 50 * time.Millisecond
	t.Cleanup(func() { launchLockTimeout = oldTimeout })

	locked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lock.WithExclusiveFileLock(bindingPath+".lock", func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	t.Cleanup(func() {
		close(release)
		if err := <-done; err != nil {
			t.Errorf("holder lock: %v", err)
		}
	})

	_, _, err := WriteLaunchSession(Binding{Carrier: CarrierMailbox, Root: "/p/.agent-mail/a", Handle: "claude"}, "claude-p-a", Binding.Liveness, nil, false)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("WriteLaunchSession err = %v; want lock timeout", err)
	}
}
