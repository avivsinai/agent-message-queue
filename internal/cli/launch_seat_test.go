package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLaunchSeatReplaceFlagsHelpAndCallerGuard(t *testing.T) {
	// --help carries both required contract lines (live seats refused; session-scoped trust).
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "replace", "--help"})
	})
	if err != nil {
		t.Fatalf("launch seat replace --help = %v", err)
	}
	for _, want := range []string{
		"--keep-conversation",
		"Resume the saved conversation during replacement",
		"Live seats are refused; exit the seat first",
		"Trust confirmation is scoped to the selected session",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("--help missing %q:\n%s", want, out)
		}
	}

	// Usage validation: missing --handle, --wait without --stop, blank --if-generation.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing handle", []string{"seat", "replace", "--session", "demo"}},
		{"wait without stop", []string{"seat", "replace", "--session", "demo", "--handle", "coder", "--wait", "5s"}},
		{"blank if-generation", []string{"seat", "replace", "--session", "demo", "--handle", "coder", "--if-generation", " "}},
		{"unknown subcommand", []string{"seat", "destroy", "--session", "demo", "--handle", "coder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := runLaunch(tc.args); GetExitCode(err) != ExitUsage {
				t.Fatalf("runLaunch(%v) exit=%d err=%v, want ExitUsage", tc.args, GetExitCode(err), err)
			}
		})
	}

	// Caller inside target session (with valid managed pin for demo) refuses with exit 6 caller_in_target_session.
	project, _ := launchCLIFixture(t, "demo")
	base := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envSession, "demo")
	t.Setenv(envBaseRoot, base)
	t.Setenv(envRoot, filepath.Join(base, "demo"))
	t.Setenv(envMe, "lead")
	jsonOut, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "replace", "--session", "demo", "--handle", "coder", "--dry-run", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("caller inside session exit=%d err=%v, want ExitActionRequired (out=%s)", GetExitCode(err), err, jsonOut)
	}
	var payload launch.SeatReplaceResult
	if decErr := json.Unmarshal([]byte(jsonOut), &payload); decErr != nil {
		t.Fatalf("decode JSON %q: %v", jsonOut, decErr)
	}
	if payload.Schema != launch.SeatSchema || payload.Reason != "caller_in_target_session" || payload.ExitCode != ExitActionRequired || !payload.ActionRequired {
		t.Fatalf("caller_in_target_session JSON = %+v", payload)
	}
}

func TestLaunchSeatReplacePrintsSeatStatusWarning(t *testing.T) {
	out, _, err := captureEnvOutput(t, func() error {
		return writeLaunchSeatReplaceSuccess(launch.SeatReplaceResult{Handle: "coder", Outcome: "replaced", Warning: "seat status disabled: test"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "  coder: seat status disabled: test\nreplaced\n" {
		t.Fatalf("output = %q", out)
	}
}

func TestLaunchSeatRemoveFlagsHelpAndCallerGuard(t *testing.T) {
	// --help carries the required declaration-first contract line.
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "remove", "--help"})
	})
	if err != nil {
		t.Fatalf("launch seat remove --help = %v", err)
	}
	for _, want := range []string{
		"Remove the handle from .amq/launch.json first; seat remove refuses while it is still declared.",
		"Live seats are refused; exit the seat first",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("--help missing %q:\n%s", want, out)
		}
	}

	// Usage validation: --abandon-failed is rejected with exit 2 on seat remove.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing handle", []string{"seat", "remove", "--session", "demo"}},
		{"wait without stop", []string{"seat", "remove", "--session", "demo", "--handle", "coder", "--wait", "5s"}},
		{"blank if-generation", []string{"seat", "remove", "--session", "demo", "--handle", "coder", "--if-generation", " "}},
		{"abandon-failed rejected", []string{"seat", "remove", "--session", "demo", "--handle", "coder", "--abandon-failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := runLaunch(tc.args); GetExitCode(err) != ExitUsage {
				t.Fatalf("runLaunch(%v) exit=%d err=%v, want ExitUsage", tc.args, GetExitCode(err), err)
			}
		})
	}

	// Caller inside target session refuses with exit 6 caller_in_target_session and operation=remove.
	project, _ := launchCLIFixture(t, "demo")
	base := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envSession, "demo")
	t.Setenv(envBaseRoot, base)
	t.Setenv(envRoot, filepath.Join(base, "demo"))
	t.Setenv(envMe, "lead")
	jsonOut, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "remove", "--session", "demo", "--handle", "coder", "--dry-run", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("caller inside session exit=%d err=%v, want ExitActionRequired (out=%s)", GetExitCode(err), err, jsonOut)
	}
	var payload launch.SeatReplaceResult
	if decErr := json.Unmarshal([]byte(jsonOut), &payload); decErr != nil {
		t.Fatalf("decode JSON %q: %v", jsonOut, decErr)
	}
	if payload.Schema != launch.SeatSchema || payload.Operation != launch.SeatOpRemove || payload.Reason != "caller_in_target_session" || payload.ExitCode != ExitActionRequired || !payload.ActionRequired {
		t.Fatalf("caller_in_target_session JSON = %+v", payload)
	}
}
