//go:build !windows

package launch

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
)

// Opt-in proof of provider-assigned identity, without an application window,
// UI dialog, model turn, or shell-environment overlay. The binary is agy;
// its own credential setup is an operator prerequisite. Subagents never set
// AMQ_AGY_LIVE themselves (hard-denied by the agent harness anyway).
func TestAgyIdentityLive(t *testing.T) {
	if os.Getenv("AMQ_AGY_LIVE") != "1" {
		t.Skip("set AMQ_AGY_LIVE=1 explicitly after configuring agy")
	}
	home := t.TempDir()
	var err error
	exe := os.Getenv("AMQ_AGY_EXECUTABLE")
	if exe == "" {
		exe, err = exec.LookPath("agy")
		if err != nil {
			t.Skipf("no agy binary: %v", err)
		}
	}
	// The tested process sees an isolated HOME inherited with its normal
	// shell config, not a launch declaration or anonymity-derived identity.
	t.Setenv("HOME", home)
	event, err := agyidentity.Acquire(context.Background(), exe, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if event.Event != "init" || event.ConversationID == "" || !validUUID(event.ConversationID) {
		t.Fatalf("invalid init identity: %#v", event)
	}
	// The exact saved id could be supplied here. No new synthetic turn is
	// sent to a provider for an expiry/continuation error (observed case A).
	var parsed struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal(event.Raw, &parsed); err != nil || parsed.Event != "init" {
		t.Fatalf("captured init is not raw provider output: %q", event.Raw)
	}
	snapshot := filepath.Join(t.TempDir(), "init.jsonl")
	if err := os.WriteFile(snapshot, append(event.Raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(snapshot)
	if err != nil || !strings.Contains(string(data), event.ConversationID) {
		t.Fatalf("raw init capture = %q, %v", data, err)
	}
}
