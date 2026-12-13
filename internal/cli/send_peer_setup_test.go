package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestSetupSendPeersUsesExplicitLeadAndClearsRemovedRules(t *testing.T) {
	project := launch.ProjectConfig{
		DefaultSession: "team",
		Agents: []launch.ProjectAgentConfig{
			{Handle: "team-coder"},
			{Handle: "team-lead", Role: "lead"},
		},
		Consultants: []launch.ProjectConsultantConfig{{N: 1}, {N: 2}},
	}
	cfg, _, _, err := setupBaseConfig(t.TempDir(), project)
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
	removed, _, _, err := setupBaseConfig(t.TempDir(), project)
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

func TestSetupSendPeersRequiresOneExplicitLead(t *testing.T) {
	for _, agents := range [][]launch.ProjectAgentConfig{
		{{Handle: "team-coder"}},
		{{Handle: "team-lead-a", Role: "lead"}, {Handle: "team-lead-b", Role: "lead"}},
	} {
		project := launch.ProjectConfig{DefaultSession: "team", Agents: agents, Consultants: []launch.ProjectConsultantConfig{{N: 1}}}
		if _, err := setupSendPeers(project); err == nil {
			t.Fatalf("agents without exactly one lead passed: %+v", agents)
		}
	}
}
