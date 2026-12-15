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

type declaredReentryFixture struct {
	project      string
	state        string
	generation   string
	backend      *rebootFixtureBackend
	adapterCalls int
}

func prepareDeclaredReentry(t *testing.T, boot string) *declaredReentryFixture {
	t.Helper()
	project, state := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	declaredLaunchRecord(t, project, "collab", false)
	factPath := filepath.Join(project, defaultCoopRoot, "collab", launch.DeclaredFactPath)
	savedFact := filepath.Join(t.TempDir(), "declared.json")
	if err := os.Rename(factPath, savedFact); err != nil {
		t.Fatal(err)
	}
	reservationPath := filepath.Join(project, defaultCoopRoot, launch.DeclaredReservationPath("collab"))
	savedReservation := filepath.Join(t.TempDir(), "reservation.json")
	if err := os.Rename(reservationPath, savedReservation); err != nil {
		t.Fatal(err)
	}
	generation, _ := prepareRebootSession(t, project, "collab", boot)
	if err := os.Rename(savedFact, factPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(savedReservation, reservationPath); err != nil {
		t.Fatal(err)
	}
	fixture := &declaredReentryFixture{project: project, state: state, generation: generation, backend: backend}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		fixture.adapterCalls++
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	return fixture
}

func TestDeclaredRecordStopsResumeBeforeReconciliation(t *testing.T) {
	fixture := prepareDeclaredReentry(t, "f1421125-ef57-4914-b4e9-4bf2d1d08950")
	created := fixture.backend.created
	before := declaredLaunchSnapshot(t, fixture.project, fixture.state)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"resume", "--session", "collab", "--if-generation", fixture.generation, "--json"})
	})
	var report struct{ Sessions []resumeRow }
	if json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("resume output = %q, error = %v", out, err)
	}
	row := report.Sessions[0]
	if GetExitCode(err) != ExitActionRequired || row.Status != "action_required" || !strings.Contains(row.Remedy, "has a declared team record") {
		t.Errorf("declared resume = %+v, error = %v", row, err)
	}
	if fixture.backend.created != created || fixture.adapterCalls != 0 {
		t.Errorf("resume reached launch: creates %d -> %d, adapter calls = %d", created, fixture.backend.created, fixture.adapterCalls)
	}
	if after := declaredLaunchSnapshot(t, fixture.project, fixture.state); after != before {
		t.Errorf("declared resume changed files\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestBaseReservationStopsReentryDryRuns(t *testing.T) {
	for _, operation := range []string{"resume", "seat"} {
		t.Run(operation, func(t *testing.T) {
			fixture := prepareDeclaredReentry(t, "current")
			base := filepath.Join(fixture.project, defaultCoopRoot)
			if err := os.Remove(filepath.Join(base, "extensions", "amq-team", "teams", "collab.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(base, "collab", launch.DeclaredFactPath)); err != nil {
				t.Fatal(err)
			}
			args := []string{"resume", "--session", "collab", "--if-generation", fixture.generation, "--dry-run", "--json"}
			if operation == "seat" {
				args = []string{"seat", "replace", "--session", "collab", "--handle", "claude", "--dry-run", "--json"}
			}
			out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "declared team name reservation") {
				t.Fatalf("%s base-reservation dry run = %q, error = %v", operation, out, err)
			}
		})
	}
}

func TestDeclaredRecordStopsSeatReplacementBeforePlanning(t *testing.T) {
	fixture := prepareDeclaredReentry(t, "current")
	created := fixture.backend.created
	before := declaredLaunchSnapshot(t, fixture.project, fixture.state)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "replace", "--session", "collab", "--handle", "claude", "--json"})
	})
	var result launch.SeatReplaceResult
	if decodeErr := json.Unmarshal([]byte(out), &result); decodeErr != nil {
		t.Fatalf("seat replace output = %q, decode = %v, command = %v", out, decodeErr, err)
	}
	remedy := ""
	if result.Remedy != nil {
		remedy = *result.Remedy
	}
	if GetExitCode(err) != ExitActionRequired || result.Reason != "action_required" || !strings.Contains(remedy, "has a declared team record") {
		t.Errorf("declared seat replacement = %+v, remedy = %q, error = %v", result, remedy, err)
	}
	if fixture.backend.created != created || fixture.adapterCalls != 0 {
		t.Errorf("seat replacement reached launch: creates %d -> %d, adapter calls = %d", created, fixture.backend.created, fixture.adapterCalls)
	}
	if after := declaredLaunchSnapshot(t, fixture.project, fixture.state); after != before {
		t.Errorf("declared seat replacement changed files\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
