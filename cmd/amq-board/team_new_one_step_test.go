package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

// writeTeamNewHub makes the current folder a hub folder, as amq setup
// --coordinator leaves it: an .amqrc that selects the hub queue, and the
// launcher preference in .amq/launch.local.json.
func writeTeamNewHub(t *testing.T, launchers ...string) {
	t.Helper()
	amqrc, err := json.Marshal(route.Amqrc{Root: ".agent-mail"})
	if err != nil {
		t.Fatal(err)
	}
	local, err := launch.MarshalLocalConfig(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: launchers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(".amq", 0o700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{".amqrc": amqrc, filepath.Join(".amq", "launch.local.json"): local} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// removeTeamNewSetup removes the saved team defaults and the team.roots
// entry of the fixture, so its Git repository is a path that no entry names.
func removeTeamNewSetup(t *testing.T) {
	t.Helper()
	defaults, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{defaults, filepath.Join(os.Getenv("HOME"), ".amq", "board.json")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// newUnlistedTeamNewRepository makes a Git repository that no team.roots
// entry names, in a folder named alpha: the fake AMQ serves one team session,
// alpha.
func newUnlistedTeamNewRepository(t *testing.T) string {
	t.Helper()
	removeTeamNewSetup(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(parent, "alpha")
	for _, args := range [][]string{{"init", "-q", project}, {"-C", project, "-c", "user.email=a@b", "-c", "user.name=a", "-c", "maintenance.auto=false", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	t.Setenv("AMQ_TEST_TEAM_PROJECT", project)
	return project
}

// newUnlistedTeamNewHub is a hub folder, the current folder, with a published
// coordinator, and a Git repository that no team.roots entry names. No team
// defaults are saved.
func newUnlistedTeamNewHub(t *testing.T) string {
	t.Helper()
	newTeamNewCommandFixture(t, "claude", "claude")
	project := newUnlistedTeamNewRepository(t)
	publishHubCoordinatorSeat(t, enterHubQueueForTest(t), "office", "coordinator")
	writeTeamNewHub(t, "tmux", "commands")
	return project
}

// In the hub folder, amq team new <path> previews a team for a Git
// repository that no team.roots entry names, with no saved defaults: the lead
// runs claude-opus-5-5 on claude, one coder runs like the lead, and the
// launcher is the first managed launcher of the hub folder. The preview says
// that Enter approves the path. No roots add, sync or defaults step comes
// first.
func TestTeamNewPreviewsAnUnlistedPathInOneStep(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	code, stdout, stderr := runTeamCaptured(t, "new", project, "--dry-run")
	for _, want := range []string{
		"Team: alpha\n",
		"\nRepository: alpha (" + project + "), not in team.roots; this preview approves the path\n",
		"\nLauncher: tmux\n",
		"\nCoordinator: coordinator in session office;",
		"\nSeat lead alpha-lead: claude claude-opus-5-5\n",
		"\nSeat coder alpha-1: claude claude-opus-5-5\n",
		"\nDry run: no team action was reserved",
	} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("missing %q: exit %d\nstdout:\n%s\nstderr:\n%s", want, code, stdout, stderr)
		}
	}
	if seats := strings.Count(stdout, "\nSeat "); seats != 2 {
		t.Fatalf("preview has %d seats, want a lead and one coder:\n%s", seats, stdout)
	}
}

// The repository path can be one word before or after the flags. With --repo
// as well, or with a second word, team new refuses the call.
func TestTeamNewTakesTheRepositoryPathAsOneWord(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	code, stdout, stderr := runTeamCaptured(t, "new", "--coders", "2", project, "--dry-run")
	if code != 0 || !strings.Contains(stdout, " ("+project+"), not in team.roots") || strings.Count(stdout, "\nSeat coder ") != 2 {
		t.Fatalf("path after a flag: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, args := range [][]string{
		{"new", project, "--repo", project, "--dry-run"},
		{"new", "--dry-run", project, "other"},
	} {
		code, stdout, stderr := runTeamCaptured(t, args...)
		if code != exitUsage || stdout != "" || stderr != "amq-board: team new accepts one repository path, as a word or as --repo\n" {
			t.Fatalf("%v: exit %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
		}
	}
}

// Enter creates the team of a path that no team.roots entry names. The trust
// token binds the path and the folder identity that the preview showed, so
// the creation needs no entry.
func TestTeamNewEnterCreatesATeamForAnUnlistedPath(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "claude")
	project := newUnlistedTeamNewRepository(t)
	// The fake AMQ reads the new repository path from its environment.
	runner := fixture.env.Run.(execRunner)
	runner.amqEnv = boardTestEnvironmentWithoutProviders(t)
	fixture.env.Run = runner
	resolve := func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error) {
		return fixture.store, fixture.env, fixture.state, nil
	}
	t.Chdir(t.TempDir())
	writeTeamNewHub(t, "tmux", "commands")
	if err := fixture.store.Commit(t.Context(), board.Acquisition{ProjectID: fixture.state.ProjectID, Input: fixture.state.Input}); err != nil {
		t.Fatal(err)
	}
	hooks := quietTeamNewHooks(t)
	confirms, applyCalls := 0, 0
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { confirms++; return true, nil }
	var submitted board.AnswerRequest
	var launched []string
	hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submitted = q
		apply := fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
		return submitTeamNewActionWithApply(ctx, store, env, preview, q, func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
			for _, participant := range request.Prepare.Intent.Participants {
				launched = append(launched, participant.Handle+" "+filepath.Base(participant.Executable)+" "+strings.Join(participant.Args, " "))
			}
			return apply(ctx, request)
		})
	}
	options := teamNewOptions{repo: project, coders: -1, mission: teamNewDefaultMission}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, resolve, hooks); err != nil {
		t.Fatalf("team new: %v\nstdout:\n%s", err, stdout.String())
	}
	if confirms != 1 || applyCalls != 1 || !strings.Contains(stdout.String(), "not in team.roots; this preview approves the path") || !strings.Contains(stdout.String(), "Team alpha launched") {
		t.Fatalf("confirms=%d applies=%d output=%q", confirms, applyCalls, stdout.String())
	}
	if want := []string{"alpha-lead claude --model claude-opus-5-5", "alpha-1 claude --model claude-opus-5-5"}; len(launched) != 2 ||
		!strings.HasPrefix(launched[0], want[0]) || !strings.HasPrefix(launched[1], want[1]) {
		t.Fatalf("launched seats = %q, want the prefixes %q", launched, want)
	}
	record, found, err := fixture.store.LookupOwnerAction(submitted)
	if err != nil || !found || record.State != teamComplete || !record.Terminal {
		t.Fatalf("completed action: found=%t state=%q terminal=%t err=%v", found, record.State, record.Terminal, err)
	}
}

// Without exact trust, creation still needs a team.roots entry for its
// repository.
func TestTeamCreateWithoutExactTrustNeedsATeamRootsEntry(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := fixture.request
	request.Repository = "unlisted"
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := fixture.answer
	q.Payload = string(payload)
	applyCalls := 0
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, q, newTeamTestOperations(t, fixture.base, false, &applyCalls), func(context.Context) bool { return true })
	if result.Reason != "repository is not configured for team creation" || applyCalls != 0 {
		t.Fatalf("request without exact trust = %+v, apply calls = %d", result, applyCalls)
	}
	if _, found, err := fixture.store.ReadOwnerAction(q.ActionID); err != nil || found {
		t.Fatalf("the refused answer reserved the action: found=%t err=%v", found, err)
	}
}

// A repository in team.roots with saved defaults keeps its request: the
// saved seats and launcher, the configured name, and no unlisted line.
func TestTeamNewRegisteredRepositoryKeepsItsRequest(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
	var submitted teamNewPreview
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, _ board.AnswerRequest) board.AnswerResult {
		submitted = preview
		return completeTeamNewResult(preview)
	}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	want := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: teamNewDefaultMission, Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}, {Type: "coder", Harness: "codex", Model: "gpt-5.5"}}}
	if !reflect.DeepEqual(submitted.Request, want) || submitted.Expected.TrustProjectRoot != fixture.project || submitted.Expected.Launcher != "tmux" {
		t.Fatalf("submitted request = %+v, trust root = %q, launcher = %q", submitted.Request, submitted.Expected.TrustProjectRoot, submitted.Expected.Launcher)
	}
	if !strings.Contains(stdout.String(), "\nRepository: alpha ("+fixture.project+")\n") {
		t.Fatalf("preview:\n%s", stdout.String())
	}
}

