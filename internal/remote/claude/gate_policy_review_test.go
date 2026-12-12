package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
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

func TestGateHookRootPolicyRequiresQueueScope(t *testing.T) {
	home, root, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.Remove(filepath.Join(home, ".amq", "one-way-actions.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "")
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
		t.Fatalf("root policy without queue scope = %q; want deny", output.String())
	}
}

func TestGateHookRootPolicySurvivesNativeBinding(t *testing.T) {
	for _, nativePolicy := range []bool{false, true} {
		t.Run(map[bool]string{false: "native policy absent", true: "native policy enabled"}[nativePolicy], func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			store, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
			home := os.Getenv("HOME")
			enableGateForTest(t, home)
			if !nativePolicy {
				if err := os.Remove(filepath.Join(home, ".amq", "one-way-actions.json")); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AM_ROOT", root)
			t.Setenv("AM_ME", "seat")
			if err := binding.WriteNamed(binding.Binding{Name: "gate-native", Carrier: binding.CarrierNative, Harness: harnessClaude, Root: t.TempDir(), Target: "fixture-target",
				NativeSession: "fixture-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(gatePayload(t.TempDir(), "gh pr merge 42")), &output); code != 0 {
				t.Fatalf("exit = %d", code)
			}
			if _, decision, reason := gateResponse(t, output.String()); decision != "ask" {
				t.Fatalf("root policy with native binding = %q, %q; want ask", decision, reason)
			}
		})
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
