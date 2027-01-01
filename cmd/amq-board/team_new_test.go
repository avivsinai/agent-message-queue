package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamNewRepositorySelectsCanonicalGitTopLevel(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	subdir := filepath.Join(project, "one", "two")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	repository := board.TeamRepository{Name: "demo", ProjectRoot: project}
	selected, listed, err := teamNewRepository(subdir, "", []board.TeamRepository{repository})
	if err != nil || !listed || selected.ProjectRoot != project {
		t.Fatalf("selected = %+v, listed = %t, err=%v", selected, listed, err)
	}
	byName, listed, err := teamNewRepository(t.TempDir(), "demo", []board.TeamRepository{repository})
	if err != nil || !listed || byName.Name != "demo" {
		t.Fatalf("named selection = %+v, listed = %t, err=%v", byName, listed, err)
	}
}

// A Git worktree that no team.roots entry names is an unlisted repository:
// its name comes from the folder name, its harness is claude, and team new
// needs no roots add step for it. A folder outside Git is still refused.
func TestTeamNewRepositoryOfAnUnlistedWorktree(t *testing.T) {
	outside := t.TempDir()
	if _, _, err := teamNewRepository(outside, "", nil); err == nil || !strings.Contains(err.Error(), "requires a Git worktree") ||
		!strings.Contains(err.Error(), "pass the path of the repository") || strings.Contains(err.Error(), "roots add") {
		t.Fatalf("folder outside Git: %v", err)
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(parent, "My_Repo")
	if output, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	for _, test := range []struct{ cwd, selected string }{{project, ""}, {outside, project}} {
		repository, listed, err := teamNewRepository(test.cwd, test.selected, nil)
		if err != nil || listed || repository.Name != "my-repo" || repository.ProjectRoot != project || repository.Harness != "claude" {
			t.Fatalf("unlisted repository from %s = %+v, listed = %t, err = %v", test.cwd, repository, listed, err)
		}
	}
	// The preview approves the path that the owner gave, so a folder inside
	// the worktree is refused, and the error names the top folder to pass.
	inside := filepath.Join(project, "services", "api")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("repository path is inside Git worktree %q; pass that worktree root", project)
	for _, test := range []struct{ cwd, selected string }{{inside, ""}, {outside, inside}} {
		if repository, _, err := teamNewRepository(test.cwd, test.selected, nil); exitcode.GetExitCode(err) != 2 || err.Error() != want {
			t.Fatalf("folder inside the worktree from %s = %+v, %v; want %q", test.cwd, repository, err, want)
		}
	}
	// team new has no --project-root flag, so a path error names the path.
	missing := filepath.Join(outside, "missing")
	if _, _, err := teamNewRepository(outside, missing, nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("repository path %q does not exist", missing)) {
		t.Fatalf("missing path error = %v", err)
	}
}

// Review finding: the browser could show a merged provider that preview rejected.
func TestTeamNewRepositoryMergesSameFolderProviders(t *testing.T) {
	project := t.TempDir()
	if output, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	selected, _, err := teamNewRepository(project, "", []board.TeamRepository{
		{Name: "products", ProjectRoot: project, Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
		{Name: "products-codex", ProjectRoot: project, Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
	})
	if err != nil || selected.HarnessModels["codex"]["gpt"] != "gpt-5.5" {
		t.Fatalf("current-directory merged repository = %+v, err=%v", selected, err)
	}
	selected, _, err = teamNewRepository(t.TempDir(), "products", []board.TeamRepository{
		{Name: "products", ProjectRoot: "/srv/products", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
		{Name: "products-codex", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if selected.Name != "products" || selected.Harness != "claude" || selected.HarnessModels["codex"]["gpt"] != "gpt-5.5" {
		t.Fatalf("selected merged repository = %+v", selected)
	}
	selected, _, err = teamNewRepository(t.TempDir(), "products-codex", []board.TeamRepository{
		{Name: "products", ProjectRoot: "/srv/products", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
		{Name: "products-codex", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
	})
	if err != nil || selected.Name != "products" || selected.Harness != "claude" || selected.HarnessModels["codex"]["gpt"] != "gpt-5.5" {
		t.Fatalf("older alias selection = %+v, err=%v", selected, err)
	}
}

func TestTeamNewRequestUsesDefaultsAndCoderOverrides(t *testing.T) {
	defaults := teamDefaults{Launcher: "ghostty", Seats: []board.TeamCreateSeat{
		{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
		{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
	}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude"}
	request, err := teamNewRequest(teamNewOptions{coders: -1}, defaults, true, repository)
	if err != nil {
		t.Fatal(err)
	}
	if request.Name != "demo" || request.Launcher != "ghostty" || request.Mission != teamNewDefaultMission || len(request.Seats) != 3 {
		t.Fatalf("request = %+v", request)
	}
	request, err = teamNewRequest(teamNewOptions{name: "mixed", coders: 1, harness: "codex", coderModel: "gpt-5.5", launcher: "tmux"}, defaults, true, repository)
	if err != nil {
		t.Fatal(err)
	}
	if request.Name != "mixed" || len(request.Seats) != 2 || request.Seats[1].Harness != "codex" || request.Seats[1].Model != "gpt-5.5" || request.Launcher != "tmux" {
		t.Fatalf("override request = %+v", request)
	}
	request, err = teamNewRequest(teamNewOptions{coders: 0}, defaults, true, repository)
	if err != nil || len(request.Seats) != 1 {
		t.Fatalf("lead-only request = %+v, err=%v", request, err)
	}
	mixed := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{
		{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
		{Type: "coder", Harness: "codex", Model: "gpt-5.5"},
		{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		{Type: "coder", Harness: "agy", Model: "gemini-3-pro"},
	}}
	request, err = teamNewRequest(teamNewOptions{coders: 3}, mixed, true, repository)
	if err != nil || !slices.Equal(request.Seats, mixed.Seats) {
		t.Fatalf("mixed defaults changed at the same count: request=%+v err=%v", request, err)
	}
	if _, err := teamNewRequest(teamNewOptions{coders: 2}, mixed, true, repository); err == nil || !strings.Contains(err.Error(), "mixed coder defaults") {
		t.Fatalf("mixed resize error = %v", err)
	}
	request, err = teamNewRequest(teamNewOptions{coders: 2, harness: "codex", coderModel: "gpt-5.5"}, mixed, true, repository)
	if err != nil || len(request.Seats) != 3 || request.Seats[1].Harness != "codex" || request.Seats[2].Harness != "codex" {
		t.Fatalf("mixed explicit resize = %+v, err=%v", request, err)
	}

	// Post-merge audit of #2748: a repository alias can need normalization
	// before it is a valid default team name.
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
	request, err = teamNewRequest(teamNewOptions{name: "My_Explicit_Name", coders: -1}, defaults, true, board.TeamRepository{Name: "my_repo"})
	if exitcode.GetExitCode(err) != 2 || request.Name != "" {
		t.Fatalf("explicit name was rewritten: request = %+v, %v", request, err)
	}
	// Review finding: an explicit reserved name also needs the reservation
	// reason and the --name remedy, rather than the generic payload error.
	const wantReservedError = `team name "meta" is reserved; pass --name`
	_, err = teamNewRequest(teamNewOptions{name: "meta", coders: -1}, defaults, true, repository)
	if exitcode.GetExitCode(err) != 2 || err.Error() != wantReservedError {
		t.Fatalf("reserved explicit name error = %v, want %q", err, wantReservedError)
	}
	// Review finding: a reserved derived name failed with the generic decode
	// error and no --name remedy.
	_, err = teamNewRequest(teamNewOptions{coders: -1}, defaults, true, board.TeamRepository{Name: "meta"})
	if exitcode.GetExitCode(err) != 2 || err.Error() != wantReservedError {
		t.Fatalf("reserved derived name error = %v, want %q", err, wantReservedError)
	}
	// Review finding on #2791: a repository aliased threads derived a team
	// (session) name the queue owns.
	const wantThreadsError = `team name "threads" is reserved; pass --name`
	_, err = teamNewRequest(teamNewOptions{coders: -1}, defaults, true, board.TeamRepository{Name: "threads"})
	if exitcode.GetExitCode(err) != 2 || err.Error() != wantThreadsError {
		t.Fatalf("reserved session name error = %v, want %q", err, wantThreadsError)
	}
	// Review finding: --coders 0 with saved coder defaults said "require
	// --coders" although --coders was given.
	_, err = teamNewRequest(teamNewOptions{coders: 0, harness: "codex"}, defaults, true, repository)
	if exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "at least one coder seat") || strings.Contains(err.Error(), "require --coders") {
		t.Fatalf("explicit lead-only coder override error = %v", err)
	}
}

func TestTeamNewCoordinatorRequestRequiresOwnerSeatChoice(t *testing.T) {
	agentRequest := func(options teamNewOptions) teamNewOptions {
		options.request = true
		options.agentNotice = "Agent request: no trust token."
		return options
	}
	lead := board.TeamCreateSeat{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}
	coder := board.TeamCreateSeat{Type: "coder", Harness: "codex", Model: "gpt-5.5"}
	secondCoder := board.TeamCreateSeat{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"}
	savedDefaults := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{lead, coder}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude",
		Models:        map[string]string{"opus": "claude-opus-5-5", "sonnet": "claude-sonnet-5-5"},
		DefaultCoders: []string{"sonnet"}, LauncherPreference: []string{"tmux"}}
	refusal := "ask the owner for the lead and each coder's harness and model. If the owner says to remember the choice, save it with amq team defaults"
	for _, test := range []struct {
		name         string
		options      teamNewOptions
		defaults     teamDefaults
		haveDefaults bool
		wantSeats    []board.TeamCreateSeat
		refuse       bool
	}{
		{
			name: "repeated coder flags give mixed seats",
			options: agentRequest(teamNewOptions{lead: "claude:claude-opus-5-5", coders: -1,
				coderValues: []string{"codex:gpt-5.5", "pi:openai/gpt-5.5:high"}, launcher: "tmux",
				explicit: map[string]bool{"lead": true, "coder": true, "request": true}}),
			wantSeats: []board.TeamCreateSeat{lead, coder, secondCoder},
		},
		{
			name: "counted coders have a harness and model",
			options: agentRequest(teamNewOptions{lead: "claude:claude-opus-5-5", coders: 2,
				harness: "codex", coderModel: "gpt-5.5", launcher: "tmux",
				explicit: map[string]bool{"lead": true, "coders": true, "harness": true, "coder-model": true, "request": true}}),
			wantSeats: []board.TeamCreateSeat{lead, coder, coder},
		},
		{
			name: "explicit zero coders gives a lead alone",
			options: agentRequest(teamNewOptions{lead: "claude:claude-opus-5-5", coders: 0, launcher: "tmux",
				explicit: map[string]bool{"lead": true, "coders": true, "request": true}}),
			wantSeats: []board.TeamCreateSeat{lead},
		},
		{
			name: "lead without a coder choice refuses",
			options: agentRequest(teamNewOptions{lead: "claude:claude-opus-5-5", coders: -1, launcher: "tmux",
				explicit: map[string]bool{"lead": true, "request": true}}),
			refuse: true,
		},
		{
			name: "coder count without a harness and model refuses",
			options: agentRequest(teamNewOptions{lead: "claude:claude-opus-5-5", coders: 2, launcher: "tmux",
				explicit: map[string]bool{"lead": true, "coders": true, "request": true}}),
			refuse: true,
		},
		{
			name: "coders without a lead refuse",
			options: agentRequest(teamNewOptions{coders: -1, coderValues: []string{"codex:gpt-5.5"}, launcher: "tmux",
				explicit: map[string]bool{"coder": true, "request": true}}),
			refuse: true,
		},
		{
			name: "saved owner defaults pass", options: agentRequest(teamNewOptions{coders: -1}),
			defaults: savedDefaults, haveDefaults: true, wantSeats: savedDefaults.Seats,
		},
		{
			name:      "direct owner request keeps repository defaults",
			options:   teamNewOptions{coders: -1, request: true},
			wantSeats: []board.TeamCreateSeat{lead, {Type: "coder", Harness: "claude", Model: "claude-sonnet-5-5"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := teamNewRequest(test.options, test.defaults, test.haveDefaults, repository)
			if test.refuse {
				if exitcode.GetExitCode(err) != 2 || err.Error() != refusal {
					t.Fatalf("request error = %v, want %q", err, refusal)
				}
				return
			}
			if err != nil || !slices.Equal(request.Seats, test.wantSeats) {
				t.Fatalf("request seats = %+v, err = %v; want %+v", request.Seats, err, test.wantSeats)
			}
		})
	}
}

// Review finding: --lead without saved defaults sliced an empty defaults list.
// Without saved defaults, one coder runs like the lead.
func TestTeamNewRequestLeadWithoutSavedDefaults(t *testing.T) {
	request, err := teamNewRequest(teamNewOptions{name: "demo", lead: "codex:gpt-5.5", coders: -1}, teamDefaults{}, false,
		board.TeamRepository{Name: "demo", Harness: "claude", LauncherPreference: []string{"commands", "tmux", "ghostty"}})
	lead := board.TeamCreateSeat{Type: "lead", Harness: "codex", Model: "gpt-5.5"}
	if err != nil || !slices.Equal(request.Seats, []board.TeamCreateSeat{lead, {Type: "coder", Harness: "codex", Model: "gpt-5.5"}}) || request.Launcher != "tmux" {
		t.Fatalf("request = %+v, err=%v", request, err)
	}
	// A team.roots entry with default coders gives one coder: the first
	// default coder, on the harness of the entry. --coders N repeats it, and
	// coder flags change it. --harness alone is kept: the model list of the
	// entry checks it later.
	registered := board.TeamRepository{Name: "demo", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5", "sonnet": "claude-sonnet-5-5"},
		DefaultCoders: []string{"sonnet", "opus"}, LauncherPreference: []string{"tmux", "commands"}}
	sonnet := board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-sonnet-5-5"}
	for _, test := range []struct {
		options teamNewOptions
		coders  []board.TeamCreateSeat
	}{
		{teamNewOptions{coders: -1}, []board.TeamCreateSeat{sonnet}},
		{teamNewOptions{coders: 2}, []board.TeamCreateSeat{sonnet, sonnet}},
		{teamNewOptions{coders: -1, coderModel: "model-coder"}, []board.TeamCreateSeat{{Type: "coder", Harness: "claude", Model: "model-coder"}}},
		{teamNewOptions{coders: -1, harness: "codex"}, []board.TeamCreateSeat{{Type: "coder", Harness: "codex", Model: "claude-sonnet-5-5"}}},
	} {
		test.options.name, test.options.lead = "demo", "codex:gpt-5.5"
		request, err := teamNewRequest(test.options, teamDefaults{}, false, registered)
		if err != nil || !slices.Equal(request.Seats, append([]board.TeamCreateSeat{lead}, test.coders...)) {
			t.Fatalf("default coder request %+v = %+v, err = %v", test.options, request.Seats, err)
		}
	}
	// Review finding on #3095: a path with no launcher named only --launcher;
	// the hub folder setup is the other way out.
	_, err = teamNewRequest(teamNewOptions{name: "demo", lead: "claude:claude-opus-5-5", coders: -1, unlisted: true}, teamDefaults{}, false,
		board.TeamRepository{Name: "demo", Harness: "claude", LauncherPreference: []string{"commands"}})
	if want := "repository demo has no managed launcher: run team new in the hub folder, where amq setup --launcher-preference saved one, or pass --launcher"; exitcode.GetExitCode(err) != 2 || err.Error() != want {
		t.Fatalf("no managed launcher error = %v, want %q", err, want)
	}
	// Post-merge audit of #2748: coder flags without saved coder defaults had
	// no seat to configure and were silently discarded. The coder like the
	// lead now takes them, and --coders 0 still refuses them.
	// Review finding on #3095: on a path that no team.roots entry names,
	// --harness alone kept the model of another harness, and nothing later
	// checked it.
	for _, test := range []struct {
		options teamNewOptions
		coder   board.TeamCreateSeat
		err     string
	}{
		{options: teamNewOptions{lead: "claude:claude-opus-5-5", coders: -1, harness: "pi", unlisted: true}, err: "--harness pi needs --coder-model: the coder model claude-opus-5-5 is for claude"},
		{options: teamNewOptions{lead: "claude:claude-opus-5-5", coders: -1, coderModel: "model-coder", unlisted: true}, coder: board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "model-coder"}},
	} {
		request, err := teamNewRequest(test.options, teamDefaults{}, false, board.TeamRepository{Name: "demo", LauncherPreference: []string{"tmux"}})
		if test.err != "" {
			if exitcode.GetExitCode(err) != 2 || err.Error() != test.err {
				t.Fatalf("coder override error = %v, want %q", err, test.err)
			}
		} else if err != nil || len(request.Seats) != 2 || request.Seats[1] != test.coder {
			t.Fatalf("coder override request = %+v, err = %v", request, err)
		}
		test.options.coders = 0
		if _, err := teamNewRequest(test.options, teamDefaults{}, false, board.TeamRepository{Name: "demo", LauncherPreference: []string{"tmux"}}); exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "at least one coder seat") {
			t.Fatalf("coder override without coders error = %v", err)
		}
	}
}

// The launcher list of a path is a new list: the chosen launcher, then the
// other launchers of the hub folder, then commands. Adding commands to the hub
// list in place could write into spare room of a list that the caller holds.
func TestTeamNewUnlistedCatalogKeepsTheHubList(t *testing.T) {
	hub := append(make([]string, 0, 3), "rex", "tmux")
	spare := hub[:3]
	spare[2] = "ghostty"
	repository := board.TeamRepository{Name: "alpha", Harness: "claude", LauncherPreference: hub}
	request, err := teamNewRequest(teamNewOptions{name: "alpha", coders: -1, unlisted: true}, teamDefaults{}, false, repository)
	if err != nil {
		t.Fatal(err)
	}
	catalog := teamNewUnlistedCatalog(repository, request)
	if want := []string{"rex", "tmux", "commands"}; !slices.Equal(catalog.LauncherPreference, want) || spare[2] != "ghostty" {
		t.Fatalf("launchers = %q, want %q; the hub list holds %q", catalog.LauncherPreference, want, spare)
	}
}

// commands kept its place from the hub list, so the launch file of the team
// listed it before tmux, and a later amq launch there could pick it first. It
// now comes last.
func TestTeamNewUnlistedCatalogPutsCommandsLast(t *testing.T) {
	repository := board.TeamRepository{Name: "alpha", Harness: "claude", LauncherPreference: []string{"rex", "commands", "tmux"}}
	request, err := teamNewRequest(teamNewOptions{name: "alpha", coders: -1, unlisted: true}, teamDefaults{}, false, repository)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := teamNewUnlistedCatalog(repository, request).LauncherPreference, []string{"rex", "tmux", "commands"}; !slices.Equal(got, want) {
		t.Fatalf("launchers = %q, want %q", got, want)
	}
}

func fakeTeamNewPrepare(project string) teamNewDetailedPrepareFunc {
	return func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		participants := make([]launchapi.ParticipantPreviewV1, 0, len(request.Intent.Participants))
		detailed := launchapi.PrepareDetails{Participants: make([]launchapi.PrepareParticipantDetails, 0, len(request.Intent.Participants))}
		for _, participant := range request.Intent.Participants {
			argv := append([]string{filepath.Join("/fake", participant.Executable)}, participant.Args...)
			preview := launchapi.ParticipantPreviewV1{Handle: participant.Handle, Provider: filepath.Base(participant.Executable), Runnable: true,
				Command: &launchapi.CommandV1{Argv: argv, Cwd: project, EnvOverlay: map[string]string{"TOKEN": "do-not-print"}}}
			if participant.Worktree != nil {
				preview.Worktree = &launchapi.WorktreePreviewV1{Path: participant.Worktree.Path}
			}
			participants = append(participants, preview)
			detailed.Participants = append(detailed.Participants, launchapi.PrepareParticipantDetails{Handle: participant.Handle,
				Executable: &launchapi.PrepareExecutableIdentity{Consulted: preview.Command.Argv[0], Identity: json.RawMessage(`"identity-` + participant.Handle + `"`)}})
		}
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeReady, SubjectDigest: "sha256:" + strings.Repeat("4", 64), PlanDigest: "sha256:" + strings.Repeat("a", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: request.Launcher, Participants: participants}}, detailed, nil
	}
}

func teamNewTestTree(t *testing.T, root string) string {
	t.Helper()
	lines := []string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			lines = append(lines, fmt.Sprintf("dir %s %04o", relative, info.Mode().Perm()))
		case entry.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			lines = append(lines, fmt.Sprintf("link %s %s", relative, target))
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines = append(lines, fmt.Sprintf("file %s %04o %x", relative, info.Mode().Perm(), sha256.Sum256(data)))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// writeTeamNewHostID makes the board host identity with its production
// writer; team new only reads it.
func writeTeamNewHostID(t *testing.T) {
	t.Helper()
	if _, err := boardHostID(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func installTeamNewFakeProviders(t *testing.T) {
	t.Helper()
	fakeBin := t.TempDir()
	scripts := map[string]string{
		"claude": "#!/bin/sh\necho '2.1.233 (Claude Code)'\n",
		"codex":  "#!/bin/sh\ncase \"$1\" in\n  --version) echo 'codex-cli 0.163.0' ;;\n  --help) echo 'resume' ;;\n  resume) echo '[SESSION_ID]' ;;\nesac\n",
		"pi":     "#!/bin/sh\ncase \"$1\" in\n  --version) echo '1.2.0' ;;\n  --help) echo '--session-id' ;;\nesac\n",
		"agy":    "#!/bin/sh\ncase \"$1\" in\n  --version) echo '1.5.20' ;;\n  --help) echo '--conversation --input-format --output-format' ;;\nesac\n",
		"tmux":   "#!/bin/sh\nif [ \"$1\" = -V ]; then echo 'tmux 3.5a'; exit 0; fi\nexit 1\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func TestTeamNewHostIDReadOnlyRefusesMissingWithoutWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := boardHostIDReadOnly(t.Context()); exitcode.GetExitCode(err) != 6 {
		t.Fatalf("missing host identity error = %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only host identity wrote HOME: entries=%v err=%v", entries, err)
	}
}

// Observed in this change's pre-PR end-to-end run: fake Prepare hid
// base_root_unauthorized and dry-run sync published freshness.json.
func TestTeamNewDryRunCommandUsesDefaultsAndWritesNothing(t *testing.T) {
	models := map[string]string{"claude": "claude-opus-5-5", "codex": "gpt-5.5", "pi": "openai/gpt-5.5:high", "agy": "gemini-3-pro"}
	for _, test := range []struct {
		name      string
		harnesses [2]string
	}{
		{name: "claude lead codex coder", harnesses: [2]string{"claude", "codex"}},
		{name: "pi lead agy coder", harnesses: [2]string{"pi", "agy"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			installTeamNewFakeProviders(t)
			fixture := newTeamCreateTestEnvWithMode(t, "")
			writeTeamNewHostID(t)
			for _, args := range [][]string{{"init", "-q", fixture.project}, {"-C", fixture.project, "-c", "user.email=a@b", "-c", "user.name=a", "-c", "maintenance.auto=false", "commit", "-q", "--allow-empty", "-m", "init"}} {
				if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, output)
				}
			}
			repository := board.TeamRepository{Name: "alpha", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
				Models: map[string]string{"lead": "claude-opus-5-5", "standard": "model-coder"},
				HarnessModels: map[string]map[string]string{
					"claude": {"opus": "claude-opus-5-5"}, "codex": {"gpt": "gpt-5.5"},
					"pi": {"gpt": "openai/gpt-5.5:high"}, "agy": {"pro": "gemini-3-pro"},
				}, LauncherPreference: []string{"tmux", "commands"}}
			rawConfig, err := json.Marshal(map[string]any{"team": map[string]any{"roots": []board.TeamRepository{repository}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), rawConfig, 0o600); err != nil {
				t.Fatal(err)
			}
			var defaultsOutput bytes.Buffer
			if err := runTeamDefaults([]string{"--lead", test.harnesses[0] + ":" + models[test.harnesses[0]], "--coders", "1:" + test.harnesses[1] + ":" + models[test.harnesses[1]], "--launcher", "tmux"}, &defaultsOutput); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			sibling := filepath.Join(filepath.Dir(self), "amq")
			script := "#!/bin/sh\nexec " + shellTestQuote(self) + " -test.run=^TestTeamCreateFakeCommand$ -- \"$@\"\n"
			if err := os.WriteFile(sibling, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(sibling) })
			previousVersion := version
			version = "test-version"
			t.Cleanup(func() { version = previousVersion })
			resolve := func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error) {
				return fixture.store, fixture.env, fixture.state, nil
			}
			before := []string{teamNewTestTree(t, fixture.store.Dir), teamNewTestTree(t, fixture.project), teamNewTestTree(t, os.Getenv("HOME"))}
			var stdout bytes.Buffer
			if err := runTeamNewPreview(teamNewOptions{dryRun: true, plan: true, coders: -1, repo: fixture.project}, strings.NewReader(""), &stdout, resolve); err != nil {
				t.Fatal(err)
			}
			after := []string{teamNewTestTree(t, fixture.store.Dir), teamNewTestTree(t, fixture.project), teamNewTestTree(t, os.Getenv("HOME"))}
			if !slices.Equal(before, after) {
				t.Fatalf("dry run wrote files\nbefore=%v\nafter=%v", before, after)
			}
			var preview teamNewPreview
			if err := json.Unmarshal(stdout.Bytes(), &preview); err != nil {
				t.Fatalf("preview JSON: %v: %s", err, stdout.String())
			}
			if preview.Outcome != launchapi.PrepareOutcomeReady && preview.Outcome != launchapi.PrepareOutcomeActionRequired ||
				!strings.HasPrefix(preview.PlanDigest, "sha256:") || len(preview.Seats) != 2 {
				t.Fatalf("preview = %+v", preview)
			}
			for i, seat := range preview.Seats {
				if seat.Harness != test.harnesses[i] || !filepath.IsAbs(seat.Executable) || seat.ExecutableIdentity == "" {
					t.Fatalf("seat = %+v", seat)
				}
			}
			if bytes.Contains(stdout.Bytes(), []byte("fleet_data")) {
				t.Fatalf("preview exposed private data: %s", stdout.String())
			}
			// The owner preview keeps its token and has no agent-session mark.
			if !bytes.Contains(stdout.Bytes(), []byte(`"trust_token": "`+preview.TrustToken+`"`)) || preview.TrustToken == "" || bytes.Contains(stdout.Bytes(), []byte("preview_context")) {
				t.Fatalf("owner preview JSON changed: %s", stdout.String())
			}
			var human bytes.Buffer
			if err := printTeamNewPreview(&human, preview); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(human.String(), "Outcome: "+preview.Outcome) || !strings.Contains(human.String(), "\nTrust token: "+preview.TrustToken+"\n") {
				t.Fatalf("human preview = %q", human.String())
			}
		})
	}
}

func teamNewPreviewFixture(t *testing.T) (teamCreateTestEnv, board.TeamRepository, board.TeamCreateRequest) {
	t.Helper()
	fixture := newTeamCreateTestEnvWithMode(t, "")
	writeTeamNewHostID(t)
	repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"lead": "claude-opus-5-5"}, LauncherPreference: []string{"tmux", "commands"}}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	return fixture, repository, request
}

// Observed in this change's pre-PR end-to-end run without tmux: Prepare
// returned launcher_not_available but the preview printed a successful digest.
func TestTeamNewPreviewRefusesUnsupportedPrepare(t *testing.T) {
	t.Run("launcher", func(t *testing.T) {
		fixture, repository, request := teamNewPreviewFixture(t)
		cfg, _ := loadConfig(fixture.project)
		prepare := fakeTeamNewPrepare(fixture.project)
		unsupported := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
			result, _, err := prepare(ctx, request)
			result.Outcome, result.Reason = launchapi.PrepareOutcomeUnsupported, "launcher_not_available"
			result.Evidence = "tmux: tmux binary is not on PATH"
			return result, launchapi.PrepareDetails{}, err
		}
		_, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, unsupported)
		if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "launcher_not_available: tmux: tmux binary is not on PATH") {
			t.Fatalf("unsupported Prepare error = %v", err)
		}
	})
	// Observed in this change's pre-PR end-to-end run with codex-cli 0.1.0:
	// the unsupported seat had no command while the overall plan needed trust.
	t.Run("participant", func(t *testing.T) {
		fixture, repository, request := teamNewPreviewFixture(t)
		request.Seats[0].Harness = "codex"
		request.Seats[0].Model = "gpt-5.5"
		repository.HarnessModels = map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}}
		cfg, _ := loadConfig(fixture.project)
		prepare := fakeTeamNewPrepare(fixture.project)
		unsupported := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
			result, detailed, err := prepare(ctx, request)
			result.Outcome = launchapi.PrepareOutcomeActionRequired
			result.Preview.Participants[0].PlannedOutcome = launchapi.PrepareOutcomeUnsupported
			result.Preview.Participants[0].Command = nil
			return result, detailed, err
		}
		_, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, unsupported)
		if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), request.Name+"-lead (codex)") || !strings.Contains(err.Error(), "installed harness") {
			t.Fatalf("unsupported participant error = %v", err)
		}
	})
}

