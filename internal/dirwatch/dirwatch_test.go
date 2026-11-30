//go:build darwin || linux

package dirwatch

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeEntry(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("message"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func renameEntry(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func openWatch(t *testing.T, paths ...string) *Watch {
	t.Helper()
	watch, err := Open(paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := watch.Close(); err != nil {
			t.Error(err)
		}
	})
	return watch
}

func wantChanges(t *testing.T, watch *Watch, paths ...string) {
	t.Helper()
	remaining := make(map[string]bool)
	for _, path := range paths {
		remaining[path] = true
	}
	deadline := time.After(2 * time.Second)
	for len(remaining) != 0 {
		select {
		case path, ok := <-watch.Changed():
			if !ok || !remaining[path] {
				t.Fatalf("unexpected directory %q (open=%t), waiting for %v", path, ok, remaining)
			}
			delete(remaining, path)
		case err := <-watch.Errors():
			t.Fatalf("directory watch failed: %v", err)
		case <-deadline:
			t.Fatalf("timed out waiting for %v", remaining)
		}
	}
}

// x36b.19: exercise the four mailbox transitions on native directory watches.
// A prior implementation reported child paths on Linux and replayed one
// change until overflow on macOS.
func TestMailboxDirectoryChanges(t *testing.T) {
	root := t.TempDir()
	stage := makeDir(t, filepath.Join(root, "tmp"))
	inboxNew := makeDir(t, filepath.Join(root, "inbox", "new")) + "/"
	inboxCur := makeDir(t, filepath.Join(root, "inbox", "cur"))
	sent := makeDir(t, filepath.Join(root, "outbox", "sent"))
	receipts := makeDir(t, filepath.Join(root, "receipts"))
	watch := openWatch(t, inboxNew, inboxCur, sent, receipts)

	newMessage := filepath.Join(inboxNew, "message")
	renameEntry(t, writeEntry(t, stage, "message"), newMessage)
	wantChanges(t, watch, inboxNew)

	renameEntry(t, newMessage, filepath.Join(inboxCur, "message"))
	wantChanges(t, watch, inboxNew, inboxCur)

	renameEntry(t, writeEntry(t, stage, "sent"), filepath.Join(sent, "message"))
	wantChanges(t, watch, sent)

	renameEntry(t, writeEntry(t, stage, "receipt"), filepath.Join(receipts, "message"))
	wantChanges(t, watch, receipts)
}

func TestOpenRejectsSymlinksAndMissingDirectories(t *testing.T) {
	root := t.TempDir()
	dir := makeDir(t, filepath.Join(root, "dir"))
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, link + "/", filepath.Join(root, "missing")} {
		watch, err := Open([]string{dir, path})
		if watch != nil {
			_ = watch.Close()
		}
		if err == nil || watch != nil {
			t.Fatalf("watching %q: watch=%v err=%v", path, watch, err)
		}
	}
}

// x36b.19: replacing a directory used to keep its old inode active under
// the same pathname. A native loss must retire only the affected directory.
func TestDirectoryLoss(t *testing.T) {
	for _, method := range []string{"remove", "replace"} {
		t.Run(method, func(t *testing.T) {
			root := t.TempDir()
			path := makeDir(t, filepath.Join(root, "affected"))
			other := makeDir(t, filepath.Join(root, "other"))
			watch := openWatch(t, path, other)

			old := path + "-old"
			if method == "replace" {
				renameEntry(t, path, old)
				makeDir(t, path)
			} else if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-watch.Errors():
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("wrong loss error: %v", err)
				}
			case changed := <-watch.Changed():
				t.Fatalf("directory loss emitted a change for %q", changed)
			case <-time.After(2 * time.Second):
				t.Fatal("directory loss produced no error")
			}

			if method == "replace" {
				writeEntry(t, old, "retired")
				writeEntry(t, path, "replacement")
			}
			writeEntry(t, other, "live")
			wantChanges(t, watch, other)
		})
	}
}

func TestCloseWhileChangesFlow(t *testing.T) {
	dir := t.TempDir()
	watch := openWatch(t, dir)
	written := make(chan error, 1)
	go func() {
		for index := range 64 {
			if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(index)), []byte("mail"), 0o600); err != nil {
				written <- err
				return
			}
		}
		written <- nil
	}()
	wantChanges(t, watch, dir)
	closed := make(chan error, 2)
	go func() { closed <- watch.Close() }()
	go func() { closed <- watch.Close() }()
	deadline := time.After(2 * time.Second)
	for range 2 {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("Close did not join the native watch")
		}
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	for range watch.Changed() {
	}
	for err := range watch.Errors() {
		t.Errorf("closing produced an error: %v", err)
	}
}

// x36b.19 integration: the board closes an old watch and drains its
// changes when installing a new directory set. Preserve the final native
// change even when the stop pipe becomes ready in the same batch.
func TestClosePreservesReadyChange(t *testing.T) {
	dir := t.TempDir()
	watch := openWatch(t, dir)
	makeDir(t, filepath.Join(dir, "arrived"))
	if err := watch.Close(); err != nil {
		t.Fatal(err)
	}
	if changed, ok := <-watch.Changed(); !ok || changed != dir {
		t.Fatalf("closed watch reported %q (open=%t), want %q", changed, ok, dir)
	}
}

// x36b.19: a queued terminal overflow used to be skipped by channel teardown.
// Fill the actual notification stream without reading it, then check that
// the overflow survives shutdown.
func TestOverflowReportsError(t *testing.T) {
	dir := t.TempDir()
	watch := openWatch(t, dir)
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	pending := watch.Changed()
	tick := time.NewTicker(100 * time.Microsecond)
	defer tick.Stop()
	for index := range cap(pending) {
		writeEntry(t, dir, strconv.Itoa(index))
		for len(pending) <= index {
			select {
			case <-tick.C:
			case <-deadline.C:
				t.Fatalf("directory change %d was missed", index)
			}
		}
	}
	writeEntry(t, dir, "overflow")
	select {
	case err := <-watch.Errors():
		if !errors.Is(err, errOverflow) {
			t.Fatalf("expected overflow after queue filled, got %v", err)
		}
	case <-deadline.C:
		t.Fatal("full directory queue did not report overflow")
	}
	for range pending {
	}
	if err, ok := <-watch.Errors(); ok {
		t.Fatalf("unexpected error after terminal overflow: %v", err)
	}
}
