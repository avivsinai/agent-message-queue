package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func setConsultantFixtureLead(t *testing.T, project string, cfg *launch.ProjectConfig) {
	t.Helper()
	dir := filepath.Join(project, ".amq", "roles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	role := []byte(`{"schema":1,"command":["claude"],"adapter":"claude"}`)
	if err := os.WriteFile(filepath.Join(dir, "lead.json"), role, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Agents[0] = launch.ProjectAgentConfig{Handle: cfg.Agents[0].Handle, Role: "lead", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled}
}

func TestSetupRerunExistingProjectPreservesConsultantDeclaration(t *testing.T) {
	testSetupRerunPreservesConsultantDeclaration(t, false)
}

func TestSetupRerunFleetPreservesConsultantDeclaration(t *testing.T) {
	testSetupRerunPreservesConsultantDeclaration(t, true)
}

func TestSetupRerunProvisionsEveryNumberedConsultantMailbox(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex")
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--agents", "claude,codex", "--default-session", "collab", "--launcher-preference", "commands"})
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, setupConfigPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(setupConfigPath, raw)
	if err != nil {
		t.Fatal(err)
	}
	setConsultantFixtureLead(t, project, &cfg)
	cfg.Consultants = []launch.ProjectConsultantConfig{
		{N: 1, Program: "codex", Model: "gpt-5"},
		{N: 2, Program: "codex", Model: "gpt-5"},
	}
	declaration, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, declaration, 0o600); err != nil {
		t.Fatal(err)
	}

	var rootDeclaration amqrc
	var rosterData []byte
	var priorConfig string
	for run := 0; run < 2; run++ {
		if _, err := captureEnvStdout(t, func() error { return runSetup([]string{"-y", "--json"}) }); err != nil {
			t.Fatal(err)
		}
		currentConfig, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if run == 1 && string(currentConfig) != priorConfig {
			t.Fatalf("setup rerun changed project declaration")
		}
		priorConfig = string(currentConfig)
		parsed, err := launch.ParseProjectConfig(setupConfigPath, currentConfig)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.Consultants) != 2 || len(parsed.Agents) != 4 {
			t.Fatalf("setup numbered consultants = %#v", parsed)
		}
		rootData, err := os.ReadFile(filepath.Join(project, ".amqrc"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rootData, &rootDeclaration); err != nil {
			t.Fatal(err)
		}
		currentRoster, err := os.ReadFile(filepath.Join(rootDeclaration.Root, "meta", "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if run == 1 && string(currentRoster) != string(rosterData) {
			t.Fatalf("setup rerun changed roster:\nfirst %s\nsecond %s", rosterData, currentRoster)
		}
		rosterData = currentRoster
	}
	var roster struct {
		Agents []string `json:"agents"`
	}
	if err := json.Unmarshal(rosterData, &roster); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"collab-consultant-1", "collab-consultant-2"} {
		if !slices.Contains(roster.Agents, handle) {
			t.Errorf("setup roster agents = %v, missing %q", roster.Agents, handle)
		}
		info, err := os.Stat(filepath.Join(rootDeclaration.Root, "agents", handle, "inbox", "new"))
		if err != nil || !info.IsDir() {
			t.Errorf("consultant inbox for %s: info=%v err=%v", handle, info, err)
		}
	}
}

func testSetupRerunPreservesConsultantDeclaration(t *testing.T, fleet bool) {
	t.Helper()
	for _, test := range []struct {
		name    string
		session string
	}{
		{name: "declaration"},
		{name: "new session", session: "other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude", "codex")
			if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--agents", "claude,codex", "--default-session", "collab", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, setupConfigPath)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := launch.ParseProjectConfig(setupConfigPath, raw)
			if err != nil {
				t.Fatal(err)
			}
			setConsultantFixtureLead(t, project, &cfg)
			cfg.Consultants = []launch.ProjectConsultantConfig{{N: 1, Program: "codex", Model: "gpt-5", Effort: "xhigh"}}
			declaration, err := launch.MarshalProjectConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, declaration, 0o600); err != nil {
				t.Fatal(err)
			}

			args := []string{"-y", "--json"}
			if fleet {
				args = append(args, "--fleet", path)
			}
			if test.session != "" {
				args = append(args, "--default-session", test.session)
			}
			if _, err := captureEnvStdout(t, func() error { return runSetup(args) }); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(after), `"consultants"`) || strings.Contains(string(after), `"collab-consultant-1"`) {
				t.Fatalf("setup did not preserve the consultant declaration:\n%s", after)
			}
			wantHandle := "collab-consultant-1"
			if test.session != "" {
				wantHandle = test.session + "-consultant-1"
				if strings.Contains(string(after), wantHandle) {
					t.Fatalf("setup serialized the derived consultant handle:\n%s", after)
				}
			}
			parsed, err := launch.ParseProjectConfig(setupConfigPath, after)
			if err != nil {
				t.Fatal(err)
			}
			if len(parsed.Agents) != 3 || parsed.Agents[1].Handle != wantHandle {
				t.Fatalf("setup launch agents = %#v", parsed.Agents)
			}
			if len(parsed.Consultants) != 1 || parsed.Consultants[0].Effort != "xhigh" {
				t.Fatalf("setup consultant = %#v", parsed.Consultants)
			}

			rootData, err := os.ReadFile(filepath.Join(project, ".amqrc"))
			if err != nil {
				t.Fatal(err)
			}
			var rootDeclaration amqrc
			if err := json.Unmarshal(rootData, &rootDeclaration); err != nil {
				t.Fatal(err)
			}
			rosterData, err := os.ReadFile(filepath.Join(rootDeclaration.Root, "meta", "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			var roster struct {
				Agents []string `json:"agents"`
			}
			if err := json.Unmarshal(rosterData, &roster); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(roster.Agents, wantHandle) {
				t.Fatalf("setup roster agents = %v, want %q", roster.Agents, wantHandle)
			}
			info, err := os.Stat(filepath.Join(rootDeclaration.Root, "agents", wantHandle, "inbox", "new"))
			if err != nil || !info.IsDir() {
				t.Fatalf("consultant inbox after setup: info=%v err=%v", info, err)
			}
		})
	}
}