func TestTeamNewPreviewNamesTheEndedTeamThatItReplaces(t *testing.T) {
	fixture, repository, request := teamNewPreviewFixture(t)
	writeTeamRecordForTest(t, fixture.base, fixture.project, "old-team", "closed")
	writeTeamDeclarationForTest(t, fixture.project, "old-team")
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, fakeTeamNewPrepare(fixture.project))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := printTeamNewPreview(&output, preview); err != nil || !strings.Contains(output.String(), "\nReplaces the declaration of the ended team old-team in this project.\n") {
		t.Fatalf("preview = %s, %v", output.String(), err)
	}
}

func TestTeamNewPreviewPrintsDetailedTrustFacts(t *testing.T) {
	fixture, repository, request := teamNewPreviewFixture(t)
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, fakeTeamNewPrepare(fixture.project))
	if err != nil {
		t.Fatal(err)
	}
	plan := preview.Plan
	plan.Fleet.Agents[0].Wrapper = &launch.Wrapper{Executable: "/opt/team-wrapper", Args: []string{"--profile", "lead"}}
	prepareRequest, err := teamPrepareRequest(plan, fixture.store, fixture.env)
	if err != nil {
		t.Fatal(err)
	}
	prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(t.Context(), prepareRequest)
	if err != nil {
		t.Fatal(err)
	}
	detailed.Participants[0].Wrapper = &launchapi.PrepareExecutableIdentity{Identity: json.RawMessage(`"wrapper-id"`)}
	detailed.Participants[0].ApprovalReviewer = "reviewer"
	detailed.Participants[0].TerminalOnlyReason = "daemon seat"
	detailed.Participants[0].BypassArgs = []string{"--dangerously-skip-permissions"}
	prepared.Preview.Participants[0].Command.Argv = append(prepared.Preview.Participants[0].Command.Argv, "--dangerously-skip-permissions")
	expected, seats, err := teamNewTrustFacts(plan, request, prepared, detailed)
	if err != nil {
		t.Fatal(err)
	}
	preview.Expected, preview.Seats = expected, seats
	token, err := teamNewTrustToken(expected)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*teamNewExpectedTrust)
	}{
		{name: "launcher", change: func(facts *teamNewExpectedTrust) { facts.Launcher = "commands" }},
		{name: "trust requirement", change: func(facts *teamNewExpectedTrust) { facts.TrustRequired = !facts.TrustRequired }},
		{name: "trust session", change: func(facts *teamNewExpectedTrust) { facts.TrustSession = "changed" }},
		{name: "replaced declaration", change: func(facts *teamNewExpectedTrust) { facts.ReplacesTeam = "changed" }},
		{name: "coordinator route", change: func(facts *teamNewExpectedTrust) { facts.Coordinator.Session = "changed" }},
		{name: "trust project", change: func(facts *teamNewExpectedTrust) { facts.TrustProjectRoot = "changed" }},
		{name: "trust action kind", change: func(facts *teamNewExpectedTrust) {
			facts.TrustActions = append(facts.TrustActions, teamNewTrustAction{Kind: "changed", AllowedDecisions: []string{"deny"}})
		}},
		{name: "executable identity", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].ExecutableIdentity = "changed" }},
		{name: "wrapper", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].Wrapper = "changed" }},
		{name: "wrapper identity", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].WrapperIdentity = "changed" }},
		{name: "approvals reviewer", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].ApprovalReviewer = "changed" }},
		{name: "terminal only", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].TerminalOnlyReason = "changed" }},
		{name: "bypass arguments", change: func(facts *teamNewExpectedTrust) { facts.Seats[0].BypassArgs = []string{"--changed"} }},
	} {
		t.Run("token covers "+test.name, func(t *testing.T) {
			changed := expected
			changed.Seats = append([]teamNewSeatTrust(nil), expected.Seats...)
			test.change(&changed)
			changedToken, err := teamNewTrustToken(changed)
			if err != nil || changedToken == token {
				t.Fatalf("%s did not change trust token: %q", test.name, changedToken)
			}
		})
	}
	var output bytes.Buffer
	if err := printTeamNewPreview(&output, preview); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"/opt/team-wrapper --profile lead", "wrapper-id", "approvals reviewer: reviewer", "terminal only: daemon seat", "runs commands without asking: --dangerously-skip-permissions", "--dangerously-skip-permissions"} {
		if !strings.Contains(output.String(), text) {
			t.Fatalf("preview omitted %q: %s", text, output.String())
		}
	}
}

