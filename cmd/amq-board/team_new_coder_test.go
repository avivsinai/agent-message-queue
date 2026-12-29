package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// teamNewPlanRequest runs team new --plan with args and returns the request
// of the plan.
func teamNewPlanRequest(t *testing.T, args ...string) board.TeamCreateRequest {
	t.Helper()
	code, stdout, stderr := runTeamCaptured(t, append(append([]string{"new"}, args...), "--plan")...)
	var plan teamNewPreview
	if code != 0 || json.Unmarshal([]byte(stdout), &plan) != nil {
		t.Fatalf("team new %q --plan: exit %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
	}
	return plan.Request
}

func teamNewTestRequest(coders ...board.TeamCreateSeat) board.TeamCreateRequest {
	seats := append([]board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}, coders...)
	return board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: teamNewDefaultMission, Seats: seats, Launcher: "tmux"}
}

// Without --coder, a path with no saved defaults gets the request of today:
// the lead and one coder like the lead.
func TestTeamNewWithoutCoderKeepsTheRequest(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	want := teamNewTestRequest(board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-opus-5-5"})
	if got := teamNewPlanRequest(t, project); !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v, want %+v", got, want)
	}
}

// Each --coder adds one coder with its own harness and model, in flag order,
// and the preview shows each one.
func TestTeamNewCoderFlagsGiveOneCoderEach(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	args := []string{project, "--coder", "codex:gpt-5.5", "--coder", "claude:claude-sonnet-5"}
	want := teamNewTestRequest(board.TeamCreateSeat{Type: "coder", Harness: "codex", Model: "gpt-5.5"},
		board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-sonnet-5"})
	if got := teamNewPlanRequest(t, args...); !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v, want %+v", got, want)
	}
	code, stdout, stderr := runTeamCaptured(t, append(append([]string{"new"}, args...), "--dry-run")...)
	first, second := strings.Index(stdout, "\nSeat coder alpha-1: codex gpt-5.5\n"), strings.Index(stdout, "\nSeat coder alpha-2: claude claude-sonnet-5\n")
	if code != 0 || first < 0 || second < first {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// team defaults --coder saves mixed coders in flag order. team new without
// coder flags uses them, --coders with their own count keeps them, and
// --coders 0 leaves the lead alone.
func TestTeamDefaultsSaveMixedCoders(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	var saved bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coder", "codex:gpt-5.5", "--coder", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, &saved); err != nil {
		t.Fatal(err)
	}
	coders := []board.TeamCreateSeat{{Type: "coder", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"}}
	want := teamNewTestRequest(coders...)
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	if defaults, found, err := readTeamDefaults(path); err != nil || !found || !reflect.DeepEqual(defaults, teamDefaults{Seats: want.Seats, Launcher: "tmux"}) {
		t.Fatalf("saved defaults = %+v, found %t, err %v", defaults, found, err)
	}
	for _, args := range [][]string{{project}, {project, "--coders", "2"}} {
		if got := teamNewPlanRequest(t, args...); !reflect.DeepEqual(got, want) {
			t.Fatalf("team new %q: request = %+v, want %+v", args, got, want)
		}
	}
	if got := teamNewPlanRequest(t, project, "--coders", "0"); !reflect.DeepEqual(got, teamNewTestRequest()) {
		t.Fatalf("--coders 0: request = %+v", got)
	}
}

// --coder replaces --coders, --harness and --coder-model, so a run with both
// is refused with both flag names. A saved action keeps its coders. Each
// --coder value has the checks of --consultant, and a team keeps its maximum
// of followers.
func TestTeamNewRefusesCoderWithOtherCoderFlags(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--coders", "2"}, "--coder cannot be combined with --coders"},
		{[]string{"--harness", "codex"}, "--coder cannot be combined with --harness"},
		{[]string{"--coder-model", "gpt-5.5"}, "--coder cannot be combined with --coder-model"},
		{[]string{"--coder", "gpt-5.5"}, "invalid --coder: expected harness:full-model-id"},
		{[]string{"--coder", "rex:gpt-5.5"}, "invalid schema-2 seat; pass a valid name and team settings"},
		{[]string{"--coder", "codex:gpt-5.5", "--coder", "codex:gpt-5.5", "--coder", "codex:gpt-5.5", "--coder", "codex:gpt-5.5", "--coder", "codex:gpt-5.5", "--coder", "codex:gpt-5.5"},
			"schema-2 team allows at most 6 followers, including consultants; pass a valid name and team settings"},
	} {
		args := append([]string{"new", project, "--coder", "claude:claude-sonnet-5", "--dry-run"}, test.args...)
		if code, stdout, stderr := runTeamCaptured(t, args...); code != exitUsage || stdout != "" || stderr != "amq-board: "+test.want+"\n" {
			t.Fatalf("team new %q: exit %d\nstdout:\n%s\nstderr:\n%s", test.args, code, stdout, stderr)
		}
	}
	if code, stdout, stderr := runTeamCaptured(t, "new", "--action-id", "A-1", "--coder", "claude:claude-sonnet-5"); code != exitUsage || stdout != "" ||
		stderr != "amq-board: --action-id uses the saved request; do not change coder\n" {
		t.Fatalf("team new --action-id: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "1:codex:gpt-5.5", "--coder", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, &bytes.Buffer{})
	if err == nil || err.Error() != "--coder cannot be combined with --coders" {
		t.Fatalf("team defaults: %v", err)
	}
}
