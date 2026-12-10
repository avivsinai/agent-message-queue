package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDialConfigRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bin := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg, err := NewDialConfig(root, "linux", "/srv/amq", "/usr/local/bin/amq-bridge", []string{bin, "pod", "--"}, time.Minute, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	path, err := SaveDialConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("dial mode = %v", info.Mode())
	}
	got, err := LoadDialConfig(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if got.Argv[0] != bin || got.Path != os.Getenv("PATH") || got.Timeout != time.Minute || got.Interval != 30*time.Second {
		t.Fatalf("dial = %+v", got)
	}
	if _, err := NewDialConfig(root, "linux", "/srv/amq;rm", "/bin/amq-bridge", []string{bin}, time.Minute, 30*time.Second); err == nil || !strings.Contains(err.Error(), "metacharacters") {
		t.Fatalf("unsafe remote root = %v", err)
	}
	if err := ClearDialConfig(root, "linux"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDialConfig(root, "linux"); !errors.Is(err, ErrDialNotConfigured) {
		t.Fatalf("after clear = %v", err)
	}
}
