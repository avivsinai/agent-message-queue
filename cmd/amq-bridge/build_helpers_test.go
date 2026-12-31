package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

var bridgeTestDir string

var bridgeBinaryForTest = sync.OnceValues(func() (string, error) {
	bin := filepath.Join(bridgeTestDir, "amq-bridge")
	if err := testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{Output: bin, Packages: []string{"."}}); err != nil {
		_ = os.RemoveAll(bridgeTestDir)
		return "", fmt.Errorf("go build: %w", err)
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
