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
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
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

// Review found pause prevented local registration cleanup on supervisor exit.
func TestUpForgetsRegistrationDuringPause(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "registry.json")
	var pauseErr error
	sp := &fakeSpawner{procs: []fakeProc{{onWait: func() { pauseErr = zapgate.Pause(root) }}}}
	code, err := up([]string{"--root", root, "--registry", path, "--fake"}, io.Discard, io.Discard, func(string) spawner { return sp })
	if err != nil || code != 0 || pauseErr != nil || sp.spawns != 1 {
		t.Fatalf("up: %d %v pause=%v spawns=%d", code, err, pauseErr, sp.spawns)
	}
	file, err := registry.New(path).Load()
	if err != nil || len(file.Entries) != 0 {
		t.Fatalf("registration left behind: %d, %v", len(file.Entries), err)
	}
}

// Review: submit wrote an envelope into a queue that had moved, and that
// envelope then refused the return of the project.
func TestSubmitRefusesAClosedProject(t *testing.T) {
	root := mkTestRoot(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := cli(t, "", "submit", "fake", "--text", "x", "--epoch", "e_1", "--root", root)
	if code != 6 || !strings.Contains(errOut, "ZAP_GATE_CLOSED") {
		t.Fatalf("submit: exit %d, %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "extensions", "remote", "sender")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("submit wrote its spool: %v", err)
	}
}
