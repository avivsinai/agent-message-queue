package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/semver"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const teamNewDefaultMission = "Read the project and report the first verified next step. Do not change files."

type teamNewOptions struct {
	name, repo, lead, harness, coderModel, launcher, mission string
	actionID, trust, withdraw                                string
	coders                                                   int
	dryRun, plan, yes, request                               bool
	choices, consultants, coderValues                        teamNewChoiceList
	explicit                                                 map[string]bool
	// agentNotice is set for a plain preview from an agent session. It names
	// the folder and the command the owner runs, in place of the token.
	agentNotice string
	// leadModel is the lead model of the selected team.roots choice, for a
	// run with no --lead and no saved defaults.
	leadModel string
	// unlisted marks a repository path that no team.roots entry names. It
	// takes its models from the request, so no later check compares a model
	// with its harness.
	unlisted bool
}

type teamNewDetailedPrepareFunc func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error)

type teamNewSeatTrust struct {
	Handle             string   `json:"handle"`
	ExecutableIdentity string   `json:"executable_identity"`
	Wrapper            string   `json:"wrapper,omitempty"`
	WrapperIdentity    string   `json:"wrapper_identity,omitempty"`
	ApprovalReviewer   string   `json:"approval_reviewer,omitempty"`
	TerminalOnlyReason string   `json:"terminal_only_reason,omitempty"`
	BypassArgs         []string `json:"bypass_args,omitempty"`
}

type teamNewTrustAction struct {
	Kind             string   `json:"kind"`
	AllowedDecisions []string `json:"allowed_decisions"`
}

type teamNewExpectedTrust struct {
	PlanDigest           string               `json:"plan_digest"`
	Launcher             string               `json:"launcher"`
	TrustQuestionVersion int                  `json:"trust_question_version"`
	TrustRequired        bool                 `json:"trust_required"`
	TrustSession         string               `json:"trust_session"`
	TrustProjectRoot     string               `json:"trust_project_root"`
	RepositoryID         string               `json:"repository_id"`
	TrustActions         []teamNewTrustAction `json:"trust_actions"`
	Seats                []teamNewSeatTrust   `json:"seats"`
	ReplacesTeam         string               `json:"replaces_team,omitempty"`

	// Coordinator is the upward relay route that the lead brief carries.
	Coordinator board.TeamCoordinator `json:"coordinator"`
}

