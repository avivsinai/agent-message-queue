package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/update"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const teamNewDefaultMission = "Read the project and report the first verified next step. Do not change files."

type teamNewOptions struct {
	name, repo, lead, harness, coderModel, launcher, mission string
	coders                                                   int
	dryRun, plan                                             bool
}

type teamNewPreview struct {
	ActionID    string                    `json:"action_id"`
	Request     board.TeamCreateRequest   `json:"request"`
	ProjectRoot string                    `json:"project_root"`
	Launcher    string                    `json:"launcher"`
	PlanDigest  string                    `json:"plan_digest"`
	Outcome     string                    `json:"outcome"`
	Reason      string                    `json:"reason,omitempty"`
	Seats       []teamNewSeatPreview      `json:"seats"`
	Plan        teamCreatePlan            `json:"-"`
	Prepared    launchapi.PrepareResultV1 `json:"-"`

	trustConfirmation bool
}

type teamNewSeatPreview struct {
	Type           string   `json:"type"`
	Handle         string   `json:"handle"`
	Harness        string   `json:"harness"`
	Model          string   `json:"model"`
	Executable     string   `json:"executable"`
	Argv           []string `json:"argv"`
	Cwd            string   `json:"cwd,omitempty"`
	Worktree       string   `json:"worktree,omitempty"`
	EnvOverlayKeys []string `json:"env_overlay_keys,omitempty"`
}

func teamNewRootsAddHint(path string) string {
	if path == "" {
		path = "/absolute/path/to/repo"
	}
	return fmt.Sprintf("amq-board team roots add %s --name my-repo --harness claude --launcher tmux --model opus=claude-opus-5-5 --default-coder opus", path)
}

func teamNewRepository(cwd, selected string, roots []board.TeamRepository) (board.TeamRepository, error) {
	if selected != "" {
		for _, root := range roots {
			if root.Name == selected {
				return root, nil
			}
		}
	}
	path := selected
	if path == "" {
		path = cwd
	}
	canonical, err := launch.ResolveProjectRoot(path, cwd)
	if err != nil {
		return board.TeamRepository{}, exitcode.UsageError("%v", err)
	}
	top, err := workspace.TopLevel(canonical)
	if err != nil {
		return board.TeamRepository{}, errors.New("team new requires a configured Git worktree; add one with " + teamNewRootsAddHint(""))
	}
	for _, root := range roots {
		if root.ProjectRoot == filepath.Clean(top) {
			return root, nil
		}
	}
	return board.TeamRepository{}, exitcode.UsageError("Git worktree %s is not configured for team new; add it with %s", top, teamNewRootsAddHint(top))
}