// The repository of the preview counts only under exact trust: a request
// without exact trust that carries one still needs a team.roots entry.
func TestTeamCreateUsesThePreviewRepositoryOnlyUnderExactTrust(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := fixture.request
	request.Repository = "unlisted"
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := fixture.answer
	q.Payload = string(payload)
	applyCalls := 0
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	operations.repository = &board.TeamRepository{Name: "unlisted", ProjectRoot: fixture.project, Harness: "claude",
		Models: map[string]string{"standard": "model-coder"}, LauncherPreference: []string{"tmux", "commands"}}
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, q, operations, func(context.Context) bool { return true })
	if result.Reason != "repository is not configured for team creation" || applyCalls != 0 {
		t.Fatalf("request without exact trust = %+v, apply calls = %d", result, applyCalls)
	}
}

// The hub launcher file is read only for a repository that no team.roots
// entry names, and only when no flag and no saved default gives the
// launcher. Then a hub file that does not parse stops the preview, and the
// error names the file. In every other run, it is not read.
func TestTeamNewReadsTheHubLauncherFileOnlyWhenItIsUsed(t *testing.T) {
	writeBadHubFile := func(t *testing.T) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(".amq", "launch.local.json"), []byte(`{"schema": 1, "launcher_preference": ["no-such-launcher"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("unlisted path", func(t *testing.T) {
		project := newUnlistedTeamNewHub(t)
		writeBadHubFile(t)
		code, stdout, stderr := runTeamCaptured(t, "new", project, "--launcher", "tmux", "--dry-run")
		if code != 0 || !strings.Contains(stdout, "\nLauncher: tmux\n") {
			t.Fatalf("with --launcher: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		code, stdout, stderr = runTeamCaptured(t, "new", project, "--dry-run")
		if code == 0 || stdout != "" || !strings.Contains(stderr, filepath.Join(".amq", "launch.local.json")) {
			t.Fatalf("without --launcher: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		var saved bytes.Buffer
		if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "1:claude:claude-opus-5-5", "--launcher", "tmux"}, &saved); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr = runTeamCaptured(t, "new", project, "--dry-run")
		if code != 0 || !strings.Contains(stdout, "\nLauncher: tmux\n") {
			t.Fatalf("with saved defaults: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
	})
	t.Run("listed repository without saved defaults", func(t *testing.T) {
		newTeamNewCommandFixture(t, "claude", "claude")
		defaults, err := teamDefaultsPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(defaults); err != nil {
			t.Fatal(err)
		}
		publishHubCoordinatorSeat(t, enterHubQueueForTest(t), "office", "coordinator")
		writeTeamNewHub(t, "tmux", "commands")
		writeBadHubFile(t)
		code, stdout, stderr := runTeamCaptured(t, "new", "--repo", "alpha", "--dry-run")
		if code != 0 || !strings.Contains(stdout, "\nLauncher: tmux\n") || strings.Contains(stdout, "not in team.roots") {
			t.Fatalf("listed repository: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
	})
}

// writeTeamNewRoots writes the team.roots entries of the user board file.
func writeTeamNewRoots(t *testing.T, roots ...board.TeamRepository) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"team": map[string]any{"roots": roots}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Review finding on #3095: on a path, --harness alone kept the coder model
// of another harness, and the preview showed codex with a claude model. Both
// the default coder and a saved coder need --coder-model then.
func TestTeamNewHarnessOnAPathNeedsACoderModel(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	want := "amq-board: --harness codex needs --coder-model: the coder model claude-opus-5-5 is for claude\n"
	code, stdout, stderr := runTeamCaptured(t, "new", project, "--harness", "codex", "--dry-run")
	if code != exitUsage || stdout != "" || stderr != want {
		t.Fatalf("default coder: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = runTeamCaptured(t, "new", project, "--harness", "codex", "--coder-model", "gpt-5.5", "--dry-run")
	if code != 0 || !strings.Contains(stdout, "\nSeat coder alpha-1: codex gpt-5.5\n") {
		t.Fatalf("with --coder-model: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var saved bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "1:claude:claude-opus-5-5", "--launcher", "tmux"}, &saved); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runTeamCaptured(t, "new", project, "--harness", "codex", "--dry-run")
	if code != exitUsage || stdout != "" || stderr != want {
		t.Fatalf("saved coder: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// Review finding on #3095: a path kept only the first launcher of the hub
// folder, so an unavailable first launcher stopped the run. The team keeps
// the order of the hub: the first one, then the rest.
func TestTeamNewPathKeepsTheHubLauncherOrder(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	writeTeamNewHub(t, "rex", "tmux", "commands")
	code, stdout, stderr := runTeamCaptured(t, "new", project, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "\nLauncher: tmux\n") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// teamNewRootsEntry is a team.roots entry for the folder root.
func teamNewRootsEntry(name, root string) board.TeamRepository {
	return board.TeamRepository{Name: name, ProjectRoot: root, Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}, LauncherPreference: []string{"tmux", "commands"}}
}

// Review finding on #3095: a team.roots entry that was ignored left the path
// unlisted without a word. The run prints the team.roots warnings.
func TestTeamNewPrintsTheTeamRootsWarnings(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	writeTeamNewRoots(t, teamNewRootsEntry("beta", t.TempDir()), teamNewRootsEntry("beta", project))
	code, stdout, stderr := runTeamCaptured(t, "new", project, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "not in team.roots") || !strings.Contains(stderr, `team.roots entry "beta" is listed twice; the first entry wins`) {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// Review finding on #3095: a team.roots entry that named the folder through a
// symlink left the path unlisted without a word. Team new refuses the run
// and names the entry.
func TestTeamNewRefusesAnEntryThatNamesThePathOtherwise(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	writeTeamNewRoots(t, teamNewRootsEntry("beta", link))
	code, stdout, stderr := runTeamCaptured(t, "new", project, "--dry-run")
	want := `amq-board: team.roots entry "beta" names this repository as ` + link + "; change its project_root to " + project + "\n"
	if code != exitUsage || stdout != "" || stderr != want {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// Review finding on #3095: the --plan JSON did not say that the path is not
// in team.roots. Its request, without coder flags or saved defaults, is the
// lead and one coder like the lead.
func TestTeamNewPlanSaysThePathIsUnlisted(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	plan := teamNewPlan(t, project)
	want := teamNewTestRequest(board.TeamCreateSeat{Type: "coder", Harness: "claude", Model: "claude-opus-5-5"})
	if !plan.Unlisted || !reflect.DeepEqual(plan.Request, want) {
		t.Fatalf("unlisted %t, request = %+v, want %+v", plan.Unlisted, plan.Request, want)
	}
}

// 0m5w6.4: registration advertised Opus even when only Haiku and Sonnet were listed.
func TestTeamNewListedEntryWithoutTheDefaultLeadModel(t *testing.T) {
	project := newUnlistedTeamNewHub(t)
	code, stdout, stderr := runTeamCaptured(t, "roots", "add", project, "--name", "alpha", "--harness", "claude",
		"--launcher", "tmux", "--model", "sonnet=claude-sonnet-5", "--model", "haiku=claude-haiku-5")
	if code != 0 || !strings.Contains(stdout, "Lead model: claude-haiku-5\n") {
		t.Fatalf("registration exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runTeamCaptured(t, "new", project, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "\nSeat lead alpha-lead: claude claude-haiku-5\n") || strings.Contains(stdout, "not in team.roots") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}
