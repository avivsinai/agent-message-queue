//go:build !windows

package harnessidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Review of #993 (Pro, P1): the first publication created the store's
// directories without syncing them into their parents, so a crash could
// lose a published thread and its commands would fall back to default
// identity. Round 2: a retry after a failed sync skipped it, because the
// directory then existed. Every publication syncs the store's directories
// into their parents, so a sync that keeps failing keeps failing it.
func TestCodexPublishSyncsTheDirectoriesItCreates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var synced []string
	restore := fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
		synced = append(synced, dir)
		if dir == home {
			return errors.New("injected sync failure")
		}
		return nil
	})
	defer restore()
	rec := CodexRecord{Thread: "01a1166e-dd8e-77c0-bc3b-a4b7e24e91ab", CodexHome: filepath.Join(home, ".codex"),
		Root: filepath.Join(home, "q"), BaseRoot: filepath.Join(home, "q"), Me: "codex", RootID: "r", BaseRootID: "b"}
	if err := CodexPublish(rec); err == nil {
		t.Fatal("publication succeeded although the new store directory could not be synced into the home")
	}
	if err := CodexPublish(rec); err == nil {
		t.Fatal("a retry succeeded although the home still could not be synced")
	}
	if len(synced) == 0 || synced[0] != home {
		t.Fatalf("synced %v, want the home synced first", synced)
	}
	if _, err := os.Stat(filepath.Join(home, ".amq", "codex-threads", "threads", rec.Thread+".json")); !os.IsNotExist(err) {
		t.Fatalf("a record was written before the store was durable: %v", err)
	}
}

// Field regression (2026-11-09): a macOS reboot renumbers st_dev of the
// root, so a coop exec after it named the handle's current thread by a new
// key and left the thread from before the reboot carrying the identity. A
// marker an earlier AMQ named by the raw token still resolves.
func TestCodexCurrentThreadSurvivesReboot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "q")
	rec := func(thread, rootID string) CodexRecord {
		return CodexRecord{Thread: thread, CodexHome: filepath.Join(home, ".codex"), Root: root, BaseRoot: root, Me: "codex", RootID: rootID, BaseRootID: rootID}
	}
	before := rec("01a1166e-dd8e-77c0-bc3b-a4b7e24e91c1", "v1:darwin:100000d:278027")
	after := rec("01a1166e-dd8e-77c0-bc3b-a4b7e24e91c2", "v1:darwin:1000011:278027")
	for _, r := range []CodexRecord{before, after} {
		if err := CodexPublish(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CodexLookup(before.Thread, before.CodexHome); err == nil {
		t.Fatal("the thread from before the reboot kept the identity a later coop exec took")
	}
	if _, err := CodexLookup(after.Thread, after.CodexHome); err != nil {
		t.Fatal(err)
	}

	legacy := rec("01a1166e-dd8e-77c0-bc3b-a4b7e24e91c3", "v1:darwin:1000011:99")
	if err := CodexPublish(legacy); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(home, ".amq", "codex-threads", "current")
	sum := sha256.Sum256([]byte(legacy.RootID + "\x00" + legacy.Me))
	if err := os.Rename(filepath.Join(current, currentMarkerKey(legacy.Root, legacy.RootID, legacy.Me)+".json"), filepath.Join(current, hex.EncodeToString(sum[:16])+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := CodexLookup(legacy.Thread, legacy.CodexHome); err != nil {
		t.Fatalf("thread recorded by an earlier AMQ: %v", err)
	}
}

// A thread that leaves must read as one AMQ never bound, so its commands
// resolve their context normally, and the history must show its binding
// ended when it left.
func TestCodexReleaseUnbindsTheThreadAndEndsItsBinding(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "q")
	rec := CodexRecord{Thread: "01a1166e-dd8e-77c0-bc3b-a4b7e24e91d1", CodexHome: filepath.Join(home, ".codex"),
		Root: root, BaseRoot: root, Me: "codex", RootID: "r", BaseRootID: "b"}
	if _, err := CodexBind(rec, func(CodexRecord) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if _, freed, err := CodexRelease(rec.Thread, rec.CodexHome); err != nil || !freed {
		t.Fatalf("CodexRelease freed=%v err=%v, want the handle freed", freed, err)
	}
	if _, err := CodexLookup(rec.Thread, rec.CodexHome); !errors.Is(err, ErrCodexNone) {
		t.Fatalf("CodexLookup after release = %v, want ErrCodexNone", err)
	}
	if _, held, err := CodexHolderName(root, rec.RootID, rec.Me); err != nil || held {
		t.Fatalf("CodexHolder after release held=%v err=%v, want none", held, err)
	}
	bindings, err := CodexBindings()
	if err != nil || len(bindings) != 1 || bindings[0].Revoked.IsZero() || bindings[0].Revoked.Before(bindings[0].Bound) {
		t.Fatalf("CodexBindings after release = %+v, %v; want one binding that ended", bindings, err)
	}
}

// Pre-merge review finding: a running holder whose record had a bad mode
// lost its handle to the next join, with no notice.
func TestCodexHolderWhoseRecordCannotBeReadKeepsHandle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "q")
	rec := func(thread string) CodexRecord {
		return CodexRecord{Thread: thread, CodexHome: filepath.Join(home, ".codex"), Root: root, BaseRoot: root, Me: "codex", RootID: "r", BaseRootID: "b"}
	}
	a := rec("01a1166e-dd8e-77c0-bc3b-a4b7e24e91e1")
	if _, err := CodexBind(a, func(CodexRecord) bool { return true }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".amq", "codex-threads", "threads", a.Thread+".json")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	var unreadable *CodexUnreadableHolderError
	if _, err := CodexBind(rec("01a1166e-dd8e-77c0-bc3b-a4b7e24e91e2"), func(CodexRecord) bool { return false }); !errors.As(err, &unreadable) || unreadable.Path != path {
		t.Fatalf("CodexBind over a holder whose record cannot be read = %v, want an error naming %s", err, path)
	}
	if _, _, err := CodexHolderName(root, a.RootID, a.Me); !errors.As(err, &unreadable) {
		t.Fatalf("CodexHolder = %v, want the unreadable record", err)
	}
}