func TestTeamNewTrustDriftRefusesBeforeApply(t *testing.T) {
	// teamNewPreviewFixture calls clearTeamOwnerEnvironment, which uses t.Setenv.
	testTeamNewTrustDriftRefusesBeforeApply(t,
		"trust requirement removed", "trust requirement added", "trust question", "executable identity")
}
func TestTeamNewTrustDriftRefusesBeforeApplyParticipant(t *testing.T) {
	testTeamNewTrustDriftRefusesBeforeApply(t,
		"wrapper identity", "approvals reviewer", "terminal only reason", "bypass arguments")
}
func testTeamNewTrustDriftRefusesBeforeApply(t *testing.T, selected ...string) {
	t.Helper()
	selectedRows := 0
	for _, test := range []struct {
		name, fact          string
		withoutInitialTrust bool
		mutate              func(*launchapi.PrepareResultV1, *launchapi.PrepareParticipantDetails)
	}{
		{name: "trust requirement removed", fact: "trust requirement", mutate: func(prepared *launchapi.PrepareResultV1, _ *launchapi.PrepareParticipantDetails) {
			prepared.RequiredActions = nil
		}},
		{name: "trust requirement added", fact: "trust requirement", withoutInitialTrust: true,
			mutate: func(_ *launchapi.PrepareResultV1, _ *launchapi.PrepareParticipantDetails) {}},
		{name: "trust question", fact: "trust question", mutate: func(prepared *launchapi.PrepareResultV1, _ *launchapi.PrepareParticipantDetails) {
			prepared.RequiredActions[0].AllowedDecisions = []launchapi.DecisionChoiceV1{launchapi.DecisionDeny}
		}},
		{name: "executable identity", fact: "executable identity", mutate: func(_ *launchapi.PrepareResultV1, participant *launchapi.PrepareParticipantDetails) {
			participant.Executable.Identity = json.RawMessage(`"changed"`)
		}},
		{name: "wrapper identity", fact: "wrapper identity", mutate: func(_ *launchapi.PrepareResultV1, participant *launchapi.PrepareParticipantDetails) {
			participant.Wrapper.Identity = json.RawMessage(`"changed"`)
		}},
		{name: "approvals reviewer", fact: "approvals reviewer", mutate: func(_ *launchapi.PrepareResultV1, participant *launchapi.PrepareParticipantDetails) {
			participant.ApprovalReviewer = "changed"
		}},
		{name: "terminal only reason", fact: "terminal-only reason", mutate: func(_ *launchapi.PrepareResultV1, participant *launchapi.PrepareParticipantDetails) {
			participant.TerminalOnlyReason = "changed"
		}},
		{name: "bypass arguments", fact: "bypass arguments", mutate: func(_ *launchapi.PrepareResultV1, participant *launchapi.PrepareParticipantDetails) {
			participant.BypassArgs = []string{"--changed"}
		}},
	} {
		if !slices.Contains(selected, test.name) {
			continue
		}
		selectedRows++
		t.Run(test.name, func(t *testing.T) {
			fixture, repository, request := teamNewPreviewFixture(t)
			cfg, _ := loadConfig(fixture.project)
			prepare := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
				prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
				if !test.withoutInitialTrust {
					prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
						Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
				}
				return prepared, detailed, err
			}
			preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, prepare)
			if err != nil {
				t.Fatal(err)
			}
			if test.name == "wrapper identity" {
				preview.Plan.Fleet.Agents[0].Wrapper = &launch.Wrapper{Executable: "/opt/team-wrapper"}
				prepareRequest := launchapi.PrepareRequestV1{Launcher: preview.Plan.Launcher, Intent: launchapi.LaunchIntentV1{
					Participants: []launchapi.ParticipantV1{{Handle: preview.Seats[0].Handle, Runnable: true,
						Executable: "claude", Args: []string{"--model", "claude-opus-5-5"}}},
				}}
				prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(t.Context(), prepareRequest)
				if err != nil {
					t.Fatal(err)
				}
				detailed.Participants[0].Wrapper = &launchapi.PrepareExecutableIdentity{Identity: json.RawMessage(`"original"`)}
				if !test.withoutInitialTrust {
					prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
						Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
				}
				preview.Expected, _, err = teamNewTrustFacts(preview.Plan, request, prepared, detailed)
				if err != nil {
					t.Fatal(err)
				}
			}
			if test.name == "approvals reviewer" || test.name == "bypass arguments" {
				preview.Expected.TrustQuestionVersion = 2
			}
			payload, err := json.Marshal(preview.Request)
			if err != nil {
				t.Fatal(err)
			}
			q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
			if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
				t.Fatalf("reserve found=%t err=%v", found, err)
			}
			if err := teamSaveProgress(fixture.store, q, board.OwnerActionPending, teamSetupApplied, board.AnswerResult{ActionID: q.ActionID}, preview.Plan); err != nil {
				t.Fatal(err)
			}
			applyCalls := 0
			operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
			operations.expectedTrust = &preview.Expected
			operations.confirmedTrust = true
			operations.prepareDetailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
				prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
				prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
					Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
				if test.name == "wrapper identity" {
					detailed.Participants[0].Wrapper = &launchapi.PrepareExecutableIdentity{Identity: json.RawMessage(`"original"`)}
				}
				test.mutate(&prepared, &detailed.Participants[0])
				return prepared, detailed, err
			}
			result := runTeamLaunch(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: teamSetupApplied}, q, preview.Plan, operations)
			if !strings.Contains(result.Reason, test.fact) || !strings.Contains(result.Reason, q.ActionID) || applyCalls != 0 {
				t.Fatalf("drift result = %+v, apply calls = %d", result, applyCalls)
			}
		})
	}
	if selectedRows != len(selected) {
		t.Fatalf("selected %d trust-drift rows, want %d", selectedRows, len(selected))
	}
}

