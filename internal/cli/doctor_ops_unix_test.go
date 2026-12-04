//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunOpsChecksReportsProvenStartMismatchAsStale(t *testing.T) {
	root := secureTempDirForTest(t)
	writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          4242,
		ProcessStart: "recorded-start",
		BootID:       "same-boot",
		Executable:   "/opt/homebrew/bin/amq",
	})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{
			PID:        pid,
			Running:    true,
			StartToken: "actual-start",
			BootID:     "same-boot",
			Executable: "/opt/homebrew/bin/amq",
			Args:       []string{"amq", "wake", "--root", root, "--me", "codex"},
		}
	})

	result := runOpsChecks(root, "test", false)
	if len(result.WakeLocks) != 1 {
		t.Fatalf("wake lock count = %d, want 1", len(result.WakeLocks))
	}
	got := result.WakeLocks[0]
	if got.Status != string(wakeLockStale) || got.Reason != "process start time mismatch" {
		t.Fatalf("unexpected wake lock: %#v", got)
	}
}

func TestRunOpsChecksFixRemovesProvenStartMismatch(t *testing.T) {
	root := secureTempDirForTest(t)
	lockPath := writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          4242,
		ProcessStart: "recorded-start",
		BootID:       "same-boot",
		Executable:   "/opt/homebrew/bin/amq",
	})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{
			PID:        pid,
			Running:    true,
			StartToken: "actual-start",
			BootID:     "same-boot",
			Executable: "/opt/homebrew/bin/amq",
			Args:       []string{"amq", "wake", "--root", root, "--me", "codex"},
		}
	})

	result := runOpsChecks(root, "test", true)
	if len(result.WakeLocks) != 1 {
		t.Fatalf("wake lock count = %d, want 1", len(result.WakeLocks))
	}
	got := result.WakeLocks[0]
	if got.Status != "fixed" || !got.Removed {
		t.Fatalf("unexpected wake lock fix result: %#v", got)
	}
	if strings.Contains(got.NextAction, "remove the proven-stale lock") {
		t.Fatalf("fixed wake advertised stale-lock removal again: %#v", got)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("proven stale lock still exists: %v", err)
	}
}

// cyhp: a running seat spent hours typing new doorbells with its bridge unloaded.
func TestDoctorReportsUnloadedPiBridgeForNewMail(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	clearDoctorSessionPin(t)
	dir := filepath.Join(root, "agents", "notifier", "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.liveness")
	record := `{"protocol":"amq:pi-bridge:v1","live":false,"pid":4343,"upgrade":"reload the updated extension"}`
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	unloaded := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, unloaded, unloaded); err != nil {
		t.Fatal(err)
	}

	output, err := captureEnvStdout(t, func() error {
		return runDoctor([]string{"--root", root, "--ops", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Ops struct {
			Agents []struct {
				Handle   string
				PiBridge string `json:"pi_bridge"`
			}
			Hints []opsHint
		}
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	var bridge string
	for _, agent := range report.Ops.Agents {
		if agent.Handle == "notifier" {
			bridge = agent.PiBridge
		}
	}
	if bridge != "unloaded" {
		t.Errorf("notifier pi_bridge = %q, want unloaded", bridge)
	}
	var warnings []string
	for _, hint := range report.Ops.Hints {
		if hint.Code == "pi_bridge_unloaded" {
			warnings = append(warnings, hint.Message)
			if hint.Status != "warn" {
				t.Errorf("hint status = %q, want warn", hint.Status)
			}
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "not loaded since 2h") ||
		!strings.Contains(warnings[0], "new mail is typed in the terminal once per mail group and not repeated") ||
		!strings.Contains(warnings[0], "reload the updated extension") {
		t.Errorf("unloaded bridge warnings = %q", warnings)
	}
}
