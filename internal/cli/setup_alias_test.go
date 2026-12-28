package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Regression (agent-message-queue-4wdi): a Pi executable alias declared in
// harnesses.json reached preview authority as an unknown provider because
// the preview loop only called ManagedProvider when the adapter was empty.
// A declared alias in the adapter field was passed to PartitionStaticProviderArgs
// as-is, and the unknown provider name caused a refusal.
func TestSetupPreviewResolvesDeclaredPiExecutableAlias(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	home := os.Getenv("HOME")
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "harnesses.json"), []byte(`{"aliases":{"work-agent":"pi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build a fleet file that uses the alias as both adapter and command.
	fleetData, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "team",
		Agents: []launch.ProjectAgentConfig{{
			Handle: "worker", Adapter: "work-agent", Command: []string{"work-agent"}, ResumePolicy: launch.ResumeFresh,
		}},
		Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
	})
	if err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(fleetPath, fleetData, 0o600); err != nil {
		t.Fatal(err)
	}

	// Preview must succeed and show the original command with Pi authority.
	output, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"--fleet", fleetPath, "--root", filepath.Join(t.TempDir(), "hub"), "--launcher-preference", "commands", "--preview", "--json"})
	})
	if err != nil {
		t.Fatalf("preview with declared Pi alias: %v\n%s", err, output)
	}
	var result setupResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("preview JSON: %v\n%s", err, output)
	}
	if result.Status != "preview" {
		t.Fatalf("status = %q, want preview", result.Status)
	}
	// The adapter keeps the declared alias name (the user's identity).
	if len(result.Preview.Agents) != 1 || result.Preview.Agents[0].Adapter != "work-agent" {
		t.Fatalf("agent adapter = %v, want \"work-agent\"", result.Preview.Agents)
	}
	// The command must keep the original alias name.
	if len(result.Preview.Agents[0].Command) != 1 || result.Preview.Agents[0].Command[0] != "work-agent" {
		t.Fatalf("agent command = %v, want [\"work-agent\"]", result.Preview.Agents[0].Command)
	}
	_ = project
}
