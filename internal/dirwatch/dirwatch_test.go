package dirwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMailboxDirectoryChanges(t *testing.T) {
	root := t.TempDir()
	paths := []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"}
	for _, name := range paths {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var watch *Watcher
	var err error
	for i := range paths {
		paths[i] = filepath.Join(root, paths[i])
	}
	if watch, err = Open(paths); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	write := func(dir string) string {
		file := filepath.Join(dir, "message")
		if err := os.WriteFile(file, []byte("message"), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	move := func(from, to string) {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	message := write(paths[0])
	move(message, filepath.Join(paths[1], "message"))
	move(filepath.Join(paths[1], "message"), filepath.Join(paths[0], "message"))
	write(paths[2])
	write(paths[3])
	seen := map[string]bool{}
	timeout := time.After(5 * time.Second)
	for len(seen) < len(paths) {
		select {
		case dir, ok := <-watch.Events:
			if !ok {
				t.Fatal("event stream closed before every operation")
			}
			for _, path := range paths {
				if samePath(t, dir, path) {
					seen[path] = true
				}
			}
		case err := <-watch.Errors:
			t.Fatal(err)
		case <-timeout:
			t.Fatalf("directory events timed out after %v; dirs=%v", timeout, seen)
		}
	}
}

func samePath(t *testing.T, a, b string) bool {
	t.Helper()
	x, err := filepath.EvalSymlinks(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := filepath.EvalSymlinks(b)
	if err != nil {
		t.Fatal(err)
	}
	return x == y
}

func TestOpenRejectsSymlinksAndMissingDirectories(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(root, "missing")} {
		watch, err := Open([]string{path})
		if watch != nil {
			_ = watch.Close()
			t.Fatalf("watch for rejected path %s did not fail", fmt.Sprint(err))
		}
		if err == nil {
			t.Fatal("missing expected rejection")
		}
	}
}