// #2690: schema-2 catalogs must not fall back to another harness.
func TestTeamNewAbsentHarnessCatalogMeansNoCatalog(t *testing.T) {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "codex", Model: "gpt-5.5"}}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude", Models: map[string]string{"lead": "claude-opus-5-5"}, LauncherPreference: []string{"tmux", "commands"}}
	if _, _, err := teamFleet(request, teamActionRepository(request, repository)); err == nil {
		t.Fatal("codex seat resolved without a codex catalog")
	}
}

func TestTeamNewDefaultsUseOriginalMergedLead(t *testing.T) {
	configured := []board.TeamRepository{
		{Name: "products", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}, LauncherPreference: []string{"tmux"}},
		{Name: "products-fast", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"fast": "gpt-fast"}},
	}
	// With no --lead and no saved defaults, the team uses the lead model of
	// the original choice, and one coder like the lead.
	request := func(configured []board.TeamRepository, repository board.TeamRepository) []board.TeamCreateSeat {
		t.Helper()
		got, err := teamNewRequest(teamNewOptions{coders: -1, leadModel: board.MergedNewTeamLeadModel(configured, repository)}, teamDefaults{}, false, repository)
		if err != nil {
			t.Fatal(err)
		}
		return got.Seats
	}
	seats := request(configured, board.MergeNewTeamRepositories(configured)[0])
	if want := (board.TeamCreateSeat{Harness: "codex", Model: "gpt-5.5"}); len(seats) != 2 || seats[0].Harness != want.Harness || seats[0].Model != want.Model ||
		seats[1].Harness != want.Harness || seats[1].Model != want.Model {
		t.Fatalf("merged defaults = %+v", seats)
	}
	// Review finding on #3095: a claude entry without claude-opus-5-5 got that
	// model as the lead, and the plan refused it. The lead takes the first
	// model of the entry in sorted alias order.
	configured = []board.TeamRepository{{Name: "single", ProjectRoot: "/srv/single", Harness: "claude",
		Models: map[string]string{"sonnet": "claude-sonnet-5", "haiku": "claude-haiku-5"}, LauncherPreference: []string{"tmux"}}}
	if seats := request(configured, configured[0]); seats[0].Harness != "claude" || seats[0].Model != "claude-haiku-5" {
		t.Fatalf("single-root fallback = %+v", seats)
	}
}

func TestTeamNewRepositoryRefusesAmbiguousFolder(t *testing.T) {
	project := t.TempDir()
	if _, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatal(err)
	}
	_, _, err := teamNewRepository(project, "", []board.TeamRepository{
		{Name: "products", ProjectRoot: project, Base: "main", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
		{Name: "products-dev", ProjectRoot: project, Base: "dev", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}},
	})
	if err == nil || !strings.Contains(err.Error(), "products, products-dev") || !strings.Contains(err.Error(), "--repo <name>") {
		t.Fatalf("ambiguous selection = %v", err)
	}
}
