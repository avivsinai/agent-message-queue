package main

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// Post-merge audit of #2748: a valid repository alias can need normalization
// before it is a valid default team name.
func TestTeamNewRequestDerivesADefaultNameFromTheRepository(t *testing.T) {
	defaults := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{
		{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
		{Type: "coder", Harness: "claude", Model: "claude-opus-5-5"},
	}}
	for _, test := range []struct{ repository, want string }{
		{repository: "my_repo", want: "my-repo"},
		{repository: "my.repo", want: "my-repo"},
		{repository: "a-very-long-repository-name-that-exceeds-forty", want: "a-very-long-repository-name-that-exceeds"},
	} {
		t.Run(test.repository, func(t *testing.T) {
			request, err := teamNewRequest(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, defaults, true,
				board.TeamRepository{Name: test.repository, Harness: "claude", LauncherPreference: []string{"tmux"}})
			if err != nil || request.Name != test.want {
				t.Fatalf("request = %+v, %v; want team name %q", request, err, test.want)
			}
			var preview strings.Builder
			if err := printTeamNewPreview(&preview, teamNewPreview{Request: request}); err != nil || !strings.Contains(preview.String(), "Team: "+test.want+"\n") {
				t.Fatalf("preview = %q, %v", preview.String(), err)
			}
		})
	}
	request, err := teamNewRequest(teamNewOptions{name: "My_Explicit_Name", coders: -1}, defaults, true, board.TeamRepository{Name: "my_repo"})
	if exitcode.GetExitCode(err) != 2 || request.Name != "" {
		t.Fatalf("explicit name was rewritten: request = %+v, %v", request, err)
	}
}

// Post-merge audit of #2748: coder flags without --coders and without saved
// coder defaults had no seat to configure and were silently discarded.
func TestTeamNewRequestRefusesCoderOverridesWithoutCoders(t *testing.T) {
	for _, options := range []teamNewOptions{
		{lead: "claude:claude-opus-5-5", coders: -1, harness: "claude"},
		{lead: "claude:claude-opus-5-5", coders: -1, coderModel: "claude-opus-5-5"},
	} {
		_, err := teamNewRequest(options, teamDefaults{}, false, board.TeamRepository{Name: "demo", LauncherPreference: []string{"tmux"}})
		if exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "require --coders") {
			t.Fatalf("coder override error = %v", err)
		}
	}
}
