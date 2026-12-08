//go:build darwin || linux

package hookfile

import (
	"bytes"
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

func TestUninstallPreservesPreexistingEmptyChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	raw := []byte("{\n  \"ordered\": 9007199254740993,\n  \"hooks\": {\n    \"Notification\": [],\n    \"Stop\": []\n  }\n}\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	const marker = "AMQ_SEAT_STATUS_HOOK=1"
	if _, err := InstallCommandHooksAt(path, []CommandHook{{Event: "Notification", Marker: marker, Command: marker + " true", Timeout: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := UninstallCommandHooksAt(path, marker, []string{"Notification"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("pre-existing empty chain changed on uninstall:\nbefore: %s\nafter:  %s", raw, got)
	}
}
