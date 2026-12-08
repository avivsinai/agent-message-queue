//go:build darwin || linux

package hookfile

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Regression: agent-message-queue-rnbw and Codex rnbw gate P1. A missing
// binary must be silent; an existing non-executable path must retain the
// shell diagnostic. Existing gate tests cover neither invocation boundary.
func TestAbsentBinaryHookCommandIsSilent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "missing bin")
	cmd := exec.Command("/bin/sh", "-c", GuardAbsentBinary(bin, "", "claude prompt-hook"))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("absent binary hook: %v, output %q", err, out.String())
	}
	if out.Len() != 0 {
		t.Fatalf("absent binary hook output = %q, want none", out.String())
	}

	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'ran\\n'\nexit 23\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	cmd = exec.Command("/bin/sh", "-c", GuardAbsentBinary(bin, "", "claude prompt-hook"))
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err == nil {
		t.Fatal("a present binary's failure was swallowed")
	} else if status := cmd.ProcessState.ExitCode(); status != 23 {
		t.Fatalf("present binary exit = %d, want 23; output %q; error %v", status, out.String(), err)
	}
	if got := out.String(); got != "ran\n" {
		t.Fatalf("present binary output = %q, want the receiver's output", got)
	}

	if err := os.Chmod(bin, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	cmd = exec.Command("/bin/sh", "-c", GuardAbsentBinary(bin, "", "claude prompt-hook"))
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err == nil {
		t.Fatal("a file that cannot execute was silently skipped")
	}
	if out.Len() == 0 {
		t.Fatal("a file that cannot execute hid the shell diagnostic")
	}

}

// Regression: S1b peer review B4. Seat-status uninstall must not leave
// unsupported empty event chains behind, and must preserve foreign hooks.
func TestUninstallCommandHooksAtPruneRemovesOnlyEmptyChains(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	ours := `{"matcher":"","hooks":[{"type":"command","command":"AMQ_SEAT_STATUS_HOOK=1 true","timeout":2}]}`
	foreign := `{"matcher":"","hooks":[{"type":"command","command":"operator-hook","timeout":2}]}`
	raw := []byte("{\n  \"ordered\": 9007199254740993,\n  \"hooks\": {\n    \"Notification\": [" + ours + "],\n    \"StopFailure\": [" + ours + "],\n    \"Stop\": [" + foreign + "],\n    \"Untouched\": []\n  }\n}\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallCommandHooksAtPrune(path, "AMQ_SEAT_STATUS_HOOK=1", []string{"Notification", "StopFailure"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(got) {
		t.Fatalf("pruned settings are invalid:\n%s", got)
	}
	for _, removed := range []string{`"Notification"`, `"StopFailure"`} {
		if bytes.Contains(got, []byte(removed)) {
			t.Errorf("empty chain %s remains:\n%s", removed, got)
		}
	}
	for _, kept := range []string{"9007199254740993", `"Stop"`, "operator-hook", `"Untouched": []`} {
		if !bytes.Contains(got, []byte(kept)) {
			t.Errorf("unrelated setting %q was removed:\n%s", kept, got)
		}
	}
}