func teamNewTrustToken(expected teamNewExpectedTrust) (string, error) {
	raw, err := json.Marshal(expected)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type teamNewPreview struct {
	ActionID    string                    `json:"action_id"`
	Request     board.TeamCreateRequest   `json:"request"`
	ProjectRoot string                    `json:"project_root"`
	Launcher    string                    `json:"launcher"`
	PlanDigest  string                    `json:"plan_digest"`
	TrustToken  string                    `json:"trust_token,omitempty"`
	Outcome     string                    `json:"outcome"`
	Reason      string                    `json:"reason,omitempty"`
	Replaces    string                    `json:"replaces,omitempty"`
	Seats       []teamNewSeatPreview      `json:"seats"`
	Plan        teamCreatePlan            `json:"-"`
	Prepared    launchapi.PrepareResultV1 `json:"-"`
	Expected    teamNewExpectedTrust      `json:"-"`
	// PreviewContext "agent_session" marks a preview the owner must repeat:
	// it has no trust token, even when the outcome is ready.
	PreviewContext string `json:"preview_context,omitempty"`
	// Unlisted marks a repository path that no team.roots entry names: this
	// preview approves the path.
	Unlisted bool `json:"repository_unlisted,omitempty"`

	trustConfirmation bool
	confirmedTrust    bool
	agentNotice       string
	prepareDetailed   teamNewDetailedPrepareFunc
	afterCommit       func()
	afterUndo         func()

	// repository is the repository that this preview approves.
	repository *board.TeamRepository
}

type teamNewSeatPreview struct {
	Type               string   `json:"type"`
	Handle             string   `json:"handle"`
	Harness            string   `json:"harness"`
	Provider           string   `json:"provider"`
	Model              string   `json:"model"`
	Executable         string   `json:"executable"`
	Argv               []string `json:"argv"`
	Cwd                string   `json:"cwd,omitempty"`
	Worktree           string   `json:"worktree,omitempty"`
	EnvOverlayKeys     []string `json:"env_overlay_keys,omitempty"`
	ExecutableIdentity string   `json:"executable_identity"`
	Wrapper            string   `json:"wrapper,omitempty"`
	WrapperIdentity    string   `json:"wrapper_identity,omitempty"`
	ApprovalReviewer   string   `json:"approval_reviewer,omitempty"`
	TerminalOnlyReason string   `json:"terminal_only_reason,omitempty"`
	BypassArgs         []string `json:"bypass_args,omitempty"`
}

// teamNewRepository returns the repository of the folder and whether a
// team.roots entry names it. A Git worktree that no entry names is an
// unlisted repository.
func teamNewRepository(cwd, selected string, roots []board.TeamRepository) (board.TeamRepository, bool, error) {
	merged := board.MergeNewTeamRepositories(roots)
	if selected != "" {
		// Keep older CLI aliases usable with the full merged provider choice.
		if root, ok := board.MergedNewTeamRepository(roots, selected); ok {
			return root, true, nil
		}
	}
	path := selected
	if path == "" {
		path = cwd
	}
	canonical, err := launch.ResolveProjectRoot(path, cwd)
	if err != nil {
		return board.TeamRepository{}, false, exitcode.UsageError("%v", strings.ReplaceAll(err.Error(), "--project-root", "repository path"))
	}
	top, err := workspace.TopLevel(canonical)
	if err != nil {
		return board.TeamRepository{}, false, fmt.Errorf("team new requires a Git worktree, and %s is not in one; pass the path of the repository", board.Clean(canonical))
	}
	topInfo, err := os.Stat(top)
	if err != nil {
		return board.TeamRepository{}, false, err
	}
	matches := []board.TeamRepository{}
	var other *board.TeamRepository
	for _, root := range merged {
		resolvedRoot, err := launch.ResolveProjectRoot(root.ProjectRoot, cwd)
		if err == nil && resolvedRoot == filepath.Clean(top) {
			matches = append(matches, root)
		} else if info, err := os.Stat(root.ProjectRoot); other == nil && err == nil && os.SameFile(info, topInfo) {
			other = &root
		}
	}
	if len(matches) == 1 {
		return matches[0], true, nil
	}
	// An entry that names this folder by another path would leave it
	// unlisted, and the preview would replace the settings of the entry.
	if other != nil {
		return board.TeamRepository{}, false, exitcode.UsageError("team.roots entry %q names this repository as %s; change its project_root to %s", other.Name, board.Clean(other.ProjectRoot), board.Clean(top))
	}
	if len(matches) > 1 {
		names := make([]string, len(matches))
		for i, match := range matches {
			names[i] = match.Name
		}
		return board.TeamRepository{}, false, exitcode.UsageError("multiple repositories match this folder (%s); select one with --repo <name>", strings.Join(names, ", "))
	}
	// A worktree that no entry names is approved by its path in the preview,
	// so the path must be the worktree top folder, as for team roots add.
	if filepath.Clean(top) != canonical {
		return board.TeamRepository{}, false, exitcode.UsageError("repository path is inside Git worktree %q; pass that worktree root", top)
	}
	return board.TeamRepository{Name: board.TeamNameText(filepath.Base(top)), ProjectRoot: top, Harness: launch.ClaudeProvider}, false, nil
}

// teamNewHubLaunchers returns the launcher preference of the hub folder, for
// a repository that no team.roots entry names. The hub folder holds the .amqrc
// that selects the queue, and amq launch reads the same
// .amq/launch.local.json there. No hub folder or no file gives no launchers.
func teamNewHubLaunchers(cwd string) ([]string, error) {
	hub, err := route.Walker{}.FindAmqrc(cwd)
	if errors.Is(err, route.ErrAmqrcNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	path := filepath.Join(hub.Dir, ".amq", "launch.local.json")
	data, err := fsq.ReadRegularNoFollowBounded(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hub launcher file %s: %w", path, err)
	}
	config, err := launch.ParseLocalConfig(path, data)
	if err != nil {
		return nil, fmt.Errorf("hub launcher file %s: %w; pass --launcher or fix the file", path, err)
	}
	return config.LauncherPreference, nil
}

// teamNewLeadModel is the lead model of a run without --lead and saved
// defaults when the team.roots entry does not list its own lead model: the
// first model of the entry in sorted alias order. A path that no entry names
// runs the lead model of its harness.
func teamNewLeadModel(repository board.TeamRepository, unlisted bool) string {
	aliases := slices.Sorted(maps.Keys(repository.Models))
	if unlisted || len(aliases) == 0 {
		return repository.LeadModel()
	}
	return repository.Models[aliases[0]]
}

// teamNewUnlistedCatalog gives an unlisted repository the models and the
// launcher of the request, as a team.roots entry lists them. The harness of
// the lead is the primary harness. A model ID can hold ":" or "/", which an
// alias cannot, so each seat model gets the alias m1, m2 and so on.
func teamNewUnlistedCatalog(repository board.TeamRepository, request board.TeamCreateRequest) board.TeamRepository {
	repository.Name, repository.Harness = request.Repository, request.Seats[0].Harness
	repository.Models, repository.HarnessModels = map[string]string{}, map[string]map[string]string{}
	// The chosen launcher comes first, then the other launchers of the hub
	// preference, then commands.
	preference := []string{request.Launcher}
	for _, launcher := range repository.LauncherPreference {
		if launcher != launch.LauncherCommands && !slices.Contains(preference, launcher) {
			preference = append(preference, launcher)
		}
	}
	if !slices.Contains(preference, launch.LauncherCommands) {
		preference = append(preference, launch.LauncherCommands)
	}
	repository.LauncherPreference = preference
	for i, seat := range request.Seats {
		catalog := repository.Models
		if seat.Harness != repository.Harness {
			if catalog = repository.HarnessModels[seat.Harness]; catalog == nil {
				catalog = map[string]string{}
				repository.HarnessModels[seat.Harness] = catalog
			}
		}
		catalog[fmt.Sprintf("m%d", i+1)] = seat.Model
	}
	return repository
}

func teamNewRequest(options teamNewOptions, defaults teamDefaults, haveDefaults bool, repository board.TeamRepository) (board.TeamCreateRequest, error) {
	if options.coders < -1 {
		return board.TeamCreateRequest{}, exitcode.UsageError("--coders cannot be negative")
	}
	explicitCoders := len(options.coderValues) != 0 || options.explicit["coders"] &&
		(options.coders == 0 || options.harness != "" && options.coderModel != "")
	if options.request && options.agentNotice != "" && !haveDefaults && (options.lead == "" || !explicitCoders) {
		return board.TeamCreateRequest{}, exitcode.UsageError("ask the owner for the lead and each coder's harness and model. If the owner says to remember the choice, save it with amq team defaults")
	}
	// Flags come first, then saved defaults. Without both, the lead runs the
	// lead model of the repository, with one coder: the first default coder
	// of a team.roots entry, else a coder like the lead.
	lead := options.lead
	if lead == "" && haveDefaults {
		lead = defaults.Seats[0].Harness + ":" + defaults.Seats[0].Model
	}
	if model := cmp.Or(options.leadModel, teamNewLeadModel(repository, options.unlisted)); lead == "" && model != "" {
		lead = repository.Harness + ":" + model
	}
	if lead == "" {
		return board.TeamCreateRequest{}, exitcode.UsageError("repository %s has no lead model; pass --lead", repository.Name)
	}
	leadHarness, leadModel, err := parseTeamHarnessModel(lead, launch.ClaudeProvider)
	if err != nil {
		return board.TeamCreateRequest{}, exitcode.UsageError("invalid --lead: %v", err)
	}
	seats := []board.TeamCreateSeat{{Type: "lead", Harness: leadHarness, Model: leadModel}}
	coder := board.TeamCreateSeat{Type: "coder", Harness: leadHarness, Model: leadModel}
	if len(repository.DefaultCoders) != 0 {
		if model := repository.Models[repository.DefaultCoders[0]]; model != "" {
			coder.Harness, coder.Model = repository.Harness, model
		}
	}
	coderSeats := []board.TeamCreateSeat{coder}
	var consultantSeats []board.TeamCreateSeat
	if haveDefaults {
		coderSeats = nil
		for _, seat := range defaults.Seats[1:] {
			switch seat.Type {
			case "coder":
				coderSeats = append(coderSeats, seat)
			case "consultant":
				consultantSeats = append(consultantSeats, seat)
			default:
				return board.TeamCreateRequest{}, exitcode.UsageError("invalid saved follower type %q", seat.Type)
			}
		}
	}
	if options.explicit["consultant"] {
		if len(options.consultants) == 1 && options.consultants[0] == "none" {
			consultantSeats = nil
		} else {
			if slices.Contains(options.consultants, "none") {
				return board.TeamCreateRequest{}, exitcode.UsageError("invalid --consultant: none cannot be combined with another consultant")
			}
			var err error
			consultantSeats, err = parseTeamSeats("consultant", options.consultants)
			if err != nil {
				return board.TeamCreateRequest{}, exitcode.UsageError("invalid --consultant: %v", err)
			}
		}
	}
	// Each --coder gives one coder, in flag order, in place of the saved ones.
	if len(options.coderValues) != 0 {
		for _, name := range []string{"coders", "harness", "coder-model"} {
			if options.explicit[name] {
				return board.TeamCreateRequest{}, exitcode.UsageError("--coder cannot be combined with --%s", name)
			}
		}
		var err error
		if coderSeats, err = parseTeamSeats("coder", options.coderValues); err != nil {
			return board.TeamCreateRequest{}, exitcode.UsageError("invalid --coder: %v", err)
		}
	}
	// --coders N repeats one saved coder, so mixed saved coders change only
	// to 0 coders, or with --harness and --coder-model.
	if options.coders >= 0 && options.coders != len(coderSeats) {
		template := coder
		if len(coderSeats) > 0 {
			template = coderSeats[0]
			mixed := slices.ContainsFunc(coderSeats[1:], func(seat board.TeamCreateSeat) bool { return seat != template })
			if mixed && options.coders > 0 && (options.harness == "" || options.coderModel == "") {
				return board.TeamCreateRequest{}, exitcode.UsageError("mixed coder defaults; pass --harness and --coder-model, one --coder harness:model per coder, or save new defaults with amq team defaults")
			}
		}
		coderSeats = make([]board.TeamCreateSeat, options.coders)
		for i := range coderSeats {
			coderSeats[i] = template
		}
	}
	if len(coderSeats) == 0 && (options.harness != "" || options.coderModel != "") {
		return board.TeamCreateRequest{}, exitcode.UsageError("--harness and --coder-model require at least one coder seat; pass --coders greater than 0")
	}
	for i := range coderSeats {
		if options.harness != "" {
			if seat := coderSeats[i]; options.coderModel == "" && seat.Harness != options.harness && options.unlisted {
				return board.TeamCreateRequest{}, exitcode.UsageError("--harness %s needs --coder-model: the coder model %s is for %s", options.harness, seat.Model, seat.Harness)
			}
			coderSeats[i].Harness = options.harness
		}
		if options.coderModel != "" {
			coderSeats[i].Model = options.coderModel
		}
	}
	seats = append(seats, consultantSeats...)
	seats = append(seats, coderSeats...)
	launcher := options.launcher
	if launcher == "" {
		launcher = defaults.Launcher
	}
	if launcher == "" && !haveDefaults {
		for _, candidate := range repository.LauncherPreference {
			if candidate != "commands" {
				launcher = candidate
				break
			}
		}
		if launcher == "" {
			if options.unlisted {
				return board.TeamCreateRequest{}, exitcode.UsageError("repository %s has no managed launcher: run team new in the hub folder, where amq setup --launcher-preference saved one, or pass --launcher", repository.Name)
			}
			return board.TeamCreateRequest{}, exitcode.UsageError("repository %s has no managed launcher; pass --launcher", repository.Name)
		}
	}
	mission := options.mission
	if mission == "" {
		mission = teamNewDefaultMission
	}
	name := options.name
	if name == "" {
		// An unlisted repository whose folder name has no letter or digit
		// has no name; the error names the folder.
		var err error
		name, err = board.NormalizeTeamName(cmp.Or(repository.Name, filepath.Base(repository.ProjectRoot)))
		if err != nil {
			return board.TeamCreateRequest{}, exitcode.UsageError("%v; pass --name", err)
		}
	} else if err := board.ValidateTeamName(name); err != nil {
		return board.TeamCreateRequest{}, exitcode.UsageError("%v; pass --name", err)
	}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: name, Repository: cmp.Or(repository.Name, name), Mission: mission, Seats: seats, Launcher: launcher}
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
	prepare teamNewDetailedPrepareFunc) (teamNewPreview, error) {
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		return teamNewPreview{}, err
	}
	plan, pinned, err := teamCreateAdmissionPlan(ctx, store, env, state, cfg, request, repository, false,
		func(ctx context.Context, env board.Env, selection boardSelection) (board.Store, board.Env, error) {
			return resolveBoardSelectionGuardedWithHost(ctx, env, selection, false, boardHostIDReadOnly)
		})
	if err != nil {
		return teamNewPreview{}, err
	}
	plan, err = teamSetupPreflight(ctx, pinned, plan)
	if err != nil {
		return teamNewPreview{}, err
	}
	prepareRequest, err := teamPrepareRequest(plan, store, pinned)
	if err != nil {
		return teamNewPreview{}, err
	}
	preview, err := prepareTeamNewPreview(ctx, plan, repository, actionID, prepareRequest, prepare)
	preview.Request, preview.repository = request, &repository
	return preview, err
}

