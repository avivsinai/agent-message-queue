package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type setupOpenCodeFixtureAdapter struct{}

func (setupOpenCodeFixtureAdapter) Name() string             { return launch.OpenCodeProvider }
func (setupOpenCodeFixtureAdapter) Mode() launch.AdapterMode { return launch.AdapterModeUnsupported }
func (setupOpenCodeFixtureAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{
		Provider: launch.OpenCodeProvider, Mode: launch.AdapterModeUnsupported,
		Available: true, Executable: "/outside/opencode", ProviderVersion: "2.6.7", Fresh: true,
	}
}
func (setupOpenCodeFixtureAdapter) PlanFresh(launch.PlanRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{}, nil
}
func (setupOpenCodeFixtureAdapter) PlanResume(launch.ResumeRequest) (launch.AgentPlan, error) {
	return launch.AgentPlan{}, nil
}
func (setupOpenCodeFixtureAdapter) CaptureIdentity(launch.CaptureRequest) launch.CaptureResult {
	return launch.CaptureResult{State: launch.CaptureUnsupported, Reason: launch.CaptureReasonEvidenceSource}
}
func (setupOpenCodeFixtureAdapter) ValidateCommittedConfig(req launch.CommittedConfigRequest) error {
	return launch.NewOpenCodeAdapter("").ValidateCommittedConfig(req)
}

func TestSetupOpenCodeWritesFreshACPPresetAndValidatesWrapperFleet(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	oldAdapters := setupHarnessAdapters
	setupHarnessAdapters = func() []launch.HarnessAdapter {
		return []launch.HarnessAdapter{setupOpenCodeFixtureAdapter{}}
	}
	t.Cleanup(func() { setupHarnessAdapters = oldAdapters })

	t.Chdir(project)
	out, err := captureStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "opencode", "--default-session", "gpu", "--launcher-preference", "commands", "--json"})
	})
	if err != nil {
		t.Fatalf("runSetup opencode: %v", err)
	}
	var res setupResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("unmarshal setup result: %v\n%s", err, out)
	}
	if len(res.Preview.Agents) != 1 {
		t.Fatalf("agents = %#v; want 1 opencode agent", res.Preview.Agents)
	}
	got := res.Preview.Agents[0]
	if got.Handle != "opencode" || got.Adapter != launch.OpenCodeProvider || got.ResumePolicy != launch.ResumeFresh || !slices.Equal(got.Command, []string{"opencode", "acp"}) {
		t.Fatalf("opencode agent = %#v; want adapter=opencode command=[opencode acp] resume_policy=fresh", got)
	}

	// A second setup validates the saved command without its executable.
	rerunOut, err := captureStdout(t, func() error {
		return runSetup([]string{"-y", "--launcher-preference", "commands", "--json"})
	})
	if err != nil {
		t.Fatalf("second runSetup opencode: %v", err)
	}
	var rerun setupResult
	if err := json.Unmarshal([]byte(rerunOut), &rerun); err != nil {
		t.Fatalf("unmarshal second setup result: %v\n%s", err, rerunOut)
	}
	if len(rerun.Preview.Agents) != 1 || !slices.Equal(rerun.Preview.Agents[0].Command, got.Command) {
		t.Fatalf("second setup agents = %#v; want unchanged command %q", rerun.Preview.Agents, got.Command)
	}

	// Fleet declaration includes a second seat behind a host wrapper.
	fleetFile := filepath.Join(t.TempDir(), "fleet.json")
	fleetJSON := `{
  "schema": 1,
  "default_session": "gpu",
  "agents": [
    {
      "handle": "coder1",
      "adapter": "opencode",
      "command": ["opencode", "acp"],
      "resume_policy": "fresh"
    },
    {
      "handle": "coder2",
      "adapter": "opencode",
      "command": ["opencode-wrapper", "acp"],
      "resume_policy": "fresh"
    }
  ]
}`
	if err := os.WriteFile(fleetFile, []byte(fleetJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSetup([]string{"--preview", "--fleet", fleetFile, "--launcher-preference", "commands", "--json"})
	}); err != nil {
		t.Fatalf("runSetup --preview --fleet with opencode wrapper: %v", err)
	}
}
