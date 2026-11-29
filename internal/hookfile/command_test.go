//go:build darwin || linux

package hookfile

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Regression: agent-message-queue-rnbw. During a binary upgrade, a remote prompt hook printed
// the shell's not-found error and exited 127. Existing tests exercise hook
// gates and receivers, not an installed invocation with its binary absent.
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
}