func prepareTeamNewPreview(ctx context.Context, plan teamCreatePlan, repository board.TeamRepository, actionID string,
	prepareRequest launchapi.PrepareRequestV1, prepare teamNewDetailedPrepareFunc) (teamNewPreview, error) {
	prepared, detailed, err := prepare(ctx, prepareRequest)
	if err != nil {
		return teamNewPreview{}, err
	}
	if prepared.ResultVersion != launchapi.ResultVersionV1 || prepared.SubjectSchema != launchapi.SubjectSchemaV2 {
		return teamNewPreview{}, errors.New("launch preview does not match the team plan")
	}
	if prepared.Outcome == launchapi.PrepareOutcomeUnsupported {
		return teamNewPreview{}, exitcode.ActionRequiredError("launch preparation refused: %s", prepareRefusalReason(prepared))
	}
	if prepared.Outcome != launchapi.PrepareOutcomeReady && prepared.Outcome != launchapi.PrepareOutcomeActionRequired ||
		prepared.Preview.Target != prepareRequest.Target || prepared.Preview.Backend != plan.Launcher ||
		len(prepared.PlanDigest) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(prepared.PlanDigest, "sha256:") ||
		len(prepared.Preview.Participants) != len(plan.Fleet.Agents) {
		return teamNewPreview{}, errors.New("launch preview does not match the team plan")
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(prepared.PlanDigest, "sha256:")); err != nil {
		return teamNewPreview{}, errors.New("launch preview has an invalid plan digest")
	}
	expected, seats, err := teamNewTrustFacts(plan, plan.Request, prepared, detailed)
	if err != nil {
		return teamNewPreview{}, err
	}
	trustToken, err := teamNewTrustToken(expected)
	if err != nil {
		return teamNewPreview{}, err
	}
	preview := teamNewPreview{ActionID: actionID, Request: plan.Request, ProjectRoot: repository.ProjectRoot,
		Launcher: plan.Launcher, PlanDigest: prepared.PlanDigest, TrustToken: trustToken, Outcome: prepared.Outcome, Reason: prepared.Reason,
		Replaces: teamReplacesLine(plan.ReplacesTeam),
		Plan:     plan, Prepared: prepared, Expected: expected, Seats: seats, prepareDetailed: prepare,
		trustConfirmation: slices.ContainsFunc(prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
			return action.Kind == launchapi.RequiredActionTrustConfirmation
		})}
	return preview, nil
}

