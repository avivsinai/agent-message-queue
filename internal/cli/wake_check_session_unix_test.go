//go:build darwin || linux

package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// agent-message-queue-76m2: the board's session-qualified wake check command
// must resolve and inspect the named child's wake root.
func TestWakeCheckSessionFlagTargetsNamedSession(t *testing.T) {
	base := t.TempDir()
	target := sessionRoot(t, base, "s1", "worker")
	baseRoot := strings.TrimSuffix(target, "/s1")
	t.Setenv("AM_ROOT", baseRoot)
	t.Setenv("AM_BASE_ROOT", baseRoot)

	out, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{
			"--me", "worker",
			"--session", "s1",
			"--json",
		})
	})
	if err != nil {
		t.Fatalf("wake check --session: %v", err)
	}
	var got wakeCheckWire
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode wake check JSON: %v\n%s", err, out)
	}
	if got.Root != canonicalWakeRoot(target) {
		t.Fatalf("root = %q, want session root %q", got.Root, canonicalWakeRoot(target))
	}
}
