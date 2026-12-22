package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var bridgeBinaryForTest = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "amq-bridge-test-bin-")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "amq-bridge")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("go build: %w\n%s", err, output)
	}
	return bin, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if bin, err := bridgeBinaryForTest(); err == nil {
		_ = os.RemoveAll(filepath.Dir(bin))
	}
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