func prepareRefusalReason(prepared launchapi.PrepareResultV1) string {
	if prepared.Evidence == "" {
		return prepared.Reason
	}
	return prepared.Reason + ": " + prepared.Evidence
}

func teamReplacesLine(ended string) string {
	if ended == "" {
		return ""
	}
	return "Replaces the declaration of the ended team " + ended + " in this project."
}

func teamNewTrustFacts(plan teamCreatePlan, request board.TeamCreateRequest, prepared launchapi.PrepareResultV1,
	detailed launchapi.PrepareDetails) (teamNewExpectedTrust, []teamNewSeatPreview, error) {
	// The full identity, with the device, binds the token: a token from before
	// a reboot fails closed, and the owner previews again.
	repositoryID, err := fsq.StableTreeIdentity(plan.Repository.ProjectRoot)
	if err != nil {
		return teamNewExpectedTrust{}, nil, errors.New("the repository folder identity is unavailable")
	}
	expected := teamNewExpectedTrust{PlanDigest: prepared.PlanDigest, Launcher: plan.Launcher,
		TrustQuestionVersion: 1, TrustSession: plan.Request.Name, TrustProjectRoot: plan.Repository.ProjectRoot, RepositoryID: repositoryID,
		TrustActions: []teamNewTrustAction{}, Seats: []teamNewSeatTrust{}, ReplacesTeam: plan.ReplacesTeam, Coordinator: plan.Coordinator}
	for _, action := range prepared.RequiredActions {
		allowed := make([]string, 0, len(action.AllowedDecisions))
		for _, decision := range action.AllowedDecisions {
			allowed = append(allowed, string(decision))
		}
		expected.TrustActions = append(expected.TrustActions, teamNewTrustAction{Kind: string(action.Kind), AllowedDecisions: allowed})
	}
	expected.TrustRequired = slices.ContainsFunc(prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
		return action.Kind == launchapi.RequiredActionTrustConfirmation
	})
	seats := []teamNewSeatPreview{}
	if len(detailed.Participants) != len(prepared.Preview.Participants) {
		return expected, nil, errors.New("launch preview trust facts do not match the team plan")
	}
	allocations, err := allocateTeamCreateSeats(request)
	if err != nil || len(allocations) != len(plan.Fleet.Agents) {
		return expected, nil, errors.New("launch preview allocation does not match the team plan")
	}
	for i, participant := range prepared.Preview.Participants {
		agent := plan.Fleet.Agents[i]
		detail := detailed.Participants[i]
		allocation := allocations[i]
		if participant.Handle != agent.Handle || detail.Handle != agent.Handle || allocation.Handle != agent.Handle {
			return expected, nil, errors.New("launch preview participant does not match the team plan")
		}
		if participant.PlannedOutcome == launchapi.PrepareOutcomeUnsupported {
			return expected, nil, exitcode.ActionRequiredError("launch preparation refused: %s (%s) is not supported by the installed harness", participant.Handle, participant.Provider)
		}
		if participant.Command == nil || len(participant.Command.Argv) == 0 || detail.Executable == nil || len(detail.Executable.Identity) == 0 {
			return expected, nil, errors.New("launch preview participant does not match the team plan")
		}
		executable := detail.Executable.Consulted
		if executable == "" {
			executable = participant.Command.Argv[0]
		}
		wrapper, wrapperIdentity := "", ""
		if agent.Wrapper != nil {
			if detail.Wrapper == nil || len(detail.Wrapper.Identity) == 0 {
				return expected, nil, errors.New("launch preview wrapper identity is unavailable")
			}
			wrapper = strings.Join(append([]string{agent.Wrapper.Executable}, agent.Wrapper.Args...), " ")
			wrapperIdentity = string(detail.Wrapper.Identity)
		} else if detail.Wrapper != nil {
			return expected, nil, errors.New("launch preview wrapper does not match the team plan")
		}
		keys := make([]string, 0, len(participant.Command.EnvOverlay))
		for key := range participant.Command.EnvOverlay {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		seat := teamNewSeatPreview{Type: allocation.Seat.Type, Handle: agent.Handle, Harness: allocation.Seat.Harness,
			Provider: board.HarnessLabel(allocation.Seat.Harness), Model: allocation.Seat.Model, Executable: executable, Argv: slices.Clone(participant.Command.Argv),
			Cwd: participant.Command.Cwd, EnvOverlayKeys: keys, ExecutableIdentity: string(detail.Executable.Identity),
			Wrapper: wrapper, WrapperIdentity: wrapperIdentity, ApprovalReviewer: detail.ApprovalReviewer,
			TerminalOnlyReason: detail.TerminalOnlyReason, BypassArgs: slices.Clone(detail.BypassArgs)}
		if seat.ApprovalReviewer != "" || len(seat.BypassArgs) != 0 {
			expected.TrustRequired = true
			expected.TrustQuestionVersion = 2
		}
		if participant.Worktree != nil {
			seat.Worktree = participant.Worktree.Path
		}
		seats = append(seats, seat)
		expected.Seats = append(expected.Seats, teamNewSeatTrust{Handle: agent.Handle, ExecutableIdentity: seat.ExecutableIdentity,
			Wrapper: wrapper, WrapperIdentity: wrapperIdentity, ApprovalReviewer: detail.ApprovalReviewer,
			TerminalOnlyReason: detail.TerminalOnlyReason, BypassArgs: slices.Clone(detail.BypassArgs)})
	}
	return expected, seats, nil
}

