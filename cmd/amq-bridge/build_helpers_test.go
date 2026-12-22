package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var bridgeTestDir string

var bridgeBinaryForTest = sync.OnceValues(func() (string, error) {
	bin := filepath.Join(bridgeTestDir, "amq-bridge")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(bridgeTestDir)
		return "", fmt.Errorf("go build: %w\n%s", err, output)
	}
	return bin, nil
})

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "amq-bridge-test-bin-")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bridgeTestDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func buildBridgeBinary(t *testing.T) string {
	t.Helper()
	bin, err := bridgeBinaryForTest()
	if err != nil {
		t.Fatalf("build bridge: %v", err)
	}
	return bin
}
