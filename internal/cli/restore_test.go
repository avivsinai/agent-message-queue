//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type restoreTestReport struct {
	DryRun   bool        `json:"dry_run"`
	Sessions []resumeRow `json:"sessions"`
}

func runRestoreTestCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := captureEnvOutput(t, func() error { return Run(args, "test") })
	return out, err
}

func decodeRestoreTestReport(t *testing.T, out string) restoreTestReport {
	t.Helper()
	var report restoreTestReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("restore JSON = %s, decode=%v", out, err)
	}
	return report
}

func refuseRestoreTestServices(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	marker := filepath.Join(bin, "invoked")
	for _, name := range []string{"amq-board", "amq-remote"} {
		script := "#!/bin/sh\nprintf '%s\\n' '" + name + "' >> '" + marker + "'\nexit 99\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		if data, err := os.ReadFile(marker); err == nil {
			t.Fatalf("restore invoked a service: %s", data)
		}
	})
}

func TestRestoreDryRunMatchesLaunchResumeAll(t *testing.T) {
	_, backend, _ := prepareDelegatedResumeCLI(t)
	refuseRestoreTestServices(t)
	restoreOut, restoreErr := runRestoreTestCommand(t, "restore", "--dry-run", "--json")
	resumeOut, _, resumeErr := captureEnvOutput(t, func() error {
		return runLaunchResumeAll([]string{"--all", "--dry-run", "--json"})
	})
	if restoreErr != nil || resumeErr != nil || restoreOut != resumeOut || backend.focused != 0 {
		t.Fatalf("restore = %s, %v; batch resume = %s, %v; focuses=%d", restoreOut, restoreErr, resumeOut, resumeErr, backend.focused)
	}
	report := decodeRestoreTestReport(t, restoreOut)
	if !report.DryRun || len(report.Sessions) != 1 || report.Sessions[0].Status != "eligible" {
		t.Fatalf("restore report = %+v", report)
	}
}

func TestRestoreApplyIsSafeToRepeat(t *testing.T) {
	backend, root, before, holder := prepareLiveRecoveredBootCLI(t)
	refuseRestoreTestServices(t)
	out, err := runRestoreTestCommand(t, "restore", "--json")
	if err != nil || backend.focused != 0 {
		t.Fatalf("restore apply = %s, %v; focuses=%d", out, err, backend.focused)
	}
	current, err := launch.LoadBinding(root)
	if err != nil || current.BootID != holder.BootID || current.BootID == before.BootID {
		t.Fatalf("restore binding = %+v, error=%v", current, err)
	}
	out, err = runRestoreTestCommand(t, "restore", "--json")
	if err != nil {
		t.Fatalf("repeated restore = %s, %v", out, err)
	}
	report := decodeRestoreTestReport(t, out)
	if len(report.Sessions) != 1 || report.Sessions[0].Status != "skipped" {
		t.Fatalf("repeated restore report = %+v", report)
	}
}

func TestRestoreApplyReportsFailedSeat(t *testing.T) {
	_, backend, root := prepareDelegatedResumeCLI(t)
	seedResumeTestWake(t, root)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	out, err := runRestoreTestCommand(t, "restore", "--json")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("restore failure = %s, %v", out, err)
	}
	report := decodeRestoreTestReport(t, out)
	if len(report.Sessions) != 1 {
		t.Fatalf("restore failure report = %+v", report)
	}
	row := report.Sessions[0]
	if row.Status != "action_required" || row.Reason != "seat_recovery_unavailable" || backend.focused != 0 || len(row.Seats) != 1 || row.Seats[0].Status != "not_attempted" {
		t.Fatalf("restore failure row = %+v, focuses=%d", row, backend.focused)
	}
}

func TestRestoreFlagSet(t *testing.T) {
	_, _, _ = prepareDelegatedResumeCLI(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "positional", args: []string{"team"}},
		{name: "all", args: []string{"--all"}},
		{name: "session", args: []string{"--session", "collab", "--if-generation", "token"}},
		{name: "generation", args: []string{"--if-generation", "token"}},
		{name: "unknown", args: []string{"--unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runRestoreTestCommand(t, append([]string{"restore"}, tc.args...)...)
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("restore %s = %s, %v", tc.name, out, err)
			}
		})
	}
	out, err := runRestoreTestCommand(t, "restore", "--help")
	if err != nil || !strings.Contains(out, "amq restore [--dry-run] [--json]") || !strings.Contains(out, "Unindexed pre-upgrade roots") {
		t.Fatalf("restore help = %s, %v", out, err)
	}
}