func checkTeamNewTrust(expected teamNewExpectedTrust, plan teamCreatePlan, prepared launchapi.PrepareResultV1, detailed launchapi.PrepareDetails) error {
	fresh, _, err := teamNewTrustFacts(plan, plan.Request, prepared, detailed)
	if err != nil {
		return err
	}
	// The path half refuses another path to the same folder, such as a
	// symlink to it, which the folder ID cannot see.
	if expected.TrustProjectRoot != fresh.TrustProjectRoot || expected.RepositoryID != fresh.RepositoryID {
		return errTeamRepositoryFolderChanged
	}
	if expected.PlanDigest != fresh.PlanDigest {
		return errors.New("launch plan changed")
	}
	if expected.Launcher != fresh.Launcher {
		return errors.New("launch launcher changed")
	}
	if expected.TrustRequired != fresh.TrustRequired {
		return errors.New("launch trust requirement changed")
	}
	if expected.TrustQuestionVersion != fresh.TrustQuestionVersion || !reflect.DeepEqual(expected.TrustActions, fresh.TrustActions) {
		return errors.New("launch trust question changed")
	}
	if len(expected.Seats) != len(fresh.Seats) {
		return errors.New("launch seat count changed")
	}
	for i, before := range expected.Seats {
		after := fresh.Seats[i]
		if !reflect.DeepEqual(before.BypassArgs, after.BypassArgs) {
			return fmt.Errorf("launch bypass arguments changed for %s", before.Handle)
		}
		if before.Handle != after.Handle {
			return errors.New("launch seat order changed")
		}
		for _, fact := range []struct {
			name, before, after string
		}{
			{"executable identity", before.ExecutableIdentity, after.ExecutableIdentity},
			{"wrapper", before.Wrapper, after.Wrapper},
			{"wrapper identity", before.WrapperIdentity, after.WrapperIdentity},
			{"approvals reviewer", before.ApprovalReviewer, after.ApprovalReviewer},
			{"terminal-only reason", before.TerminalOnlyReason, after.TerminalOnlyReason},
		} {
			if fact.before != fact.after {
				return fmt.Errorf("launch %s changed for %s", fact.name, before.Handle)
			}
		}
	}
	return nil
}