func teamNewRequest(options teamNewOptions, defaults teamDefaults, haveDefaults bool, repository board.TeamRepository) (board.TeamCreateRequest, error) {
	if options.coders < -1 {
		return board.TeamCreateRequest{}, exitcode.UsageError("--coders cannot be negative")
	}
	if !haveDefaults && options.lead == "" {
		return board.TeamCreateRequest{}, exitcode.UsageError("no team defaults are saved; pass --lead or run amq team defaults first")
	}
	lead := options.lead
	if lead == "" {
		lead = defaults.Seats[0].Harness + ":" + defaults.Seats[0].Model
	}
	leadHarness, leadModel, err := parseTeamHarnessModel(lead, launch.ClaudeProvider)
	if err != nil {
		return board.TeamCreateRequest{}, exitcode.UsageError("invalid --lead: %v", err)
	}
	seats := []board.TeamCreateSeat{{Type: "lead", Harness: leadHarness, Model: leadModel}}
	coderSeats := append([]board.TeamCreateSeat(nil), defaults.Seats[1:]...)
	if !haveDefaults {
		coderSeats = nil
	}
	if options.coders >= 0 && options.coders != len(coderSeats) {
		template := board.TeamCreateSeat{Type: "coder", Harness: repository.Harness}
		if len(coderSeats) > 0 {
			template = coderSeats[0]
			for _, seat := range coderSeats[1:] {
				if seat != template && (options.harness == "" || options.coderModel == "") {
					return board.TeamCreateRequest{}, exitcode.UsageError("mixed coder defaults; pass --harness and --coder-model, or save new defaults with amq team defaults")
				}
			}
		}
		coderSeats = make([]board.TeamCreateSeat, options.coders)
		for i := range coderSeats {
			coderSeats[i] = template
		}
	}
	for i := range coderSeats {
		if options.harness != "" {
			coderSeats[i].Harness = options.harness
		}
		if options.coderModel != "" {
			coderSeats[i].Model = options.coderModel
		}
		if coderSeats[i].Harness == "" || coderSeats[i].Model == "" {
			return board.TeamCreateRequest{}, exitcode.UsageError("coder harness and full model are required; pass --harness and --coder-model or save defaults")
		}
	}
	seats = append(seats, coderSeats...)
	launcher := options.launcher
	if launcher == "" {
		launcher = defaults.Launcher
	}
	mission := options.mission
	if mission == "" {
		mission = teamNewDefaultMission
	}
	name := options.name
	if name == "" {
		name = repository.Name
	}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: name, Repository: repository.Name, Mission: mission, Seats: seats, Launcher: launcher}
	raw, err := json.Marshal(request)
	if err != nil {
		return board.TeamCreateRequest{}, err
	}
	request, err = board.DecodeTeamCreatePayload(string(raw))
	if err != nil {
		return board.TeamCreateRequest{}, exitcode.UsageError("%v; pass a valid name and team settings", err)
	}
	return request, nil
}

