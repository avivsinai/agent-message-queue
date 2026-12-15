//go:build unix

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The Homebrew target registration resolves the symlink before File.Inject;
// this is the direct Cellar target that the injector then receives.
func TestFileAdapterInjectRefusesRegisteredExecutableTarget(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "bin", "amq")
	if err := os.Mkdir(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "amq")
	if err := os.Symlink(binary, target); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{}).NormalizeTarget(target); err == nil {
		t.Error("NormalizeTarget() error = nil, want executable target refusal")
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := (File{}).Inject(context.Background(), resolved, "wake"); err == nil {
		t.Error("Inject() error = nil, want executable target refusal")
	}
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("binary mode = %v, want 0755", got)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "binary\n"; got != want {
		t.Fatalf("binary content = %q, want %q", got, want)
	}
}

func TestFileAdapterInjectRefusesFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- (File{}).Inject(ctx, path, "payload")
	}()

	select {
	case err := <-done:
		if !errors.Is(err, ErrTargetNotRegular) {
			t.Fatalf("Inject(FIFO) error = %v, want %v", err, ErrTargetNotRegular)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Inject blocked on FIFO")
	}
}

func TestFileAdapterInjectRefusesSymlinkSwapAfterProbe(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(victim): %v", err)
	}
	target := filepath.Join(dir, "inbox.txt")
	file := File{}
	if err := file.Probe(context.Background(), target); err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if err := os.Symlink(victim, target); err != nil {
		t.Fatalf("Symlink(target): %v", err)
	}
	if err := file.Inject(context.Background(), target, "pwned"); err == nil {
		t.Fatal("Inject(symlink) error = nil, want refuse")
	} else if !errors.Is(err, ErrTargetSymlink) {
		t.Fatalf("Inject(symlink) error = %v, want %v", err, ErrTargetSymlink)
	}
	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatalf("ReadFile(victim): %v", err)
	}
	if got, want := string(data), "keep\n"; got != want {
		t.Fatalf("victim bytes = %q, want %q", got, want)
	}
}