func printTeamNewPreview(writer io.Writer, preview teamNewPreview) error {
	repository := preview.Request.Repository + " (" + board.Clean(preview.ProjectRoot) + ")"
	if preview.Unlisted {
		repository += ", not in team.roots; this preview approves the path"
	}
	if _, err := fmt.Fprintf(writer, "Action: %s\nTeam: %s\nRepository: %s\nMission: %s\nLauncher: %s\nOutcome: %s\nPlan digest: %s\n%s\n",
		preview.ActionID, preview.Request.Name, repository, preview.Request.Mission, preview.Launcher, preview.Outcome, preview.PlanDigest,
		board.CoordinatorLine(preview.Plan.Coordinator)); err != nil {
		return err
	}
	if preview.Replaces != "" {
		if _, err := fmt.Fprintln(writer, preview.Replaces); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(writer, cmp.Or(preview.agentNotice, "Trust token: "+preview.TrustToken)); err != nil {
		return err
	}
	if preview.trustConfirmation {
		if _, err := fmt.Fprintln(writer, "Trust: exact launch subject confirmation required"); err != nil {
			return err
		}
	}
	authority := preview.Prepared.Preview.Authority
	if len(authority) > 0 {
		if _, err := fmt.Fprintln(writer, "Authority:"); err != nil {
			return err
		}
		for _, line := range authority {
			if _, err := fmt.Fprintf(writer, "  %s\n", line); err != nil {
				return err
			}
		}
	}
	for _, seat := range preview.Seats {
		if _, err := fmt.Fprintf(writer, "Seat %s %s: %s %s\n  command: %s\n", seat.Type, seat.Handle, seat.Harness, seat.Model, board.Clean(strings.Join(seat.Argv, " "))); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(writer, "  executable identity: %s\n", seat.ExecutableIdentity); err != nil {
			return err
		}
		if seat.Wrapper != "" {
			if _, err := fmt.Fprintf(writer, "  wrapper: %s\n  wrapper identity: %s\n", board.Clean(seat.Wrapper), seat.WrapperIdentity); err != nil {
				return err
			}
		}
		if seat.ApprovalReviewer != "" {
			if _, err := fmt.Fprintf(writer, "  approvals reviewer: %s\n", seat.ApprovalReviewer); err != nil {
				return err
			}
		}
		if len(seat.BypassArgs) != 0 {
			if _, err := fmt.Fprintf(writer, "  runs commands without asking: %s\n", strings.Join(seat.BypassArgs, " ")); err != nil {
				return err
			}
		}
		if seat.TerminalOnlyReason != "" {
			if _, err := fmt.Fprintf(writer, "  terminal only: %s\n", seat.TerminalOnlyReason); err != nil {
				return err
			}
		}
		if seat.Cwd != "" {
			if _, err := fmt.Fprintf(writer, "  cwd: %s\n", board.Clean(seat.Cwd)); err != nil {
				return err
			}
		}
		if seat.Worktree != "" {
			if _, err := fmt.Fprintf(writer, "  worktree: %s\n", board.Clean(seat.Worktree)); err != nil {
				return err
			}
		}
		if len(seat.EnvOverlayKeys) != 0 {
			if _, err := fmt.Fprintf(writer, "  environment keys: %s\n", strings.Join(seat.EnvOverlayKeys, ",")); err != nil {
				return err
			}
		}
		if seat.Type == "consultant" {
			if _, err := fmt.Fprintf(writer, "  Consultant: the lead is instructed to request advice only; the consultant can still edit files in %s.\n", board.Clean(preview.ProjectRoot)); err != nil {
				return err
			}
		}
	}
	return nil
}

func runTeamNew(args []string, stdin io.Reader, stdout io.Writer) int {
	// An agent session may run a plain preview. Every other call from it gets
	// the owner refusal before any file access, and flag errors stay silent.
	ownerErr := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle)
	flags := flag.NewFlagSet("amq-board team new", flag.ContinueOnError)
	if ownerErr != nil {
		flags.SetOutput(io.Discard)
	}
	var options teamNewOptions
	flags.StringVar(&options.name, "name", "", "team name (default: normalized repository name; repeated dashes collapse, edge dashes are trimmed)")
	flags.StringVar(&options.repo, "repo", "", "configured repository name or Git path; the path can also be the one word without a flag")
	flags.StringVar(&options.lead, "lead", "", "lead as [harness:]full-model-id")
	flags.IntVar(&options.coders, "coders", -1, "number of coders")
	flags.StringVar(&options.harness, "harness", "", "coder harness")
	flags.StringVar(&options.coderModel, "coder-model", "", "full model ID for every coder")
	flags.Var(&options.coderValues, "coder", "coder as harness:full-model-id; repeat for each coder, in flag order")
	flags.Var(&options.consultants, "consultant", "consultant as harness:full-model-id; repeat or use none")
	flags.StringVar(&options.launcher, "launcher", "", "managed launcher from the repository preference")
	flags.StringVar(&options.mission, "mission", teamNewDefaultMission, "initial mission")
	flags.BoolVar(&options.dryRun, "dry-run", false, "print the preview without creating anything")
	flags.BoolVar(&options.plan, "plan", false, "print the preview as JSON")
	flags.BoolVar(&options.request, "request", false, "save this exact plan for owner approval in the board Inbox")
	flags.BoolVar(&options.yes, "yes", false, "create after matching the exact preview trust token")
	flags.StringVar(&options.trust, "trust", "", "exact trust token from the preview")
	flags.StringVar(&options.actionID, "action-id", "", "resume a saved team action")
	flags.StringVar(&options.withdraw, "withdraw", "", "withdraw your own open team request by action ID")
	flags.Var(&options.choices, "choice", "launch choice as ITEM=OPTION")
	positionals, parseErr := parseTeamRootsArgs(flags, args)
	// The repository path can be one word before or after the flags. It is
	// --repo by another name, so the agent notice names it too.
	if parseErr == nil && len(positionals) == 1 && options.repo == "" {
		parseErr, positionals = flags.Set("repo", positionals[0]), nil
	}
	plainPreview := parseErr == nil && len(positionals) == 0 && (options.dryRun || options.plan || options.request || options.withdraw != "") && !options.yes &&
		options.trust == "" && options.actionID == "" && len(options.choices) == 0 && options.mission != "-"
	if ownerErr != nil && !plainPreview {
		fmt.Fprintln(os.Stderr, "amq-board:", ownerErr)
		return exitcode.GetExitCode(ownerErr)
	}
	if parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if len(positionals) != 0 {
		fmt.Fprintln(os.Stderr, "amq-board: team new accepts one repository path, as a word or as --repo")
		return exitUsage
	}
	options.explicit = map[string]bool{}
	flags.Visit(func(flag *flag.Flag) { options.explicit[flag.Name] = true })
	if ownerErr != nil {
		notice, err := teamNewAgentNotice(flags)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitcode.GetExitCode(err)
		}
		options.agentNotice = notice
		if options.request {
			options.agentNotice = "Agent request: no trust token. The owner approves this exact plan in the board Inbox."
		}
	}
	if err := runTeamNewPreview(options, stdin, stdout, resolveTeamNewPreviewContext(ownerErr != nil)); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	return 0
}

