package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func isolateSetupAmqrc(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", t.TempDir())
	return dir
}

func TestSetupSendPeersUsesFirstAgentAndClearsRemovedRules(t *testing.T) {
	isolateSetupAmqrc(t)
	project := launch.ProjectConfig{
		DefaultSession: "team",
		Agents: []launch.ProjectAgentConfig{
			{Handle: "team-lead", Role: "lead"},
			{Handle: "team-coder"},
		},
		Consultants: []launch.ProjectConsultantConfig{{N: 1}, {N: 2}},
	}
	cfg, _, _, err := setupBaseConfig(t.TempDir(), project, "")
	if err != nil {
		t.Fatal(err)
	}
	want := config.SendPeers{
		"team-consultant-1": {"team-lead"},
		"team-consultant-2": {"team-lead"},
	}
	if !reflect.DeepEqual(cfg.SendPeers, want) {
		t.Fatalf("send_peers = %+v, want %+v", cfg.SendPeers, want)
	}
	original, err := marshalSetupBaseConfig(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	rerun, err := marshalSetupBaseConfig(cfg, original)
	if err != nil || !reflect.DeepEqual(rerun, original) {
		t.Fatalf("rerun changed config: %v\n%s\n%s", err, original, rerun)
	}
	project.Consultants = nil
	removed, _, _, err := setupBaseConfig(t.TempDir(), project, "")
	if err != nil {
		t.Fatal(err)
	}
	cleared, err := marshalSetupBaseConfig(removed, original)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(cleared, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["send_peers"]; present {
		t.Fatalf("removed consultants left send_peers: %s", cleared)
	}
}

func TestSetupSendPeersUsesDispatchLead(t *testing.T) {
	project := launch.ProjectConfig{DefaultSession: "team", Agents: []launch.ProjectAgentConfig{{Handle: "declared-lead"}, {Handle: "team-coder"}}, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
	peers, err := setupSendPeers(project, "declared-lead")
	if err != nil || !reflect.DeepEqual(peers["team-consultant-1"], []string{"declared-lead"}) {
		t.Fatalf("dispatch lead peers = %+v, err=%v", peers, err)
	}
	project.Agents = []launch.ProjectAgentConfig{{Handle: "team-coder"}, {Handle: "team-lead", Role: "lead"}}
	peers, err = setupSendPeers(project, "team-lead")
	if err != nil || !reflect.DeepEqual(peers["team-consultant-1"], []string{"team-lead"}) {
		t.Fatalf("non-first dispatch lead peers = %+v, err=%v", peers, err)
	}
	project.Agents = []launch.ProjectAgentConfig{{Handle: "team-lead", Role: "lead"}, {Handle: "other-lead"}}
	peers, err = setupSendPeers(project, "other-lead")
	if err != nil || !reflect.DeepEqual(peers["team-consultant-1"], []string{"other-lead"}) {
		t.Fatalf("explicit dispatch overrides first role lead: peers = %+v, err=%v", peers, err)
	}
}

func TestSetupSendPeersRejectsInvalidDispatchLead(t *testing.T) {
	for _, test := range []struct {
		name, lead, want string
		agents           []launch.ProjectAgentConfig
	}{
		{name: "missing", lead: "ghost", want: "declared non-consultant", agents: []launch.ProjectAgentConfig{{Handle: "team-lead"}}},
		{name: "consultant", lead: "team-consultant-1", want: "declared non-consultant", agents: []launch.ProjectAgentConfig{{Handle: "team-lead"}}},
		{name: "role lead after first without dispatch", lead: "", want: "move that seat first", agents: []launch.ProjectAgentConfig{{Handle: "team-coder"}, {Handle: "team-lead", Role: "lead"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := launch.ProjectConfig{DefaultSession: "team", Agents: test.agents, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
			if _, err := setupSendPeers(project, test.lead); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("dispatch lead %q error = %v", test.lead, err)
			}
		})
	}
}

func TestSetupSendPeersDoesNotRediscoverParentAmqrc(t *testing.T) {
	dir := isolateSetupAmqrc(t)
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".agent-mail","dispatch":{"lead":"ghost"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	project := launch.ProjectConfig{DefaultSession: "team", Agents: []launch.ProjectAgentConfig{{Handle: "team-lead", Role: "lead"}}, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
	peers, err := setupSendPeers(project, "")
	if err != nil || !reflect.DeepEqual(peers["team-consultant-1"], []string{"team-lead"}) {
		t.Fatalf("parent .amqrc changed local peer derivation: peers=%+v err=%v", peers, err)
	}
}

func TestSetupInterruptedRosterKeepsConsultantsRestricted(t *testing.T) {
	for _, test := range []struct {
		name           string
		initial, final []int
	}{
		{name: "add", initial: []int{1}, final: []int{1, 2}},
		{name: "remove", initial: []int{1, 2}, final: []int{1}},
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
			cfg, err := launch.ParseProjectConfig(path, raw)
			if err != nil {
				t.Fatal(err)
			}
			setConsultantFixtureLead(t, project, &cfg)
			declare := func(numbers []int) {
				t.Helper()
				cfg.Consultants = nil
				for _, n := range numbers {
					cfg.Consultants = append(cfg.Consultants, launch.ProjectConsultantConfig{N: n, Program: "codex", Model: "gpt-5"})
				}
				data, err := launch.MarshalProjectConfig(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			declare(test.initial)
			if _, err := captureEnvStdout(t, func() error { return runSetup([]string{"-y", "--json"}) }); err != nil {
				t.Fatal(err)
			}
			declare(test.final)
			setupCommitStepHook = func(name string) error {
				if name == "roster_compatible" {
					return errors.New("stop after compatible roster")
				}
				return nil
			}
			t.Cleanup(func() { setupCommitStepHook = nil })
			if _, err := captureEnvStdout(t, func() error { return runSetup([]string{"-y", "--json"}) }); err == nil {
				t.Fatal("interrupted setup succeeded")
			}
			setupCommitStepHook = nil
			rcData, err := os.ReadFile(filepath.Join(project, ".amqrc"))
			if err != nil {
				t.Fatal(err)
			}
			var rc amqrc
			if err := json.Unmarshal(rcData, &rc); err != nil {
				t.Fatal(err)
			}
			root := rc.Root
			if !filepath.IsAbs(root) {
				root = filepath.Join(project, root)
			}
			rosterConfig, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(rosterConfig.Agents, "collab-consultant-2") {
				t.Fatalf("compatible roster lacks new handle: %+v", rosterConfig.Agents)
			}
			if _, err := rosterConfig.SendPeers.Check("collab-consultant-2", "collab-codex"); err == nil {
				t.Fatalf("interrupted %s left consultant unrestricted: peers=%+v", test.name, rosterConfig.SendPeers)
			}
		})
	}
}

func TestSetupSendPeersRepairsInvalidStoredRules(t *testing.T) {
	isolateSetupAmqrc(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["team-lead"],"send_peers":{"broken":[]}}`)
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), original, 0o600); err != nil {
		t.Fatal(err)
	}
	project := launch.ProjectConfig{DefaultSession: "team", Agents: []launch.ProjectAgentConfig{{Handle: "team-lead", Role: "lead"}}, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
	cfg, _, _, err := setupBaseConfig(root, project, "")
	if err != nil {
		t.Fatalf("setup could not repair invalid stored rules: %v", err)
	}
	if !reflect.DeepEqual(cfg.SendPeers["team-consultant-1"], []string{"team-lead"}) {
		t.Fatalf("repaired peers = %+v", cfg.SendPeers)
	}
}