func previewTeamCreate(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, cfg board.FileConfig,
	request board.TeamCreateRequest, repository board.TeamRepository, actionID string,
	prepare func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error)) (teamNewPreview, error) {
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		return teamNewPreview{}, err
	}
	healthy := map[string]bool{}
	for _, source := range state.Input.Results {
		healthy[source.Name] = source.Result.Status == board.StatusOK && !source.Result.ReadFailed
	}
	if !healthy["amq"] || !healthy["amq-history"] {
		return teamNewPreview{}, errors.New("published AMQ sources are unavailable or degraded")
	}
	if err := board.CheckFreshnessAt(state, cfg.Board, env.Now(), store.Freshness()); err != nil {
		return teamNewPreview{}, errors.New("update first: the published view is stale")
	}
	plan, err := makeTeamCreatePlan(request, repository, store, env.Now())
	if err != nil {
		return teamNewPreview{}, err
	}
	coordinator, coordinatorCount := board.TeamCoordinatorFromRoster(state.ProjectFresh(cfg.Board, env.Now(), version, store.Freshness()).Roster)
	if coordinatorCount > 1 || (coordinatorCount == 1 && (coordinator.Session == "" || fsq.ValidateHandle(coordinator.Handle) != nil || fsq.ValidateHandle(coordinator.Session) != nil)) {
		return teamNewPreview{}, errors.New("the published coordinator route is missing, ambiguous, or invalid")
	}
	plan.Coordinator = coordinator
	pinned, err := teamBaseEnvironmentWithResolver(ctx, store, env, func(ctx context.Context, env board.Env, selection boardSelection) (board.Store, board.Env, error) {
		return resolveBoardSelectionGuardedWithHost(ctx, env, selection, false, boardHostIDReadOnly)
	})
	if err != nil {
		return teamNewPreview{}, err
	}
	if err := team.CheckLaunchAllowed(store.BaseRoot, request.Name); err != nil {
		return teamNewPreview{}, err
	}
	exists, err := teamSessionExists(ctx, pinned, store.BaseRoot, request.Name)
	if err != nil {
		return teamNewPreview{}, err
	}
	if exists {
		return teamNewPreview{}, errors.New("team name is already used by a session")
	}
	launcher, err := teamSetupPreflight(ctx, pinned, plan)
	if err != nil {
		return teamNewPreview{}, err
	}
	plan.Launcher = launcher
	prepareRequest, err := teamPrepareRequest(plan, store, pinned)
	if err != nil {
		return teamNewPreview{}, err
	}
	prepared, err := prepare(ctx, prepareRequest)
	if err != nil {
		return teamNewPreview{}, err
	}
	if prepared.ResultVersion != launchapi.ResultVersionV1 || prepared.SubjectSchema != launchapi.SubjectSchemaV2 {
		return teamNewPreview{}, errors.New("launch preview does not match the team plan")
	}
	if prepared.Outcome == launchapi.PrepareOutcomeUnsupported {
		return teamNewPreview{}, exitcode.ActionRequiredError("launch preparation refused: %s", prepared.Reason)
	}
	if prepared.Outcome != launchapi.PrepareOutcomeReady && prepared.Outcome != launchapi.PrepareOutcomeActionRequired ||
		prepared.Preview.Target != prepareRequest.Target || prepared.Preview.Backend != launcher ||
		len(prepared.PlanDigest) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(prepared.PlanDigest, "sha256:") ||
		len(prepared.Preview.Participants) != len(plan.Fleet.Agents) {
		return teamNewPreview{}, errors.New("launch preview does not match the team plan")
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(prepared.PlanDigest, "sha256:")); err != nil {
		return teamNewPreview{}, errors.New("launch preview has an invalid plan digest")
	}
	preview := teamNewPreview{ActionID: actionID, Request: request, ProjectRoot: repository.ProjectRoot,
		Launcher: launcher, PlanDigest: prepared.PlanDigest, Outcome: prepared.Outcome, Reason: prepared.Reason,
		Plan: plan, Prepared: prepared, Seats: []teamNewSeatPreview{},
		trustConfirmation: slices.ContainsFunc(prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
			return action.Kind == launchapi.RequiredActionTrustConfirmation
		})}
	for i, participant := range prepared.Preview.Participants {
		agent := plan.Fleet.Agents[i]
		if participant.Handle != agent.Handle {
			return teamNewPreview{}, errors.New("launch preview participant does not match the team plan")
		}
		if participant.PlannedOutcome == launchapi.PrepareOutcomeUnsupported {
			return teamNewPreview{}, exitcode.ActionRequiredError("launch preparation refused: %s (%s) is not supported by the installed harness", participant.Handle, participant.Provider)
		}
		if participant.Command == nil || len(participant.Command.Argv) == 0 {
			return teamNewPreview{}, errors.New("launch preview participant does not match the team plan")
		}
		keys := make([]string, 0, len(participant.Command.EnvOverlay))
		for key := range participant.Command.EnvOverlay {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		seat := teamNewSeatPreview{Type: request.Seats[i].Type, Handle: agent.Handle, Harness: request.Seats[i].Harness,
			Model: request.Seats[i].Model, Executable: participant.Command.Argv[0], Argv: slices.Clone(participant.Command.Argv),
			Cwd: participant.Command.Cwd, EnvOverlayKeys: keys}
		if participant.Worktree != nil {
			seat.Worktree = participant.Worktree.Path
		}
		preview.Seats = append(preview.Seats, seat)
	}
	return preview, nil
}

func printTeamNewPreview(writer io.Writer, preview teamNewPreview) error {
	if _, err := fmt.Fprintf(writer, "Action: %s\nRepository: %s (%s)\nMission: %s\nLauncher: %s\nOutcome: %s\nPlan digest: %s\n",
		preview.ActionID, preview.Request.Repository, preview.ProjectRoot, preview.Request.Mission, preview.Launcher, preview.Outcome, preview.PlanDigest); err != nil {
		return err
	}
	if preview.trustConfirmation {
		if _, err := fmt.Fprintln(writer, "Trust: exact launch subject confirmation required"); err != nil {
			return err
		}
	}
	for _, seat := range preview.Seats {
		if _, err := fmt.Fprintf(writer, "Seat %s %s: %s %s\n  command: %s\n", seat.Type, seat.Handle, seat.Harness, seat.Model, strings.Join(seat.Argv, " ")); err != nil {
			return err
		}
		if seat.Cwd != "" {
			if _, err := fmt.Fprintf(writer, "  cwd: %s\n", seat.Cwd); err != nil {
				return err
			}
		}
		if seat.Worktree != "" {
			if _, err := fmt.Fprintf(writer, "  worktree: %s\n", seat.Worktree); err != nil {
				return err
			}
		}
		if len(seat.EnvOverlayKeys) != 0 {
			if _, err := fmt.Fprintf(writer, "  environment keys: %s\n", strings.Join(seat.EnvOverlayKeys, ",")); err != nil {
				return err
			}
		}
	}
	return nil
}

