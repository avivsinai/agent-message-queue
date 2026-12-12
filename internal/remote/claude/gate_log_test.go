package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateDecisionLogFailureDoesNotChangeAsk(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.Mkdir(filepath.Join(home, ".amq", "gate-decisions.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "ask" {
		t.Fatalf("log failure changed decision to %q", decision)
	}
}

func TestGateDecisionLogFailureKeepsOrdinaryAllow(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.Mkdir(filepath.Join(home, ".amq", "gate-decisions.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "make test")), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("allow changed by log failure: code=%d output=%q", code, output.String())
	}
}

func TestGateHookDisabledOrMissingPolicyHasNoLoggingEffect(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		home, cwd := t.TempDir(), t.TempDir()
		enableGateForTest(t, home)
		if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte(`{"enabled":false}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "make test")), &output); code != 0 || output.Len() != 0 {
			t.Fatalf("disabled policy: code=%d output=%q", code, output.String())
		}
		for _, name := range []string{"gate-decisions.jsonl", "gate-decisions.jsonl.lock"} {
			if _, err := os.Stat(filepath.Join(home, ".amq", name)); !os.IsNotExist(err) {
				t.Fatalf("disabled policy created %s: %v", name, err)
			}
		}
	})
	t.Run("missing", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "home")
		enableGateForTest(t, home)
		if err := os.RemoveAll(filepath.Join(home, ".amq")); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if code := RunGateHook(home, strings.NewReader(gatePayload(t.TempDir(), "make test")), &output); code != 0 || output.Len() != 0 {
			t.Fatalf("missing policy: code=%d output=%q", code, output.String())
		}
		if _, err := os.Stat(filepath.Join(home, ".amq")); !os.IsNotExist(err) {
			t.Fatalf("missing policy created an AMQ home: %v", err)
		}
	})
}
