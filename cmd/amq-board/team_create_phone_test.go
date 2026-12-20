package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
)

func TestTeamCreateStartLinksConfiguredPhone(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	t.Setenv(binding.EnvPath, filepath.Join(os.Getenv("HOME"), ".amq", "remote", "binding.json"))
	machineDir := filepath.Join(os.Getenv("HOME"), ".amq", "remote", "machine", "pending")
	key, err := bodykey.Mint(machineDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(machineDir, filepath.Join(filepath.Dir(machineDir), key.PublicKeyHex())); err != nil {
		t.Fatal(err)
	}
	ops := newTeamTestOperations(t, f.base, false, &f.applyCall)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, ops, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason != "" || f.applyCall != 1 {
		t.Fatalf("Start result = %+v, apply calls = %d", result, f.applyCall)
	}

	all, err := binding.List()
	if err != nil || len(all) != 2 {
		t.Fatalf("phone bindings = %+v, %v", all, err)
	}
	handles := []string{all[0].Handle, all[1].Handle}
	slices.Sort(handles)
	if !slices.Equal(handles, []string{"alpha-1", "alpha-lead"}) {
		t.Fatalf("phone binding handles = %v", handles)
	}
	for _, b := range all {
		if !b.Mailbox() || b.Root != filepath.Join(f.base, "alpha") || b.Harness != "claude" {
			t.Fatalf("phone binding = %+v", b)
		}
	}
	roster, err := config.LoadConfig(filepath.Join(f.base, "alpha", "meta", "config.json"))
	if err != nil || !slices.Contains(roster.Agents, "buzz") {
		t.Fatalf("child roster = %+v, %v", roster, err)
	}
}
