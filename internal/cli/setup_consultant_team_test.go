package cli

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"
)

// Review finding: consultant setup uses the first declared team agent when no dispatch lead is configured.
func TestSetupPreviewAcceptsConsultantTeamFleet(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	fleet := filepath.Join(filepath.Dir(source), "..", "..", "cmd", "amq-board", "testdata", "team_consultant_fleet.json")
	project := setupProjectFixture(t, "claude", "codex", "pi", "agy")
	output, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"--project-root", project, "--root", filepath.Join(project, "hub", "alpha"),
			"--fleet", fleet, "--default-session", "alpha", "--launcher-preference", "tmux,commands",
			"--no-gitignore", "--json", "--preview"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var result setupResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "preview" || len(result.Preview.Agents) != 4 || result.Preview.Agents[0].Handle != "alpha-lead" || result.Preview.Agents[0].Role != "" {
		t.Fatalf("consultant team setup preview = %+v", result.Preview)
	}
}
