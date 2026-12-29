package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// teamNewPlan runs team new --plan with args and returns the plan.
func teamNewPlan(t *testing.T, args ...string) teamNewPreview {
	t.Helper()
	code, stdout, stderr := runTeamCaptured(t, append(append([]string{"new"}, args...), "--plan")...)
	var plan teamNewPreview
	if code != 0 || json.Unmarshal([]byte(stdout), &plan) != nil {
		t.Fatalf("team new %q --plan: exit %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
	}
	return plan
}

func teamNewTestRequest(coders ...board.TeamCreateSeat) board.TeamCreateRequest {
	seats := append([]board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}, coders...)
	return board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: teamNewDefaultMission, Seats: seats, Launcher: "tmux"}
}

// Each --coder adds one coder with its own harness and model, in flag order,
// and the preview shows each one.
func TestTeamNewCoderFlagsGiveOneCoderEach(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	args := []string{project, "--coder", "codex:gpt-5.5", "--coder", "claude:claude-sonnet-5"}
	want := teamNewTestRequest(board.TeamCreateSeat{Type: "coder", Harness: "codex", Model: "gpt-5.5"},
		board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-sonnet-5"})
	if got := teamNewPlan(t, args...).Request; !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v, want %+v", got, want)
	}
	code, stdout, stderr := runTeamCaptured(t, append(append([]string{"new"}, args...), "--dry-run")...)
	first, second := strings.Index(stdout, "\nSeat coder alpha-1: codex gpt-5.5\n"), strings.Index(stdout, "\nSeat coder alpha-2: claude claude-sonnet-5\n")
	if code != 0 || first < 0 || second < first {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// team defaults --coder saves mixed coders in flag order, after the saved
// consultant, and team new without coder flags uses them. --coder replaces
// the saved coders and keeps the consultant, and --coders 0 leaves the lead
// and the consultant.
func TestTeamDefaultsSaveMixedCoders(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	var saved bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--consultant", "agy:gemini-3-pro", "--coder", "codex:gpt-5.5", "--coder", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, &saved); err != nil {
		t.Fatal(err)
	}
	consultant := board.TeamCreateSeat{Type: "consultant", Harness: "agy", Model: "gemini-3-pro"}
	want := teamNewTestRequest(consultant, board.TeamCreateSeat{Type: "coder", Harness: "codex", Model: "gpt-5.5"}, board.TeamCreateSeat{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"})
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found || !reflect.DeepEqual(defaults, teamDefaults{Seats: want.Seats, Launcher: "tmux"}) {
		t.Fatalf("saved defaults = %+v, found %t, err %v", defaults, found, err)
	}
	if got := teamNewPlan(t, project).Request; !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v, want %+v", got, want)
	}
	repository := board.TeamRepository{Name: "alpha", Harness: "claude"}
	for _, test := range []struct {
		options teamNewOptions
		want    board.TeamCreateRequest
	}{
		{teamNewOptions{coders: -1, coderValues: teamNewChoiceList{"claude:claude-sonnet-5"}}, teamNewTestRequest(consultant, board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-sonnet-5"})},
		{teamNewOptions{coders: 0}, teamNewTestRequest(consultant)},
	} {
		if got, err := teamNewRequest(test.options, defaults, true, repository); err != nil || !reflect.DeepEqual(got, test.want) {
			t.Fatalf("options %+v: request = %+v, err %v, want %+v", test.options, got, err, test.want)
		}
	}
}

// --coder replaces --coders, --harness and --coder-model, so a run with both
// is refused with both flag names. A saved action keeps its coders. Each
// --coder value has the checks of --consultant, and a team keeps its maximum
// of followers. team defaults refuses --coder with --coders or --reset, and
// the saved defaults stay as they are.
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
		{slices.Repeat([]string{"--coder", "codex:gpt-5.5"}, 6), "schema-2 team allows at most 6 followers, including consultants; pass a valid name and team settings"},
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
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coder", "codex:gpt-5.5", "--launcher", "tmux"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--lead", "claude:claude-opus-5-5", "--coders", "1:codex:gpt-5.5", "--coder", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, "--coder cannot be combined with --coders"},
		{[]string{"--lead", "claude:claude-opus-5-5", "--coders=", "--coder", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, "--coder cannot be combined with --coders"},
		{[]string{"--reset", "--coder", "pi:openai/gpt-5.5:high"}, "--reset cannot be combined with defaults"},
	} {
		if err := runTeamDefaults(test.args, &bytes.Buffer{}); err == nil || err.Error() != test.want {
			t.Fatalf("team defaults %q: %v", test.args, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("team defaults %q changed the saved defaults: %v\n%s", test.args, err, after)
		}
	}
}
