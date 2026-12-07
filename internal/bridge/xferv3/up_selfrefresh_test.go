//go:build darwin || linux

package xferv3

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestHoldPIDWritesVersionBesidePID(t *testing.T) {
	root := t.TempDir()
	wantVersion := "0.225.0"
	if err := HoldPID(root, wantVersion, func() error {
		data, err := os.ReadFile(filepath.Join(root, "bridge", "up.pid"))
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("%d\nversion=%s\n", os.Getpid(), wantVersion)
		if string(data) != want {
			t.Fatalf("up.pid = %q, want %q", data, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
