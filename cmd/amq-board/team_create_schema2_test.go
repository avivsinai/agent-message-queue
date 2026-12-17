package main

import (
	"encoding/json"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestTeamCreateSchemaTwoWriterGateRefusesBeforeReserve(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.answer
	query.Payload = string(payload)
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, teamCreateOperations{}, nil)
	if result.Reason != "schema-2 team creation is not enabled in this release" {
		t.Fatalf("writer-gate result = %+v", result)
	}
	if _, found, err := fixture.store.LookupOwnerAction(query); err != nil || found {
		t.Fatalf("schema-2 action reserved while gated: found=%t err=%v", found, err)
	}
}

func TestTeamFleetSchemaTwoUsesSeatHarnessAndLauncher(t *testing.T) {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "ghostty",
		Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
			{Type: "coder", Harness: "codex", Model: "gpt-5.5"},
		}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"},
		HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}}, LauncherPreference: []string{"tmux", "commands"}}
	resolved := teamActionRepository(request, repository)
	fleet, _, err := teamFleet(request, resolved)
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Agents) != 2 || fleet.Agents[0].Command[0] != "claude" || fleet.Agents[1].Command[0] != "codex" || fleet.Agents[1].Command[2] != "gpt-5.5" {
		t.Fatalf("schema-2 agents = %+v", fleet.Agents)
	}
	if len(resolved.LauncherPreference) != 2 || resolved.LauncherPreference[0] != "ghostty" {
		t.Fatalf("schema-2 launcher preference = %v", resolved.LauncherPreference)
	}
}
