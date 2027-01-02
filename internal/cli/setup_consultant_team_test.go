package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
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
	if result.Status != "preview" {
		t.Fatalf("consultant team setup status = %q", result.Status)
	}
	fleetData, err := os.ReadFile(fleet)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := launch.ParseProjectConfig(fleet, fleetData)
	if err != nil {
		t.Fatal(err)
	}
	expectedAgents := slices.Clone(plan.Agents)
	if !reflect.DeepEqual(result.Preview.Agents, expectedAgents) {
		t.Fatalf("consultant team setup agents = %+v, want %+v", result.Preview.Agents, expectedAgents)
	}
	withoutRoles := result.Preview
	withoutRoles.Agents = slices.Clone(result.Preview.Agents)
	for i := range withoutRoles.Agents {
		withoutRoles.Agents[i].LaunchRole = ""
	}
	digest, err := setupPreviewDigest(withoutRoles)
	if err != nil || digest != result.Preview.Digest {
		t.Fatalf("seat identity changed setup approval digest: got %q, want %q, err=%v", digest, result.Preview.Digest, err)
	}
}
