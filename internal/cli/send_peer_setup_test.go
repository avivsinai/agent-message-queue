package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

func TestSetupSendPeersUsesExplicitLeadAndClearsRemovedRules(t *testing.T) {
	isolateSetupAmqrc(t)
	project := launch.ProjectConfig{
		DefaultSession: "team",
		Agents: []launch.ProjectAgentConfig{
			{Handle: "team-coder"},
			{Handle: "team-lead", Role: "lead"},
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
}

func TestSetupSendPeersRequiresOneExplicitLead(t *testing.T) {
	isolateSetupAmqrc(t)
	for _, agents := range [][]launch.ProjectAgentConfig{
		{{Handle: "team-coder"}},
		{{Handle: "team-lead-a", Role: "lead"}, {Handle: "team-lead-b", Role: "lead"}},
	} {
		project := launch.ProjectConfig{DefaultSession: "team", Agents: agents, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
		if _, err := setupSendPeers(project, ""); err == nil || !strings.Contains(err.Error(), "lead") {
			t.Fatalf("agents without exactly one lead: err=%v agents=%+v", err, agents)
		}
	}
}

func TestSetupSendPeersRejectsInvalidDispatchLead(t *testing.T) {
	for _, test := range []struct {
		name, lead, want string
		agents           []launch.ProjectAgentConfig
	}{
		{name: "missing", lead: "ghost", want: "declared non-consultant", agents: []launch.ProjectAgentConfig{{Handle: "team-lead"}}},
		{name: "consultant", lead: "team-consultant-1", want: "declared non-consultant", agents: []launch.ProjectAgentConfig{{Handle: "team-lead"}}},
		{name: "role mismatch", lead: "other-lead", want: "differs from role lead", agents: []launch.ProjectAgentConfig{{Handle: "team-lead", Role: "lead"}, {Handle: "other-lead"}}},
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

func TestSetupCompatibleRosterKeepsOldPeerRules(t *testing.T) {
	original := []byte(`{"version":1,"agents":["team-lead","team-consultant-1"],"send_peers":{"team-consultant-1":["team-lead"]}}`)
	cfg := config.Config{Version: 1, Agents: []string{"team-lead"}}
	data, err := marshalSetupCompatibleConfig(cfg, original)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		SendPeers config.SendPeers `json:"send_peers"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := config.SendPeers{"team-consultant-1": {"team-lead"}}
	if !reflect.DeepEqual(fields.SendPeers, want) {
		t.Fatalf("compatible roster dropped old restrictions: %s", data)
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