// teamNewAgentNotice is the line that an agent preview prints in place of the
// trust token: the folder and the team new command for the owner, with the
// same flags without --dry-run and --plan, each as one --NAME=VALUE word.
func teamNewAgentNotice(flags *flag.FlagSet) (string, error) {
	folder, err := os.Getwd()
	if err != nil {
		return "", err
	}
	err = checkTeamNewOwnerText("the current folder", folder)
	words := []string{"amq", "team", "new"}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "dry-run" || f.Name == "plan" {
			return
		}
		values := []string{f.Value.String()}
		if list, ok := f.Value.(*teamNewChoiceList); ok {
			values = *list
		}
		for _, value := range values {
			if err == nil {
				err = checkTeamNewOwnerText("--"+f.Name, value)
			}
			words = append(words, "--"+f.Name+"="+value)
		}
	})
	return "Agent preview: no trust token. To create this team, the owner runs in " + quoteTeamNewFolder(folder) + ": " + board.Quote(words), err
}

// quoteTeamNewFolder always quotes the folder of an owner command, so the
// colon after it is not read as part of the path.
func quoteTeamNewFolder(folder string) string {
	return "'" + strings.ReplaceAll(folder, "'", `'\''`) + "'"
}

// checkTeamNewOwnerText refuses agent text for the command that the owner
// pastes. board.Quote adds only quotes, and a pasted control character other
// than newline and tab (C0, DEL, C1) can clear the line and run another
// command, also inside a bracketed paste. A bidi control makes the shown
// command differ from the one that runs. Invalid UTF-8 can hide a raw C1
// byte.
func checkTeamNewOwnerText(what, value string) error {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, func(r rune) bool {
		return r != '\n' && r != '\t' && format.IsControl(r) || format.IsBidiControl(r)
	}) {
		return exitcode.UsageError("%s has a control character or invalid UTF-8, which the owner's command cannot carry", what)
	}
	return nil
}