func runTeamNew(args []string, stdin io.Reader, stdout io.Writer) int {
	if err := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	flags := flag.NewFlagSet("amq-board team new", flag.ContinueOnError)
	var options teamNewOptions
	flags.StringVar(&options.name, "name", "", "team name (defaults to repository name)")
	flags.StringVar(&options.repo, "repo", "", "configured repository name or Git path")
	flags.StringVar(&options.lead, "lead", "", "lead as [harness:]full-model-id")
	flags.IntVar(&options.coders, "coders", -1, "number of coders")
	flags.StringVar(&options.harness, "harness", "", "coder harness")
	flags.StringVar(&options.coderModel, "coder-model", "", "full model ID for every coder")
	flags.StringVar(&options.launcher, "launcher", "", "managed launcher from the repository preference")
	flags.StringVar(&options.mission, "mission", teamNewDefaultMission, "initial mission")
	flags.BoolVar(&options.dryRun, "dry-run", false, "print the preview without creating anything")
	flags.BoolVar(&options.plan, "plan", false, "print the preview as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "amq-board: team new accepts no positional arguments")
		return exitUsage
	}
	if err := runTeamNewPreview(options, stdin, stdout, resolveTeamNewPreviewContext); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	return 0
}

func runTeamNewPreview(options teamNewOptions, _ io.Reader, stdout io.Writer,
	resolve func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error)) error {
	if !options.dryRun {
		return exitcode.UsageError("team creation needs the confirmation path; use --dry-run for this preview")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cfg, _ := loadConfig(cwd)
	repository, err := teamNewRepository(cwd, options.repo, cfg.Board.TeamRoots)
	if err != nil {
		return err
	}
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		return err
	}
	defaults, haveDefaults, err := readTeamDefaults(defaultsPath)
	if err != nil {
		return err
	}
	request, err := teamNewRequest(options, defaults, haveDefaults, repository)
	if err != nil {
		return err
	}
	amqExecutable, err := teamNewSiblingExecutable("amq")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := validateTeamNewSiblingVersion(ctx, amqExecutable); err != nil {
		return err
	}
	store, env, state, err := resolve(ctx, cwd, amqExecutable)
	if err != nil {
		return err
	}
	actionID, err := newBoardActionID(env.Now())
	if err != nil {
		return err
	}
	preview, err := previewTeamCreate(ctx, store, env, state, cfg, request, repository, actionID, launchapi.Prepare)
	if err != nil {
		return err
	}
	if options.plan {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(preview)
	}
	if err := printTeamNewPreview(stdout, preview); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "Dry run: no team action was reserved and no project files were changed.")
	return err
}

func resolveTeamNewPreviewContext(ctx context.Context, cwd, amqExecutable string) (board.Store, board.Env, board.Snapshot, error) {
	store, env, err := resolveBoardSelectionGuardedWithHost(ctx, newEnv(cwd, execRunner{amqExe: amqExecutable}), boardSelection{}, true, boardHostIDReadOnly)
	if err != nil {
		return board.Store{}, env, board.Snapshot{}, err
	}
	state, err := store.ReadContext(ctx)
	return store, env, state, err
}

func teamNewSiblingExecutable(name string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	if filepath.Ext(executable) == ".exe" {
		name += ".exe"
	}
	path := filepath.Join(filepath.Dir(executable), name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("required sibling %s is unavailable next to amq-board", name)
	}
	return path, nil
}

func validateTeamNewSiblingVersion(ctx context.Context, path string) error {
	output, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return fmt.Errorf("read sibling amq version: %w", err)
	}
	if update.NormalizeVersion(strings.TrimSpace(string(output))) != update.NormalizeVersion(version) {
		return errors.New("installed amq and amq-board versions differ; reinstall the matching release")
	}
	return nil
}
