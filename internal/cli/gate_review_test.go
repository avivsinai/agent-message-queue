package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func clearGatePinForTest(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGateCheckRejectsAbandonedRootPin(t *testing.T) {
	home := nativeGatePolicyForScopeTest(t)
	t.Setenv("HOME", home)
	base := t.TempDir()
	child := filepath.Join(base, "fleet")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_BASE_ROOT", base)
	t.Setenv("AM_SESSION", "fleet")
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	childID, err := fsq.StableTreeIdentity(child)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_BASE_ROOT_ID", baseID)
	t.Setenv("AM_ROOT_ID", childID)
	if _, err := loadGatePolicy("", false); err == nil {
		t.Fatal("empty root accepted an abandoned queue/session pin")
	}
}

func nativeGatePolicyForScopeTest(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte(`{"enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestGateCheckDoesNotTrustStdinOwnerChannel(t *testing.T) {
	for _, key := range []string{"AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", nativeGatePolicyForScopeTest(t))
	payload, err := json.Marshal(map[string]any{
		"session_id": "harness-1", "cwd": t.TempDir(), "tool_name": "Bash",
		"tool_input": map[string]string{"command": testGateMergeCommand}, "owner_channel": "terminal",
	})
	if err != nil {
		t.Fatal(err)
	}
	result := checkGateForTest(t, string(payload), "")
	if result.Decision != gate.Deny || !strings.Contains(result.Reason, "owner channel") {
		t.Fatalf("stdin owner channel was accepted: %+v", result)
	}
	result = checkGateForTest(t, string(payload), "terminal")
	if result.Decision != gate.Ask {
		t.Fatalf("trusted caller channel was not used: %+v", result)
	}
}

func TestGateStatusHelpListsAllFlags(t *testing.T) {
	var output bytes.Buffer
	if err := runGateStatus([]string{"--help"}, &output); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--json", "--harness", "Options:"} {
		if !strings.Contains(output.String(), flag) {
			t.Errorf("help omits %q: %s", flag, output.String())
		}
	}
}