func runTeamNewPreview(options teamNewOptions, stdin io.Reader, stdout io.Writer,
	resolve func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error)) error {
	return runTeamNewWithHooks(options, stdin, stdout, resolve, defaultTeamNewHooks())
}

// resolveTeamNewPreviewContext reads the board for the preview. For an agent
// session it skips the owner write check and marks every amq child as a
// managed session, so a child that would write refuses.
func resolveTeamNewPreviewContext(agent bool) func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error) {
	return func(ctx context.Context, cwd, amqExecutable string) (board.Store, board.Env, board.Snapshot, error) {
		runner := execRunner{amqExe: amqExecutable}
		if agent {
			runner.amqEnv = append(os.Environ(), sessionguard.ManagedSessionEnv+"=1")
		}
		store, env, err := resolveBoardSelectionGuardedWithHost(ctx, newEnv(cwd, runner), boardSelection{}, !agent, boardHostIDReadOnly)
		if err != nil {
			return board.Store{}, env, board.Snapshot{}, err
		}
		state, err := store.ReadContext(ctx)
		return store, env, state, err
	}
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
	if semver.Normalize(strings.TrimSpace(string(output))) != semver.Normalize(version) {
		return errors.New("installed amq and amq-board versions differ; reinstall the matching release")
	}
	return nil
}
