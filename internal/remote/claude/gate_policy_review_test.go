package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateHookDeniesRepositoryFactFailure(t *testing.T) {
	// Regression: a discovery error must not fall through to ordinary
	// harness permissions or an ask built on an unverified repository.
	home := t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload("relative", "git push origin feature")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "deny" {
		t.Fatalf("relative repository path = %q; want deny", output.String())
	}
}

func TestGateHookRefusesMismatchedSessionPins(t *testing.T) {
	// Repository policy selection uses the same session-pin model as the CLI.
	// A claimed AM_ROOT must not silently replace the session's root.
	home, root, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_SESSION", "other-session")
	t.Setenv("AM_BASE_ROOT", filepath.Join(root, "base"))
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "session context mismatch") {
		t.Fatalf("mismatched session root = %q, %q; want denial", decision, reason)
	}
	t.Setenv("AM_ROOT", "")
	output.Reset()
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, reason = gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "session context mismatch") {
		t.Fatalf("native escape with a session pin = %q, %q; want denial", decision, reason)
	}
	t.Setenv("AM_ROOT", filepath.Join(t.TempDir(), "missing"))
	output.Reset()
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, reason = gateResponse(t, output.String())
	if decision != "deny" || reason == "" {
		t.Fatalf("missing root = %q, %q; want an explained denial", decision, reason)
	}
}
