//go:build unix

package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found up leaked its hold when registry setup failed.
func TestUpReleasesAdmissionOnRegistryError(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := up([]string{"--root", root, "--registry", filepath.Join(blocked, "registry.json"), "--fake"}, io.Discard, io.Discard, func(string) spawner { t.Fatal("spawned before registry"); return nil })
	if err == nil || !strings.Contains(err.Error(), "prepare registry directory") {
		t.Fatalf("expected registry error after queue setup: %v", err)
	}
	if err := fsq.EnsureAgentDirs(root, "late"); !errors.Is(err, zapfence.ErrUnadmitted) {
		t.Fatalf("leaked admission: %v", err)
	}
}
