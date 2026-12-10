package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestSetupRerunPreservesConsultantDeclaration(t *testing.T) {
	for _, test := range []struct {
		name    string
		fleet   bool
		session string
	}{
		{name: "existing declaration"},
		{name: "fleet declaration", fleet: true},
		{name: "fleet with a new session", fleet: true, session: "other"},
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
			cfg.Consultant = &launch.ProjectConsultantConfig{Program: "codex", Model: "gpt-astra", Effort: "xhigh"}
			declaration, err := launch.MarshalProjectConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, declaration, 0o600); err != nil {
				t.Fatal(err)
			}

			args := []string{"-y", "--json"}
			if test.fleet {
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
			if !strings.Contains(string(after), `"consultant"`) || strings.Contains(string(after), `"collab-consultant"`) {
				t.Fatalf("setup did not preserve the consultant declaration:\n%s", after)
			}
			wantHandle := "collab-consultant"
			if test.session != "" {
				wantHandle = test.session + "-consultant"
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
			if parsed.Consultant == nil || parsed.Consultant.Effort != "xhigh" {
				t.Fatalf("setup consultant = %#v", parsed.Consultant)
			}
		})
	}
}
