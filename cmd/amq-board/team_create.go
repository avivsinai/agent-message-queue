package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailboxsetup"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const (
	teamSessionCreating = "session-create"
	teamSessionCreated  = "session-created"
	teamSetupPreview    = "setup-preview"
	teamSetupApplied    = "setup-applied"
	teamSetupApplying   = "setup-apply"
	teamLaunchPrepared  = "launch-prepared"
	teamLaunchAborting  = "launch-aborting"
	teamLaunchApplying  = "launch-apply"
	teamApplied         = "applied"
	teamMissionSending  = "mission-sending"
	teamMissionSent     = "mission-sent"
	teamStarting        = board.TeamRequestStarting
	teamCompensating    = "compensating"
	teamComplete        = "complete"
	teamRefused         = "refused"

	// Existing declarations are bounded before parsing; no request field
	// controls their path or size.
	teamDeclarationMaxBytes = 1 << 20

	// Schema-2 creation stays gated: only amq team new supplies the expected
	// trust facts of its exact preview.
	teamCreateSchema2Writer = false
)

// teamCreatePlan is private owner state. It never travels in a browser
// response; only its original immutable request and typed choices are public.
type teamCreatePlan struct {
	Version               int                          `json:"version"`
	Request               board.TeamCreateRequest      `json:"request"`
	Repository            board.TeamRepository         `json:"repository"`
	Coordinator           board.TeamCoordinator        `json:"coordinator"`
	SessionRoot           string                       `json:"session_root"`
	SessionRootID         string                       `json:"session_root_id"`
	HubConfigSHA256       string                       `json:"hub_config_sha256"`
	Fleet                 internallaunch.ProjectConfig `json:"-"`
	FleetData             []byte                       `json:"fleet_data"`
	FleetPath             string                       `json:"fleet_path"`
	Launcher              string                       `json:"launcher"`
	Created               time.Time                    `json:"created"`
	SetupDigest           string                       `json:"setup_digest,omitempty"`
	DeclarationFiles      []teamDeclarationFileState   `json:"declaration_files,omitempty"`
	DeclarationDirCreated bool                         `json:"declaration_dir_created,omitempty"`
	SubjectDigest         string                       `json:"subject_digest,omitempty"`
	LaunchGeneration      string                       `json:"launch_generation,omitempty"`
	Choices               []board.TeamCreateChoice     `json:"choices,omitempty"`
	Decisions             []launchapi.DecisionV1       `json:"decisions,omitempty"`
	Mission               board.AnswerResult           `json:"mission,omitempty"`
	// ReplacesTeam names the ended team whose declaration setup replaces, as
	// its preview reports. The trust token binds it.
	ReplacesTeam string `json:"replaces_team,omitempty"`
	// RepositoryID is the physical identity of Repository.ProjectRoot when an
	// amq team new plan was made. A resume refuses when the folder is missing,
	// or was moved away and another folder is at its path. A folder that is
	// deleted and created again can keep the same identity. Schema-1 plans
	// saved by older releases, and schema-2 plans saved before this field,
	// have none and resume without the check.
	RepositoryID string `json:"repository_id,omitempty"`
	// TrustToken binds the exact trust subject shown by a team request. It is
	// private journal data and is compared again before creation.
	TrustToken    string `json:"trust_token,omitempty"`
	TrustRequired bool   `json:"trust_required,omitempty"`
}

var errTeamRepositoryFolderChanged = errors.New("the repository folder changed after the preview")

// repositoryFolderChanged reports whether the repository folder is missing or
// is another folder than the one the plan was made for. A plan without the
// identity has nothing to compare.
func (plan teamCreatePlan) repositoryFolderChanged() bool {
	if plan.RepositoryID == "" {
		return false
	}
	live, err := fsq.StableTreeIdentity(plan.Repository.ProjectRoot)
	return err != nil || !fsq.SamePersistedTreeIdentity(plan.RepositoryID, live)
}

func teamFolderChangedReason(actionID string) string {
	return fmt.Sprintf("%s; put the original folder back at its path, then resume with amq team new --action-id %s and confirm again", errTeamRepositoryFolderChanged, actionID)
}

type teamChoicePolicy uint8

const (
	teamChoicesNone teamChoicePolicy = iota
	teamChoicesOffered
	teamChoicesAbortOnly
)

var teamStateChoicePolicy = map[string]teamChoicePolicy{
	board.OwnerActionPending: teamChoicesNone,
	teamSessionCreating:      teamChoicesNone,
	teamSessionCreated:       teamChoicesNone,
	teamSetupPreview:         teamChoicesNone,
	teamSetupApplying:        teamChoicesNone,
	teamSetupApplied:         teamChoicesNone,
	teamLaunchPrepared:       teamChoicesOffered,
	teamLaunchAborting:       teamChoicesAbortOnly,
	teamLaunchApplying:       teamChoicesNone,
	teamApplied:              teamChoicesNone,
	teamMissionSending:       teamChoicesNone,
	teamMissionSent:          teamChoicesNone,
	teamStarting:             teamChoicesNone,
	teamCompensating:         teamChoicesNone,
	teamComplete:             teamChoicesNone,
	teamRefused:              teamChoicesNone,
}

type teamDeclarationFileState struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256,omitempty"`
	Existing bool   `json:"existing,omitempty"`
}

type teamCreateOperations struct {
	prepare            func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error)
	prepareDetailed    teamNewDetailedPrepareFunc
	expectedTrust      *teamNewExpectedTrust
	repository         *board.TeamRepository // of the exact preview; team.roots may not name it
	confirmedTrust     bool
	apply              func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error)
	exec               ownerCommandFunc
	startup            teamStartupProbe
	closeRunner        board.Runner
	afterSessionCreate func()
	beforeSetupApply   func()
	beforeMission      func()
	afterLaunchCommit  func()
	afterUndo          func()
}

// teamProjectRootRefusal is a reason, without a path, why the .amqrc of the
// selected project cannot hold the team.
type teamProjectRootRefusal string

func (e teamProjectRootRefusal) Error() string { return string(e) }

const (
	errTeamProjectRootConflict teamProjectRootRefusal = "the selected project .amqrc selects a different queue root; if this project no longer needs that queue, move the file to a backup with mv -i .amqrc .amqrc.bak in the project folder and run the same amq team new again, or choose another project root for this team"
	errTeamProjectRootMissing  teamProjectRootRefusal = "the selected project .amqrc names no queue root; choose another project root for this team, one that has no .amqrc"
)

type teamDeclarationConflict struct{ name string }

const teamOtherRootWay = "choose another project root for this team (for example a lead worktree) in board config team.roots"

func (e teamDeclarationConflict) Error() string {
	return "this repository root already declares team " + e.name + "; " + teamOtherRootWay
}

// refusal adds the ways that free the project for the new session root. To end
// the declared team does that only when its Team record names this project:
// without such a record the declaration stays, and a session of that name in
// this queue can belong to somebody else. So the end steps are named only when
// the project selects that session. The declared name starts a team only when
// no record and no session keep it.
func (e teamDeclarationConflict) refusal(base, project, sessionRoot string) error {
	record, err := team.ReadRecord(base, e.name)
	if err == nil && record.InProject(project) {
		return fmt.Errorf("%w, or end that team first: %s", e, team.EndSteps(base, e.name))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w; the Team record of %s cannot be read", e, e.name)
	}
	declared := filepath.Join(base, e.name)
	_, statErr := os.Lstat(declared)
	exists := !errors.Is(statErr, os.ErrNotExist)
	files, first, reuse := filepath.Join(project, ".amq", "launch.json"), "", !exists
	if selected, readErr := teamProjectAmqrc(project); !errors.Is(readErr, os.ErrNotExist) {
		if selected.Config.Root != sessionRoot {
			files += " and " + filepath.Join(project, ".amqrc")
		}
		if err != nil && exists && team.SameFolder(selected.QueueRoot(), declared) {
			first = "first end its session: " + team.EndSteps(base, e.name) + " and then "
		}
		// Setup accepts only the exact path.
		reuse = selected.Config.Root == declared
	}
	ways := "remove " + files + " if nothing else needs this declaration"
	reason := "but the Team record of that name belongs to another project"
	if err != nil {
		reason = "without a Team record"
		if reuse {
			ways = "run amq team new again with the name " + e.name + " and the same seats, or " + ways
		}
	}
	return fmt.Errorf("project %s already declares team %s %s. To continue, %s. Or %s%s", project, e.name, reason, teamOtherRootWay, first, ways)
}

// teamProjectAmqrc reads the .amqrc in the project folder itself. A file that
// cannot be read or parsed selects no root.
func teamProjectAmqrc(project string) (route.AmqrcFile, error) {
	file := route.AmqrcFile{Dir: project, Path: filepath.Join(project, ".amqrc")}
	raw, err := os.ReadFile(file.Path)
	if err == nil {
		err = json.Unmarshal(raw, &file.Config)
	}
	if err != nil {
		file.Config = route.Amqrc{}
	}
	return file, err
}

func teamFleet(request board.TeamCreateRequest, repository board.TeamRepository) (internallaunch.ProjectConfig, []byte, error) {
	return teamFleetForm(request, repository, true, true)
}

func teamFleetForm(request board.TeamCreateRequest, repository board.TeamRepository, recoverExited, saveRoles bool) (internallaunch.ProjectConfig, []byte, error) {
	if request.SchemaVersion == 2 {
		return teamFleetSchema2Recovery(request, repository, recoverExited, saveRoles)
	}
	return teamFleetEncoding(request, repository, recoverExited, saveRoles)
}

func teamFleetWithoutLaunchRoles(request board.TeamCreateRequest, repository board.TeamRepository, recoverExited bool) (internallaunch.ProjectConfig, []byte, error) {
	return teamFleetForm(request, repository, recoverExited, false)
}

// legacyTeamFleet reconstructs byte-identical declarations without recovery or saved seat roles.
func legacyTeamFleet(request board.TeamCreateRequest, repository board.TeamRepository) (internallaunch.ProjectConfig, []byte, error) {
	return teamFleetWithoutLaunchRoles(request, repository, false)
}

func teamFleetEncoding(request board.TeamCreateRequest, repository board.TeamRepository, recoverExited, saveRoles bool) (internallaunch.ProjectConfig, []byte, error) {
	leadModel := repository.LeadModel()
	if leadModel == "" {
		return internallaunch.ProjectConfig{}, nil, errors.New("a lead model is required by the repository configuration")
	}
	named := true
	fleet := internallaunch.ProjectConfig{Schema: internallaunch.ProjectConfigSchema, DefaultSession: request.Name, Named: &named, RecoverExitedSeats: recoverExited,
		Layout: internallaunch.LayoutIntent{Type: internallaunch.LayoutMain}, Agents: []internallaunch.ProjectAgentConfig{{
			Handle: request.Name + "-lead", LaunchRole: "lead", Command: []string{repository.Harness, "--model", leadModel}, Named: &named, ResumePolicy: internallaunch.ResumeFresh,
		}}}
	if !saveRoles {
		fleet.Agents[0].LaunchRole = ""
	}
	for i, coder := range request.Coders {
		model, ok := repository.Models[coder.Model]
		if !ok || model == "" {
			return internallaunch.ProjectConfig{}, nil, errors.New("coder model is not configured for this repository")
		}
		launchRole := "coder"
		if !saveRoles {
			launchRole = ""
		}
		fleet.Agents = append(fleet.Agents, internallaunch.ProjectAgentConfig{
			Handle: fmt.Sprintf("%s-%d", request.Name, i+1), LaunchRole: launchRole, Command: []string{repository.Harness, "--model", model}, Named: &named, ResumePolicy: internallaunch.ResumeFresh,
			Worktree: &internallaunch.WorktreeDeclaration{Path: filepath.ToSlash(filepath.Join(".worktrees", request.Name+"-coder-"+strconv.Itoa(i+1))), Base: repository.Base},
		})
	}
	encoded, err := json.MarshalIndent(fleet, "", "  ")
	if err != nil {
		return fleet, nil, err
	}
	fleet, err = internallaunch.ParseProjectConfig(filepath.Join(repository.ProjectRoot, ".amq", "launch.json"), encoded)
	if err != nil {
		return internallaunch.ProjectConfig{}, nil, errors.New("the resolved harness or worktree declaration is invalid")
	}
	return fleet, append(encoded, '\n'), nil
}

// teamDeclarationCheck reports whether an accepted same-name declaration
// needs its released recovery and no-role encoding preserved.
func teamDeclarationCheck(root string, request board.TeamCreateRequest, fleet internallaunch.ProjectConfig) (bool, bool, bool, error) {
	path := filepath.Join(root, ".amq", "launch.json")
	raw, err := fsq.ReadRegularNoFollowBounded(path, teamDeclarationMaxBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, errors.New("existing team declaration could not be read")
	}
	declaration, err := internallaunch.ParseProjectConfig(path, raw)
	if err != nil {
		return false, false, false, errors.New("existing team declaration could not be validated")
	}
	if declaration.DefaultSession != request.Name {
		return false, false, false, teamDeclarationConflict{name: declaration.DefaultSession}
	}
	recoverExited := declaration.RecoverExitedSeats
	noRoles := true
	for _, agent := range declaration.Agents {
		// Consultant identity is derived from the consultant declaration, not
		// from a saved launch_role field.
		noRoles = noRoles && (agent.LaunchRole == "" || agent.LaunchRole == "consultant")
	}
	declaration.RecoverExitedSeats = fleet.RecoverExitedSeats
	clearLaunchRoles := func(config *internallaunch.ProjectConfig) {
		config.Agents = slices.Clone(config.Agents)
		for i := range config.Agents {
			config.Agents[i].LaunchRole = ""
		}
	}
	clearLaunchRoles(&declaration)
	clearLaunchRoles(&fleet)
	if !reflect.DeepEqual(declaration, fleet) {
		return false, false, false, errors.New("the existing same-name declaration differs from the requested team")
	}
	return recoverExited, noRoles, true, nil
}

func teamFleetSchema2Recovery(request board.TeamCreateRequest, repository board.TeamRepository, recoverExited, saveRoles bool) (internallaunch.ProjectConfig, []byte, error) {
	allocations, err := allocateTeamCreateSeats(request)
	if err != nil {
		return internallaunch.ProjectConfig{}, nil, err
	}
	named := true
	fleet := internallaunch.ProjectConfig{Schema: internallaunch.ProjectConfigSchema, DefaultSession: request.Name, Named: &named, RecoverExitedSeats: recoverExited,
		Layout: internallaunch.LayoutIntent{Type: internallaunch.LayoutMain}, Agents: make([]internallaunch.ProjectAgentConfig, 0, len(request.Seats))}
	for _, allocation := range allocations {
		seat := allocation.Seat
		catalog := repository.HarnessModels[seat.Harness]
		if seat.Harness == repository.Harness {
			catalog = repository.Models
		}
		configured := false
		for _, model := range catalog {
			configured = configured || model == seat.Model
		}
		if !configured {
			return internallaunch.ProjectConfig{}, nil, fmt.Errorf("%s model is not configured for harness %s", seat.Type, seat.Harness)
		}
		if seat.Type == "consultant" {
			fleet.Consultants = append(fleet.Consultants, internallaunch.ProjectConsultantConfig{N: allocation.ConsultantN, Program: seat.Harness, Model: seat.Model})
			continue
		}
		agent := internallaunch.ProjectAgentConfig{Handle: allocation.Handle, Command: []string{seat.Harness, "--model", seat.Model}, Named: &named, ResumePolicy: internallaunch.ResumeFresh}
		if saveRoles {
			agent.LaunchRole = seat.Type
		}
		if allocation.WorktreePath != "" {
			agent.Worktree = &internallaunch.WorktreeDeclaration{Path: allocation.WorktreePath, Base: repository.Base}
		}
		fleet.Agents = append(fleet.Agents, agent)
	}
	encoded, err := json.MarshalIndent(fleet, "", "  ")
	if err != nil {
		return fleet, nil, err
	}
	fleet, err = internallaunch.ParseProjectConfig(filepath.Join(repository.ProjectRoot, ".amq", "launch.json"), encoded)
	if err != nil {
		return internallaunch.ProjectConfig{}, nil, errors.New("the resolved harness or worktree declaration is invalid")
	}
	return fleet, append(encoded, '\n'), nil
}

func teamActionRepository(request board.TeamCreateRequest, repository board.TeamRepository) board.TeamRepository {
	if request.SchemaVersion == 2 {
		return teamSchema2ActionRepository(request, repository)
	}
	resolved := repository
	resolved.DefaultCoders = nil
	resolved.HarnessModels = nil
	resolved.Models = map[string]string{}
	leadModel := repository.LeadModel()
	aliases := make([]string, 0, len(repository.Models))
	for alias := range repository.Models {
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)
	for _, alias := range aliases {
		if repository.Models[alias] == leadModel {
			resolved.Models[alias] = repository.Models[alias]
			break
		}
	}
	for _, coder := range request.Coders {
		if model, ok := repository.Models[coder.Model]; ok {
			resolved.Models[coder.Model] = model
		}
	}
	return resolved
}

func teamSchema2ActionRepository(request board.TeamCreateRequest, repository board.TeamRepository) board.TeamRepository {
	resolved := repository
	resolved.DefaultCoders = nil
	resolved.Models = map[string]string{}
	resolved.HarnessModels = map[string]map[string]string{}
	resolved.LauncherPreference = []string{request.Launcher}
	for _, launcher := range repository.LauncherPreference {
		if launcher != request.Launcher {
			resolved.LauncherPreference = append(resolved.LauncherPreference, launcher)
		}
	}
	for _, seat := range request.Seats {
		source := repository.HarnessModels[seat.Harness]
		destination := resolved.Models
		if seat.Harness == repository.Harness {
			source = repository.Models
		} else if destination = resolved.HarnessModels[seat.Harness]; destination == nil {
			destination = map[string]string{}
			resolved.HarnessModels[seat.Harness] = destination
		}
		aliases := make([]string, 0, len(source))
		for alias := range source {
			aliases = append(aliases, alias)
		}
		slices.Sort(aliases)
		for _, alias := range aliases {
			if source[alias] == seat.Model {
				destination[alias] = seat.Model
				break
			}
		}
	}
	return resolved
}

func makeTeamCreatePlan(request board.TeamCreateRequest, repository board.TeamRepository, store board.Store, now time.Time) (teamCreatePlan, error) {
	validate := board.ValidateTeamRepository
	if request.SchemaVersion == 2 {
		if !slices.Contains(repository.LauncherPreference, request.Launcher) {
			return teamCreatePlan{}, errors.New("launcher is not in repository launcher_preference")
		}
		validate = board.ValidateSchema2TeamRepository
	}
	repository, err := validate(repository)
	if err != nil {
		return teamCreatePlan{}, err
	}
	repository = teamActionRepository(request, repository)
	fleet, data, err := teamFleet(request, repository)
	if err != nil {
		return teamCreatePlan{}, err
	}
	if len(repository.LauncherPreference) == 0 {
		return teamCreatePlan{}, errors.New("repository configuration has no launcher_preference")
	}
	hasManagedLauncher := false
	for _, launcher := range repository.LauncherPreference {
		if launcher != internallaunch.LauncherCommands {
			hasManagedLauncher = true
		}
	}
	if !hasManagedLauncher {
		return teamCreatePlan{}, errors.New("repository configuration requires a managed launcher, not commands")
	}
	if err := teamNameFree(store.BaseRoot, request.Name); err != nil {
		return teamCreatePlan{}, err
	}
	recoverExited, noRoles, found, err := teamDeclarationCheck(repository.ProjectRoot, request, fleet)
	sessionRoot := filepath.Join(store.BaseRoot, request.Name)
	var conflict teamDeclarationConflict
	if errors.As(err, &conflict) {
		if ended, endedErr := team.EndedInProject(store.BaseRoot, conflict.name, repository.ProjectRoot); endedErr == nil && ended {
			err = nil
		} else {
			err = conflict.refusal(store.BaseRoot, repository.ProjectRoot, sessionRoot)
		}
	}
	if err != nil {
		return teamCreatePlan{}, err
	}
	if found {
		if fleet, data, err = teamFleetForm(request, repository, recoverExited, !noRoles); err != nil {
			return teamCreatePlan{}, err
		}
	}
	rootID, err := fsq.SnapshotDeliveryRoot(store.BaseRoot)
	if err != nil {
		return teamCreatePlan{}, errors.New("team base root is unavailable")
	}
	root, err := fsq.OpenDeliveryRoot(store.BaseRoot, rootID)
	if err != nil {
		return teamCreatePlan{}, errors.New("team base root is unavailable")
	}
	defer func() { _ = root.Close() }()
	configBytes, err := root.ReadRegularNoFollow("meta/config.json")
	if err != nil {
		return teamCreatePlan{}, errors.New("team base roster is unavailable")
	}
	sum := sha256.Sum256(configBytes)
	request.Mission = ""
	plan := teamCreatePlan{Version: request.SchemaVersion, Request: request, Repository: repository, SessionRoot: sessionRoot,
		HubConfigSHA256: hex.EncodeToString(sum[:]), Fleet: fleet, FleetData: data,
		FleetPath: filepath.Join(sessionRoot, "extensions", "teams", "fleet.json"), Created: now.UTC().Truncate(time.Second)}
	// Schema 1 is the format of plans saved by older releases; it stays the
	// released one.
	if request.SchemaVersion == 2 {
		if plan.RepositoryID, err = fsq.StableTreeIdentity(repository.ProjectRoot); err != nil {
			return teamCreatePlan{}, errors.New("the repository folder identity is unavailable")
		}
	}
	return plan, nil
}

// teamNameFree refuses the name of any Team record. The name of an ended team
// stays reserved, and no command frees it.
func teamNameFree(base, name string) error {
	present, err := team.RecordEntryExists(base, name)
	if err != nil {
		return errors.New("the Team-record hub is unavailable")
	}
	if !present {
		return nil
	}
	if record, err := team.ReadRecord(base, name); err == nil && record.State == "closed" {
		return team.EndedError(name)
	}
	return errors.New("team name is already used by a Team record")
}

func decodeTeamCreatePlan(raw json.RawMessage, request board.TeamCreateRequest, store board.Store) (teamCreatePlan, error) {
	var plan teamCreatePlan
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) == 0 || decoder.Decode(&plan) != nil || decoder.Decode(new(any)) != io.EOF {
		return plan, errors.New("invalid team progress record")
	}
	expected := request
	expected.Mission = ""
	if plan.Version != request.SchemaVersion || !reflect.DeepEqual(plan.Request, expected) || plan.SessionRoot != filepath.Join(store.BaseRoot, request.Name) || plan.Repository.Name != request.Repository ||
		len(plan.HubConfigSHA256) != sha256.Size*2 || plan.FleetPath != filepath.Join(plan.SessionRoot, "extensions", "teams", "fleet.json") {
		return plan, errors.New("team progress record does not match its request")
	}
	validated, err := board.ValidateSavedTeamRepository(plan.Repository, request.SchemaVersion)
	if err != nil || !reflect.DeepEqual(validated, plan.Repository) {
		return plan, errors.New("team progress repository is invalid")
	}
	if plan.repositoryFolderChanged() {
		return plan, fmt.Errorf("the repository folder changed after this team action started: %s is missing or is another folder now; put the original folder back there, then resume again", board.Clean(plan.Repository.ProjectRoot))
	}
	fleet, data, err := teamFleet(request, plan.Repository)
	if err == nil && !bytes.Equal(data, plan.FleetData) {
		fleet, data, err = teamFleetWithoutLaunchRoles(request, plan.Repository, true)
		if err == nil && bytes.Equal(data, plan.FleetData) {
			log.Printf("team create: resumed declaration without launch roles")
		}
	}
	if err == nil && !bytes.Equal(data, plan.FleetData) {
		fleet, data, err = teamFleetForm(request, plan.Repository, false, true)
		if err == nil && bytes.Equal(data, plan.FleetData) {
			log.Printf("team create: resumed role declaration without recovery")
		}
	}
	if err == nil && !bytes.Equal(data, plan.FleetData) {
		fleet, data, err = legacyTeamFleet(request, plan.Repository)
		if err == nil && bytes.Equal(data, plan.FleetData) {
			log.Printf("team create: resumed omitted-false declaration")
		}
	}
	if err != nil || !bytes.Equal(data, plan.FleetData) {
		return plan, errors.New("team progress declaration is invalid")
	}
	plan.Fleet = fleet
	if err := validateTeamDeclarationFiles(plan); err != nil {
		return plan, err
	}
	return plan, nil
}

func teamRepository(roots []board.TeamRepository, name string) (board.TeamRepository, bool) {
	for _, repository := range roots {
		if repository.Name == name {
			return repository, true
		}
	}
	return board.TeamRepository{}, false
}

func teamCreateAdmissionPlan(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, cfg board.FileConfig,
	request board.TeamCreateRequest, repository board.TeamRepository, boardAction bool,
	resolve func(context.Context, board.Env, boardSelection) (board.Store, board.Env, error)) (teamCreatePlan, board.Env, error) {
	coordinator, _, err := board.PublishedCoordinator(state, cfg.Board, env.Now(), version, store.Freshness())
	if err != nil {
		return teamCreatePlan{}, env, err
	}
	plan, err := makeTeamCreatePlan(request, repository, store, env.Now())
	if err != nil {
		return teamCreatePlan{}, env, err
	}
	plan.Coordinator = coordinator
	pinned, err := teamBaseEnvironmentWithResolver(ctx, store, env, resolve)
	if err != nil {
		return teamCreatePlan{}, pinned, err
	}
	if err := team.CheckLaunchAllowed(store.BaseRoot, request.Name); err != nil {
		// An owner action sent to the board gets the refusal in words; the
		// terminal command keeps the launch check's own error.
		if boardAction {
			return teamCreatePlan{}, pinned, errors.New(declaredLaunchBrowserRefusal(request.Name))
		}
		return teamCreatePlan{}, pinned, err
	}
	exists, err := teamSessionExists(ctx, pinned, store.BaseRoot, request.Name)
	if err != nil {
		return teamCreatePlan{}, pinned, err
	}
	if exists {
		return teamCreatePlan{}, pinned, errors.New("team name is already used by a session")
	}
	return plan, pinned, nil
}

func teamBaseEnvironment(ctx context.Context, store board.Store, env board.Env) (board.Env, error) {
	return teamBaseEnvironmentWithResolver(ctx, store, env, resolveBoardSelection)
}

func teamBaseEnvironmentWithResolver(ctx context.Context, store board.Store, env board.Env,
	resolve func(context.Context, board.Env, boardSelection) (board.Store, board.Env, error)) (board.Env, error) {
	selected, pinned, err := resolve(ctx, env, boardSelection{root: store.BaseRoot, me: thread.HumanHandle})
	if err != nil {
		return pinned, errors.New("the authenticated owner base is unavailable")
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || !slices.Contains([]string{route.Root, route.BaseRoot}, store.BaseRoot) || route.Root != store.BaseRoot || route.BaseRoot != store.BaseRoot || route.BaseRootID != store.BaseRootID || route.Session != "" || route.Me != thread.HumanHandle {
		return pinned, errors.New("the authenticated owner base changed")
	}
	if selected.BaseRoot != store.BaseRoot || selected.BaseRootID != store.BaseRootID {
		return pinned, errors.New("the authenticated owner base identity changed")
	}
	return pinned, nil
}

func teamHubUnchanged(plan teamCreatePlan, store board.Store) bool {
	identity, err := fsq.SnapshotDeliveryRoot(store.BaseRoot)
	if err != nil {
		return false
	}
	root, err := fsq.OpenDeliveryRoot(store.BaseRoot, identity)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadRegularNoFollow("meta/config.json")
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == plan.HubConfigSHA256
}

func decodeTeamCommand(raw []byte, runErr error, target any) error {
	if runErr != nil {
		return errors.New("command did not complete")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("command returned an invalid result")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("command returned an invalid result")
	}
	return nil
}

func teamSessionExists(ctx context.Context, env board.Env, root, name string) (bool, error) {
	raw, runErr := env.Run.Run(ctx, root, []string{"amq", "session", "list", "--root", root, "--json"})
	if runErr != nil {
		return false, errors.New("the team session list could not be read")
	}
	// session list includes launch and roster evidence outside team discovery.
	// Only its named queue children are authority for an existing-name refusal.
	var report struct {
		Sessions []struct{ Name string }
		Skipped  []struct{ Name string }
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return false, errors.New("the team session list could not be validated")
	}
	for _, item := range append(report.Sessions, report.Skipped...) {
		if item.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func teamSaveProgress(store board.Store, q board.AnswerRequest, from, to string, result board.AnswerResult, plan teamCreatePlan) error {
	payload, err := json.Marshal(plan)
	if err != nil {
		return errors.New("could not encode team progress")
	}
	return store.CommitOwnerAction(q, from, to, result, payload, to == teamComplete || to == teamRefused)
}

var teamAbsoluteLogPath = regexp.MustCompile(`(?m)"(?:[A-Za-z]:[\\/]|/|\\\\)[^"]+"|'(?:[A-Za-z]:[\\/]|/|\\\\)[^']+'|(?:[A-Za-z]:[\\/]|/|\\\\)[^\n]*?(:[ ]|$)`)

func teamCreateLogCause(cause error, fallback string) string {
	text := fallback
	if cause != nil {
		text = cause.Error()
	}
	text = teamAbsoluteLogPath.ReplaceAllString(text, "<path>$1")
	if text == "" {
		return "unspecified"
	}
	return text
}

func teamCreatePathFreeError(cause error, paths ...string) error {
	if cause == nil {
		return nil
	}
	text := cause.Error()
	for _, path := range paths {
		if path != "" {
			text = strings.ReplaceAll(text, path, "<path>")
		}
	}
	return errors.New(teamAbsoluteLogPath.ReplaceAllString(text, "<path>$1"))
}

func teamOwnerProofFailure(result board.AnswerResult, step, root string, cause error) board.AnswerResult {
	cause = teamCreatePathFreeError(cause, root)
	result.Outcome = "owner_proof_refused"
	return teamCreateFailure(result, step, "New team requires an unpinned owner terminal outside an agent session", cause)
}

func teamCreateFailure(result board.AnswerResult, step, reason string, cause error) board.AnswerResult {
	result.Reason = reason
	result.LogStep = step
	result.LogCause = teamCreateLogCause(cause, reason)
	return result
}

func teamIndeterminate(result board.AnswerResult, store board.Store, request board.TeamCreateRequest, step, reason string, cause error) board.AnswerResult {
	result = teamCreateFailure(result, step, reason, cause)
	result.Indeterminate = true
	if (step == teamMissionSending || step == teamMissionSent) && request.Name != "" && result.CheckThread == "" {
		result.CheckThread = ownerSendThreadCommand(filepath.Join(store.BaseRoot, request.Name), request.Name, ownerSendRequestThread(board.AnswerRequest{Handle: request.Name + "-lead"}))
	}
	return result
}

// teamUnconfirmedReason names the way out of a saved step without a confirmed
// outcome.
func teamUnconfirmedReason(state, base, session string) string {
	return "a prior team mutation did not have a confirmed outcome; " + teamStartAgain(state, base, session)
}

// teamStartAgain names the way out of a team that stopped at state. Before the
// mission step the lead has no task yet, so a person can end the team and start
// again. Only the same name works again: the declaration of the team stays in
// its repository.
func teamStartAgain(state, base, session string) string {
	remove := board.Quote([]string{"amq", "session", "remove", "--root", base, session})
	switch state {
	case teamSessionCreating:
		return fmt.Sprintf("no agent was started; to start again, run in the project of the base queue the same amq team new command again, with --name %s and without --action-id; if it says that a session uses the name, run %s first", session, remove)
	case teamSetupApplying, teamLaunchApplying:
		return fmt.Sprintf("to start again, exit each agent of session %[1]s in its terminal, then run in the project of the base queue %[2]s and then %[3]s and then the same amq team new command with --name %[1]s", session,
			board.Quote([]string{"amq", "launch", "close", "--root", filepath.Join(base, session), "--stop"}), remove)
	}
	return "inspect its exact records before retrying"
}

func teamReplay(record board.OwnerActionRecord, request board.TeamCreateRequest) (board.AnswerResult, bool) {
	if record.State == teamRefused && record.Result.Reason != "" {
		result := record.Result
		result.ActionID = record.ActionID
		result.Session, result.Replayed = request.Name, true
		return result, true
	}
	result := record.Result
	if record.State != teamComplete || result.ID == "" || result.Thread == "" || result.Recipient != request.Name+"-lead" {
		return board.AnswerResult{}, false
	}
	result.ActionID, result.Session, result.Replayed = record.ActionID, request.Name, true
	return result, true
}

// teamCreateNeedsExactTrust reports that a schema-2 action may neither start nor
// continue here: only a caller that re-checks the exact preview trust may run it.
func teamCreateNeedsExactTrust(request board.TeamCreateRequest, operations teamCreateOperations) bool {
	return request.SchemaVersion == 2 && !teamCreateSchema2Writer && operations.expectedTrust == nil
}

func submitTeamCreate(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, operations teamCreateOperations, versionMatches func(context.Context) bool) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	request, err := board.DecodeTeamCreatePayload(q.Payload)
	if err != nil || q.Text != "" || q.Session != "" || q.Handle != "" || q.Kind != "" {
		result.Reason = "invalid team request"
		return result
	}
	result.Session = request.Name
	if err := ownerproof.GuardWrite(store.BaseRoot, thread.HumanHandle); err != nil {
		return teamOwnerProofFailure(result, "owner-proof", store.BaseRoot, err)
	}
	if err := ownerproof.GuardWrite(filepath.Join(store.BaseRoot, request.Name), thread.HumanHandle); err != nil {
		return teamOwnerProofFailure(result, "owner-proof", filepath.Join(store.BaseRoot, request.Name), err)
	}
	if notice := ownerAnswerNotice(env); notice != "" {
		result.Outcome = "owner_proof_refused"
		result.Reason = notice
		return result
	}
	saved, found, lookupErr := store.LookupOwnerAction(q)
	if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
		result.Reason = "action id already names another request"
		return result
	}
	if lookupErr != nil {
		result.Reason = "could not inspect the saved team action"
		return result
	}
	if found {
		if replay, ok := teamReplay(saved, request); ok {
			return replay
		}
		if teamCreateNeedsExactTrust(request, operations) {
			result.Reason = "schema-2 team creation requires exact preview trust; resume it with amq team new --action-id " + q.ActionID + " in the owner terminal, and give a custom mission again with --mission"
			return result
		}
		plan, err := decodeTeamCreatePlan(saved.Payload, request, store)
		if err != nil || operations.prepare == nil || operations.apply == nil {
			return teamIndeterminate(result, store, request, "action-recovery", "the saved team action cannot be continued; inspect its progress record", teamCreatePathFreeError(err, plan.Repository.ProjectRoot))
		}
		pinned, err := teamBaseEnvironment(ctx, store, env)
		if err != nil || saved.State != teamCompensating && !teamHubUnchanged(plan, store) {
			return teamIndeterminate(result, store, request, "action-recovery", "the team base or its roster changed; inspect the saved action before continuing", err)
		}
		if saved.State != board.OwnerActionPending {
			pinned, err = teamChildEnvironment(ctx, store, pinned, plan)
			if err != nil && saved.State == teamSessionCreating {
				return teamIndeterminate(result, store, request, saved.State, teamUnconfirmedReason(saved.State, store.BaseRoot, request.Name), err)
			}
			if err != nil {
				return teamIndeterminate(result, store, request, "action-recovery", "the saved child session identity could not be authenticated", err)
			}
		}
		return continueTeamCreate(ctx, store, pinned, saved, q, plan, operations)
	}
	if q.Item != "" || q.Option != "" {
		result.Reason = "a launch choice requires an existing team action"
		return result
	}
	if teamCreateNeedsExactTrust(request, operations) {
		result.Reason = "schema-2 team creation requires exact preview trust; run amq team new"
		return result
	}
	if board.OwnerActionInFuture(q.ActionID, env.Now()) {
		result.Reason = "action id is newer than the board clock; check the clock before retrying"
		return result
	}
	if board.OwnerActionExpired(q.ActionID, env.Now()) {
		return teamIndeterminate(result, store, request, "action-lookup", "action id is older than the retention window; inspect the saved action before retrying", nil)
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		if !versionMatches(ctx) {
			result.Reason = amqChanged
		} else {
			result.Reason = "serve-start AMQ route changed"
		}
		return result
	}
	// Other board settings do not share team creation authority. Their
	// refusals are independent; the selected trusted root must still validate.
	cfg, _ := loadConfig(env.Dir)
	repository, ok := teamRepository(cfg.Board.TeamRoots, request.Repository)
	// Under exact trust, the repository of the preview is the registration:
	// the trust token binds its path and folder identity, and the owner
	// approved that preview. Without exact trust, creation still needs a
	// team.roots entry.
	if operations.expectedTrust != nil && operations.repository != nil && operations.repository.Name == request.Repository {
		repository, ok = *operations.repository, true
	}
	if !ok {
		result.Reason = "repository is not configured for team creation"
		return result
	}
	plan, pinned, err := teamCreateAdmissionPlan(ctx, store, env, state, cfg, request, repository, true, resolveBoardSelection)
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	if operations.expectedTrust != nil && plan.RepositoryID != operations.expectedTrust.RepositoryID {
		result.Reason = errTeamRepositoryFolderChanged.Error() + "; run amq team new again"
		return result
	}
	// The lead brief carries the route that the preview showed. This plan read
	// the roster again, and a resume keeps the saved route, so a changed route
	// refuses here, before the action is reserved or anything is written.
	if operations.expectedTrust != nil && operations.expectedTrust.Coordinator != plan.Coordinator {
		result.Reason = "coordinator route changed since the preview; run amq team new again"
		return result
	}
	if operations.prepare == nil || operations.apply == nil {
		result.Reason = "the managed launch API is unavailable"
		return result
	}
	plan, err = teamSetupPreflight(ctx, pinned, plan)
	if err != nil {
		cause := teamCreatePathFreeError(err, store.BaseRoot, plan.SessionRoot, plan.Repository.ProjectRoot, plan.FleetPath, env.Dir, env.Run.(execRunner).amqExe)
		reason := "team setup preflight failed: no configured managed launcher or usable project root; inspect the board log"
		var refusal teamProjectRootRefusal
		if errors.As(err, &refusal) {
			reason = refusal.Error()
		}
		return teamCreateFailure(result, teamSetupPreview, reason, cause)
	}
	if plan.ReplacesTeam != "" && operations.expectedTrust == nil && !operations.confirmedTrust {
		result.Reason = "this project still declares the ended team " + plan.ReplacesTeam + "; its replacement needs a preview: run amq team new"
		return result
	}
	if _, found, err := store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil {
		result.Reason = "could not reserve the team action"
		return result
	} else if found {
		return teamIndeterminate(result, store, request, "action-reserve", "the saved team action could not be replayed", nil)
	}
	record := board.OwnerActionRecord{State: board.OwnerActionPending}
	return continueTeamCreate(ctx, store, pinned, record, q, plan, operations)
}

func teamChildEnvironment(ctx context.Context, store board.Store, env board.Env, plan teamCreatePlan) (board.Env, error) {
	_, pinned, err := resolveBoardSelection(ctx, env, boardSelection{root: plan.SessionRoot, me: thread.HumanHandle})
	if err != nil {
		return pinned, err
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != plan.SessionRoot || route.RootID == "" || route.RootID != plan.SessionRootID ||
		route.BaseRoot != store.BaseRoot || route.BaseRootID != store.BaseRootID || route.Session != plan.Request.Name || route.Me != thread.HumanHandle {
		return pinned, errors.New("the authenticated child session identity changed")
	}
	return pinned, nil
}

func continueTeamCreate(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest, plan teamCreatePlan, operations teamCreateOperations) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name}
	if q.Item != "" || q.Option != "" {
		switch teamStateChoicePolicy[record.State] {
		case teamChoicesOffered:
		case teamChoicesAbortOnly:
			if q.Option != string(launchapi.DecisionAbort) {
				result.Reason = "This launch is being aborted. Retry Abort."
				return result
			}
		default:
			result.Reason = "This team action does not accept a launch choice in its current state."
			return result
		}
	}
	if record.State == teamSessionCreating || record.State == teamSetupApplying || record.State == teamLaunchApplying || record.State == teamMissionSending {
		return teamIndeterminate(result, store, plan.Request, record.State, teamUnconfirmedReason(record.State, store.BaseRoot, plan.Request.Name), nil)
	}
	if record.State == board.OwnerActionPending {
		if err := teamSaveProgress(store, q, board.OwnerActionPending, teamSessionCreating, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamSessionCreating, "could not preserve the team creation attempt", err)
		}
		var err error
		plan, env, err = createTeamSession(ctx, store, env, plan, operations)
		if err != nil {
			return teamIndeterminate(result, store, plan.Request, teamSessionCreating, "session creation did not confirm an exact result; inspect the session before retrying", err)
		}
		if err := teamSaveProgress(store, q, teamSessionCreating, teamSessionCreated, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamSessionCreating, "session was created but its progress could not be saved; inspect before continuing", err)
		}
		record.State = teamSessionCreated
	}
	if record.State == teamSessionCreated || record.State == teamSetupPreview || record.State == teamSetupApplied {
		return runTeamSetup(ctx, store, env, record, q, plan, operations)
	}
	if record.State == teamLaunchPrepared || record.State == teamLaunchAborting {
		return runTeamLaunch(ctx, store, env, record, q, plan, operations)
	}
	if record.State == teamApplied || record.State == teamMissionSent || record.State == teamStarting || record.State == teamCompensating {
		if record.State == teamCompensating && operations.afterUndo != nil {
			operations.afterUndo()
		} else if operations.afterLaunchCommit != nil {
			operations.afterLaunchCommit()
		}
		return runTeamMission(ctx, store, env, record, q, plan, operations)
	}
	return teamIndeterminate(result, store, plan.Request, record.State, "unknown team progress state; inspect the action record before retrying", nil)
}

func createTeamSession(ctx context.Context, store board.Store, env board.Env, plan teamCreatePlan, operations teamCreateOperations) (teamCreatePlan, board.Env, error) {
	raw, runErr := env.Run.Run(ctx, store.BaseRoot, []string{"amq", "session", "create", plan.Request.Name, "--root", store.BaseRoot, "--json"})
	var created struct {
		Name   string
		Path   string
		Agents []string
	}
	if err := decodeTeamCommand(raw, runErr, &created); err != nil || created.Name != plan.Request.Name || created.Path != plan.SessionRoot {
		return plan, env, errors.New("session result does not match the request")
	}
	if !teamHubUnchanged(plan, store) {
		return plan, env, errors.New("base roster changed")
	}
	_, pinned, err := resolveBoardSelection(ctx, env, boardSelection{root: plan.SessionRoot, me: thread.HumanHandle})
	if err != nil {
		return plan, env, err
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != plan.SessionRoot || route.BaseRoot != store.BaseRoot || route.BaseRootID != store.BaseRootID || route.Session != plan.Request.Name || route.Me != thread.HumanHandle {
		return plan, pinned, errors.New("created session identity mismatch")
	}
	plan.SessionRootID = route.RootID
	identity, err := fsq.SnapshotDeliveryRoot(plan.SessionRoot)
	if err != nil {
		return plan, pinned, err
	}
	child, err := fsq.OpenDeliveryRoot(plan.SessionRoot, identity)
	if err != nil {
		return plan, pinned, err
	}
	defer func() { _ = child.Close() }()
	if err := child.CreateExclusiveFile(filepath.Join("extensions", "teams", "fleet.json"), plan.FleetData, 0o600); err != nil {
		return plan, pinned, err
	}
	if operations.afterSessionCreate != nil {
		operations.afterSessionCreate()
	}
	return plan, pinned, nil
}

type teamSetupPreviewResult struct {
	Digest             string
	ProjectRoot        string `json:"project_root"`
	QueueRoot          string `json:"queue_root"`
	DefaultSession     string `json:"default_session"`
	Agents             []internallaunch.ProjectAgentConfig
	Roles              []internallaunch.RoleSource `json:"roles,omitempty"`
	Layout             internallaunch.LayoutIntent
	Named              *bool
	RecoverExitedSeats bool     `json:"recover_exited_seats"`
	LauncherPreference []string `json:"launcher_preference"`
	AvailableLaunchers []string `json:"available_launchers"`
	Changes            []struct{ Path, Action string }
}

type teamSetupResult struct {
	Status      string
	Preview     teamSetupPreviewResult
	Written     []string
	DialogHooks []dialogguard.HookNotice `json:"dialog_hooks,omitempty"`
}

func teamSetupArgs(plan teamCreatePlan) []string {
	return []string{"amq", "setup", "--project-root", plan.Repository.ProjectRoot,
		"--root", plan.SessionRoot, "--fleet", plan.FleetPath, "--default-session", plan.Request.Name,
		"--launcher-preference", strings.Join(plan.Repository.LauncherPreference, ","), "--no-gitignore", "--json"}
}

// Preflight uses the real setup preview without creating the queue child.
// Its temporary declaration is outside every configured repository and queue.
// The returned plan has the launcher and the ended team that setup replaces.
func teamSetupPreflight(ctx context.Context, env board.Env, plan teamCreatePlan) (teamCreatePlan, error) {
	dir, err := os.MkdirTemp("", "amq-team-preflight-")
	if err != nil {
		return plan, errors.New("the team setup preflight could not allocate a private declaration")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	private := plan
	private.FleetPath = filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(private.FleetPath, plan.FleetData, 0o600); err != nil {
		return plan, errors.New("the team setup preflight could not prepare its declaration")
	}
	preview, launcher, err := prepareTeamSetup(ctx, env, private)
	var refusal teamProjectRootRefusal
	if errors.As(err, &refusal) {
		return plan, refusal
	}
	if err != nil {
		return plan, teamCreatePathFreeError(err, private.FleetPath)
	}
	plan.Launcher = launcher
	_, plan.ReplacesTeam, err = teamReplacedDeclaration(plan.Repository.ProjectRoot, preview)
	return plan, err
}

// teamReplacedDeclaration reports the existing declaration files that setup
// replaces, and the ended team that left them. Only the preview of setup
// decides this: it lists no change for a file that it keeps. The preview line,
// the guard against a start without a preview and the rollback read this result.
func teamReplacedDeclaration(project string, preview teamSetupPreviewResult) (map[string]bool, string, error) {
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil, "", errors.New("the selected project root is unavailable")
	}
	defer func() { _ = root.Close() }()
	replaced, ended := map[string]bool{}, ""
	for _, name := range []string{".amqrc", ".amq/launch.json"} {
		if !slices.ContainsFunc(preview.Changes, func(change struct{ Path, Action string }) bool { return change.Path == name }) {
			continue
		}
		data, err := teamReadDeclaration(root, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var declared struct {
			Root           string `json:"root"`
			DefaultSession string `json:"default_session"`
		}
		if err != nil || json.Unmarshal(data, &declared) != nil {
			return nil, "", errors.New("the declaration that setup replaces could not be read")
		}
		replaced[name], ended = true, declared.DefaultSession
		if name == ".amqrc" {
			ended = filepath.Base(declared.Root)
		}
	}
	return replaced, ended, nil
}

// teamProjectRootConflict explains why setup keeps the queue root of the
// project. Setup replaces the root of an ended team only in a file without
// other fields, so here a person must change it. The session of a launch that
// was undone has no record, so the text leaves its use to the person. Setup
// accepts only the exact path of the new session.
func teamProjectRootConflict(plan teamCreatePlan) teamProjectRootRefusal {
	project, base := plan.Repository.ProjectRoot, filepath.Dir(plan.SessionRoot)
	file, err := teamProjectAmqrc(project)
	selected := filepath.Clean(file.QueueRoot())
	if err != nil || file.Config.Root == "" || !team.SameFolder(filepath.Dir(selected), base) {
		return errTeamProjectRootConflict
	}
	name := filepath.Base(selected)
	state := "selects the session " + name + " of this queue; if this project no longer needs it,"
	if ended, err := team.EndedInProject(base, name, project); err == nil && ended {
		state = "still names the folder of the ended team " + name + ", and it is kept because it has other fields;"
	}
	step := "at the end of its \"root\", change " + name + " to " + plan.Request.Name
	if strings.TrimSuffix(file.Config.Root, name)+plan.Request.Name != plan.SessionRoot {
		step += " and write the root as the exact absolute path of that session"
	}
	if name == plan.Request.Name {
		state, step = "selects the session "+name+" with a path that setup does not accept;", "write its \"root\" as the absolute path of that session"
	}
	return teamProjectRootRefusal("the selected project .amqrc " + state + " " + step + ", or choose another project root for this team")
}

// teamProjectRootMissing reports whether the project has its own .amqrc and that
// file names no queue root.
func teamProjectRootMissing(projectRoot string) bool {
	file, err := teamProjectAmqrc(projectRoot)
	return err == nil && strings.TrimSpace(file.Config.Root) == ""
}

func prepareTeamSetup(ctx context.Context, env board.Env, plan teamCreatePlan) (teamSetupPreviewResult, string, error) {
	// Setup refuses this file too, but its advice is for a project that chooses
	// its queue: it would name the session folder of the new team as the root.
	if teamProjectRootMissing(plan.Repository.ProjectRoot) {
		return teamSetupPreviewResult{}, "", errTeamProjectRootMissing
	}
	args := append(teamSetupArgs(plan), "--preview")
	raw, runErr := env.Run.Run(ctx, plan.Repository.ProjectRoot, args)
	var result teamSetupResult
	if runErr != nil {
		if strings.Contains(runErr.Error(), ".amqrc already selects root") {
			return teamSetupPreviewResult{}, "", teamProjectRootConflict(plan)
		}
		return teamSetupPreviewResult{}, "", fmt.Errorf("team setup preflight failed: %w", runErr)
	}
	if err := decodeTeamCommand(raw, runErr, &result); err != nil || result.Status != "preview" || len(result.Written) != 0 {
		return teamSetupPreviewResult{}, "", errors.New("team setup could not produce a read-only preview")
	}
	preview := result.Preview
	if preview.ProjectRoot != plan.Repository.ProjectRoot || preview.QueueRoot != plan.SessionRoot || preview.DefaultSession != plan.Request.Name ||
		preview.RecoverExitedSeats != plan.Fleet.RecoverExitedSeats || preview.Named != nil && !*preview.Named {
		return teamSetupPreviewResult{}, "", errors.New("team setup identity differs from the approved request")
	}
	expectedAgents := slices.Clone(plan.Fleet.Agents)
	_, err := hex.DecodeString(strings.TrimPrefix(preview.Digest, "sha256:"))
	if !strings.HasPrefix(preview.Digest, "sha256:") || len(preview.Digest) != len("sha256:")+sha256.Size*2 || err != nil ||
		!reflect.DeepEqual(preview.Agents, expectedAgents) || preview.Layout.Type != internallaunch.LayoutMain ||
		!slices.Equal(preview.LauncherPreference, plan.Repository.LauncherPreference) {
		return teamSetupPreviewResult{}, "", errors.New("team setup preview differs from the approved declaration")
	}
	for _, preference := range plan.Repository.LauncherPreference {
		if preference != internallaunch.LauncherCommands && slices.Contains(preview.AvailableLaunchers, preference) {
			return preview, preference, nil
		}
	}
	return teamSetupPreviewResult{}, "", errors.New("no configured managed launcher is available for this repository")
}

func runTeamSetup(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest, plan teamCreatePlan, operations teamCreateOperations) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name}
	if record.State == teamSetupApplied {
		return runTeamLaunch(ctx, store, env, record, q, plan, operations)
	}
	preview, launcher, err := prepareTeamSetup(ctx, env, plan)
	if err != nil {
		cause := teamCreatePathFreeError(err, store.BaseRoot, plan.SessionRoot, plan.Repository.ProjectRoot, plan.FleetPath, env.Dir, env.Run.(execRunner).amqExe)
		return teamCreateFailure(result, teamSetupPreview, "team setup preview failed; inspect the board log", cause)
	}
	if launcher != plan.Launcher {
		result.Reason = "the configured managed launcher availability changed after preflight; inspect the saved team before continuing"
		return result
	}
	replaced, ended, err := teamReplacedDeclaration(plan.Repository.ProjectRoot, preview)
	if err != nil || ended != plan.ReplacesTeam {
		result.Reason = "the declaration that this team replaces changed after its preview; inspect the saved team before continuing"
		return result
	}
	// A folder that took the repository path after submit must not get the
	// setup files. The action keeps its state, so a resume sets up the right
	// folder.
	if plan.repositoryFolderChanged() {
		result.Reason = teamFolderChangedReason(q.ActionID)
		return result
	}
	if record.State == teamSetupPreview && plan.SetupDigest != preview.Digest {
		return teamIndeterminate(result, store, plan.Request, teamSetupPreview, "setup preview changed after approval; inspect the declaration before continuing", nil)
	}
	if record.State == teamSessionCreated {
		plan.SetupDigest = preview.Digest
		if err := teamSaveProgress(store, q, teamSessionCreated, teamSetupPreview, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamSetupPreview, "setup preview was read but its authorization could not be saved", err)
		}
		record.State = teamSetupPreview
	}
	declarationFiles, declarationDirCreated, err := teamDeclarationSnapshot(plan, replaced)
	if err != nil {
		return teamCreateFailure(result, teamSetupApplying, "setup rollback state could not be validated; inspect the board log", err)
	}
	plan.DeclarationFiles = declarationFiles
	plan.DeclarationDirCreated = declarationDirCreated
	if err := teamSaveProgress(store, q, teamSetupPreview, teamSetupApplying, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, teamSetupApplying, "setup apply authorization could not be saved", err)
	}
	if operations.beforeSetupApply != nil {
		operations.beforeSetupApply()
	}
	args := append(teamSetupArgs(plan), "--apply", plan.SetupDigest)
	raw, runErr := env.Run.Run(ctx, plan.Repository.ProjectRoot, args)
	var applied teamSetupResult
	if err := decodeTeamCommand(raw, runErr, &applied); err != nil || applied.Status != "configured" && applied.Status != "unchanged" || applied.Preview.Digest != plan.SetupDigest {
		return teamIndeterminate(result, store, plan.Request, teamSetupApplying, "setup apply did not confirm its result; inspect the declaration before retrying", err)
	}
	plan.Mission.DialogHooks = applied.DialogHooks
	// A folder that took the repository path while setup ran may hold the
	// setup files now; a person decides which folder to keep.
	if plan.repositoryFolderChanged() {
		return teamIndeterminate(result, store, plan.Request, teamSetupApplying, "the repository folder changed while setup ran; inspect both folders; "+teamStartAgain(teamSetupApplying, store.BaseRoot, plan.Request.Name), nil)
	}
	if !teamHubUnchanged(plan, store) {
		return teamIndeterminate(result, store, plan.Request, teamSetupApplying, "setup changed the hub roster; preserve the declaration and inspect the session", nil)
	}
	if err := teamSaveProgress(store, q, teamSetupApplying, teamSetupApplied, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, teamSetupApplying, "setup committed but its progress could not be saved; inspect before launching", err)
	}
	record.State = teamSetupApplied
	return runTeamLaunch(ctx, store, env, record, q, plan, operations)
}

func teamPrepareRequest(plan teamCreatePlan, store board.Store, env board.Env) (launchapi.PrepareRequestV1, error) {
	amqExecutable := env.Run.(execRunner).amqExe
	if !filepath.IsAbs(amqExecutable) {
		return launchapi.PrepareRequestV1{}, errors.New("managed AMQ executable is unavailable")
	}
	participants := make([]launchapi.ParticipantV1, 0, len(plan.Fleet.Agents))
	for _, agent := range plan.Fleet.Agents {
		if len(agent.Command) < 3 {
			return launchapi.PrepareRequestV1{}, errors.New("the prepared command is incomplete")
		}
		participant := launchapi.ParticipantV1{Handle: agent.Handle, Runnable: true,
			Executable: agent.Command[0], Args: slices.Clone(agent.Command[1:]), ResumePolicy: launchapi.ResumePolicyFresh,
			OnLive: launchapi.OnLiveRefuse, Execution: &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}}}
		if agent.Worktree != nil {
			participant.Worktree = &launchapi.WorktreeV1{Path: agent.Worktree.Path, Base: agent.Worktree.Base}
		} else {
			// The lead remains at the selected project root, without an
			// additional worktree. Only coders have per-seat declarations.
			participant.Cwd = &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryRelative, Path: "."}
		}
		participants = append(participants, participant)
	}
	return launchapi.PrepareRequestV1{RequestVersion: launchapi.RequestVersionV1,
		Target:   launchapi.TargetV1{ProjectRoot: plan.Repository.ProjectRoot, SessionRoot: plan.SessionRoot, Session: plan.Request.Name},
		Launcher: plan.Launcher, RecoverExitedSeats: plan.Fleet.RecoverExitedSeats, AMQExecutable: amqExecutable,
		// Like the team declaration, leave the target empty: each launcher
		// places main at its own default (a tmux session, a Ghostty window).
		Placement: &launchapi.PlacementV1{Layout: launchapi.PlacementMain},
		Intent:    launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: participants}}, nil
}

func teamChoice(action launchapi.RequiredActionV1) board.TeamCreateChoice {
	allowed := make([]string, 0, len(action.AllowedDecisions))
	for _, choice := range action.AllowedDecisions {
		allowed = append(allowed, string(choice))
	}
	return board.TeamCreateChoice{ActionID: action.ActionID, Kind: string(action.Kind), ReasonCode: action.ReasonCode, Authority: slices.Clone(action.Authority), AllowedDecisions: allowed}
}

func allTrustChoices(choices []board.TeamCreateChoice) bool {
	for _, choice := range choices {
		if choice.Kind != string(launchapi.RequiredActionTrustConfirmation) {
			return false
		}
	}
	return len(choices) > 0
}

func teamChoicePresent(choices []board.TeamCreateChoice, actionID string) bool {
	for _, choice := range choices {
		if choice.ActionID == actionID {
			return true
		}
	}
	return false
}

// teamChoicesMatch compares decision identity (action, kind, reason, allowed
// decisions) without comparing the authority display text. A wording-only
// change must not lock a record at launch-prepared.
func teamChoicesMatch(saved, current []board.TeamCreateChoice) bool {
	if len(saved) != len(current) {
		return false
	}
	for i := range saved {
		s, c := saved[i], current[i]
		if s.ActionID != c.ActionID || s.Kind != c.Kind || s.ReasonCode != c.ReasonCode {
			return false
		}
		if !slices.Equal(s.AllowedDecisions, c.AllowedDecisions) {
			return false
		}
	}
	return true
}

func teamDecisions(prepared launchapi.PrepareResultV1, q board.AnswerRequest) ([]launchapi.DecisionV1, bool, error) {
	var selected *launchapi.RequiredActionV1
	if q.Item != "" {
		for i := range prepared.RequiredActions {
			if prepared.RequiredActions[i].ActionID == q.Item {
				selected = &prepared.RequiredActions[i]
				break
			}
		}
		if selected == nil {
			return nil, false, errors.New("the selected choice is not available")
		}
		if q.Option == string(launchapi.DecisionAbort) {
			return nil, true, nil
		}
		if q.Option == string(launchapi.DecisionDeny) {
			if selected.Kind == launchapi.RequiredActionTrustConfirmation {
				return nil, true, nil
			}
			return nil, false, errors.New("the selected choice is not allowed for this launch action")
		}
		if !slices.Contains(selected.AllowedDecisions, launchapi.DecisionChoiceV1(q.Option)) {
			return nil, false, errors.New("the selected choice is not allowed for this launch action")
		}
	}
	if selected == nil {
		return nil, false, nil
	}
	decisions := make([]launchapi.DecisionV1, 0, 1)
	for _, action := range prepared.RequiredActions {
		if action.Kind == launchapi.RequiredActionTrustConfirmation && action.ActionID == q.Item {
			if !slices.Contains(action.AllowedDecisions, launchapi.DecisionTrustExactSubject) {
				return nil, false, errors.New("exact-subject trust is unavailable")
			}
		}
		if action.ActionID == q.Item {
			decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionChoiceV1(q.Option)})
		}
	}
	return decisions, false, nil
}

// confirmedTrustDecisions selects only the exact trust decision that Prepare
// offered. It never invents a decision for a different action kind or option.
func confirmedTrustDecisions(prepared launchapi.PrepareResultV1) []launchapi.DecisionV1 {
	decisions := make([]launchapi.DecisionV1, 0, len(prepared.RequiredActions))
	for _, action := range prepared.RequiredActions {
		if action.Kind == launchapi.RequiredActionTrustConfirmation && slices.Contains(action.AllowedDecisions, launchapi.DecisionTrustExactSubject) {
			decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
		}
	}
	return decisions
}

// mergeTeamDecisions replaces a prior answer to the same action and preserves
// the required-action order. Completeness uses action identities, not counts.
func mergeTeamDecisions(saved, fresh []launchapi.DecisionV1, actions []launchapi.RequiredActionV1) []launchapi.DecisionV1 {
	byID := make(map[string]launchapi.DecisionV1, len(saved)+len(fresh))
	for _, decision := range slices.Concat(saved, fresh) {
		byID[decision.ActionID] = decision
	}
	merged := make([]launchapi.DecisionV1, 0, len(byID))
	for _, action := range actions {
		if decision, ok := byID[action.ActionID]; ok {
			merged = append(merged, decision)
		}
	}
	return merged
}

func teamLaunchChoices(prepared launchapi.PrepareResultV1) (choices []board.TeamCreateChoice, err error) {
	seen := map[string]bool{}
	for _, action := range prepared.RequiredActions {
		if action.ActionID == "" || len(action.ActionID) > 256 || seen[action.ActionID] || len(action.AllowedDecisions) == 0 ||
			!slices.Contains([]launchapi.RequiredActionKindV1{launchapi.RequiredActionTrustConfirmation, launchapi.RequiredActionStaleConversation, launchapi.RequiredActionRebindConfirmation, launchapi.RequiredActionUnsupportedCapability}, action.Kind) {
			return nil, errors.New("launch returned an invalid required action")
		}
		seen[action.ActionID] = true
		if action.Kind == launchapi.RequiredActionTrustConfirmation {
			if !slices.Contains(action.AllowedDecisions, launchapi.DecisionTrustExactSubject) {
				return nil, errors.New("exact-subject trust is unavailable")
			}
		}
		choices = append(choices, teamChoice(action))
	}
	return choices, nil
}

// teamRosterMatches requires exactly the planned seats. Extra mailboxes are
// observations: every session has the user mailbox and one for each handle of
// the base roster.
func teamRosterMatches(plan teamCreatePlan, roster launchapi.RosterDriftV1) bool {
	expected := map[string]bool{}
	for _, agent := range plan.Fleet.Agents {
		expected[agent.Handle] = true
	}
	if len(roster.Desired) != len(expected) || len(roster.Present) != len(expected) || len(roster.Missing) != 0 {
		return false
	}
	for _, handle := range append(slices.Clone(roster.Desired), roster.Present...) {
		if !expected[handle] {
			return false
		}
	}
	return true
}

func runTeamLaunch(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest, plan teamCreatePlan, operations teamCreateOperations) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name}
	if record.State == teamSetupApplied && (q.Item != "" || q.Option != "") {
		result.Reason = "a launch choice requires a previously prepared action"
		return result
	}
	request, err := teamPrepareRequest(plan, store, env)
	if err != nil {
		return teamCreateFailure(result, teamLaunchPrepared, "launch preparation could not be constructed; inspect the board log", err)
	}
	var prepared launchapi.PrepareResultV1
	var detailed launchapi.PrepareDetails
	if operations.prepareDetailed != nil {
		prepared, detailed, err = operations.prepareDetailed(ctx, request)
	} else {
		prepared, err = operations.prepare(ctx, request)
	}
	if err != nil || prepared.ResultVersion != launchapi.ResultVersionV1 || prepared.SubjectSchema != launchapi.SubjectSchemaV2 {
		return teamCreateFailure(result, teamLaunchPrepared, "launch preparation could not be validated; inspect the board log", err)
	}
	if prepared.Outcome == launchapi.PrepareOutcomeUnsupported {
		reason := "launch preparation refused before mutation; inspect the board log"
		if prepared.Evidence != "" {
			reason = "launch preparation refused before mutation: " + teamCreateLogCause(nil, prepared.Evidence)
		}
		return teamCreateFailure(result, teamLaunchPrepared, reason, errors.New(prepareRefusalReason(prepared)))
	}
	if prepared.Outcome != launchapi.PrepareOutcomeReady && prepared.Outcome != launchapi.PrepareOutcomeActionRequired || prepared.Preview.Target != request.Target || prepared.Preview.Backend != plan.Launcher {
		return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "launch preparation returned an unexpected identity", nil)
	}
	if operations.expectedTrust != nil {
		if operations.prepareDetailed == nil {
			result.Reason = "launch trust facts are unavailable; run team new for a fresh preview and confirmation"
			return result
		}
		if err := checkTeamNewTrust(*operations.expectedTrust, plan, prepared, detailed); err != nil {
			result.Reason = fmt.Sprintf("%s; resume with amq team new --action-id %s and confirm again", err, q.ActionID)
			if errors.Is(err, errTeamRepositoryFolderChanged) {
				result.Reason = teamFolderChangedReason(q.ActionID)
			}
			return result
		}
	}
	choices, err := teamLaunchChoices(prepared)
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	decisions := slices.Clone(plan.Decisions)
	if (record.State == teamLaunchPrepared || record.State == teamLaunchAborting) && plan.SubjectDigest != prepared.SubjectDigest {
		return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the prepared launch subject changed; the previous choice cannot authorize it", nil)
	}
	if len(choices) != 0 {
		if record.State == teamSetupApplied {
			if q.Item != "" || q.Option != "" {
				result.Reason = "a launch choice was not yet available for this action"
				return result
			}
			// A signed Start confirmed trust. Auto-approve trust choices.
			// If only trust choices exist, proceed to apply. If non-trust
			// choices remain, return them for the owner's decision.
			if operations.confirmedTrust {
				decisions = mergeTeamDecisions(decisions, confirmedTrustDecisions(prepared), prepared.RequiredActions)
				plan.SubjectDigest = prepared.SubjectDigest
				plan.Choices = choices
				plan.Decisions = decisions
				if err := teamSaveProgress(store, q, teamSetupApplied, teamLaunchPrepared, result, plan); err != nil {
					return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the required launch choice could not be saved", err)
				}
				record.State = teamLaunchPrepared
				if !allTrustChoices(choices) {
					// Return only the non-trust choices.
					nonTrust := make([]board.TeamCreateChoice, 0)
					for _, choice := range choices {
						if choice.Kind != string(launchapi.RequiredActionTrustConfirmation) {
							nonTrust = append(nonTrust, choice)
						}
					}
					result.Choices = nonTrust
					return result
				}
			} else {
				plan.SubjectDigest = prepared.SubjectDigest
				plan.Choices = choices
				if err := teamSaveProgress(store, q, teamSetupApplied, teamLaunchPrepared, result, plan); err != nil {
					return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the required launch choice could not be saved", err)
				}
				result.Choices = choices
				return result
			}
		}
		if q.Item == "" || q.Option == "" {
			if !operations.confirmedTrust {
				result.Choices = choices
				return result
			}
			decisions = mergeTeamDecisions(decisions, confirmedTrustDecisions(prepared), prepared.RequiredActions)
			plan.Decisions = decisions
		}
	}
	if len(choices) == 0 && (record.State == teamLaunchPrepared || record.State == teamLaunchAborting) && (q.Item != "" || q.Option != "") {
		result.Reason = "the saved launch action does not accept a choice"
		return result
	}
	if q.Item != "" && !teamChoicePresent(choices, q.Item) {
		result.Reason = "the launch choice is unknown; review the current choices"
		return result
	}
	if len(choices) != 0 {
		// Compare decision identity, not display text — authority wording
		// changes must not lock a record at launch-prepared.
		if !teamChoicesMatch(plan.Choices, choices) {
			result.Reason = "the launch choices changed; review them again"
			return result
		}
		var refused bool
		answerDecisions, refused, answerErr := teamDecisions(prepared, q)
		if answerErr != nil {
			return teamCreateFailure(result, teamLaunchPrepared, answerErr.Error(), answerErr)
		}
		if refused {
			rollback := rollbackTeamDeclaration(plan)
			result.Reason = teamAbortReason(plan, rollback)
			result.Outcome = "refused"
			next := teamRefused
			if rollback.Retry {
				result.Indeterminate = true
				result.Outcome = "compensating"
				result.LogStep, result.LogCause = record.State, "declaration rollback needs retry"
				next = teamLaunchAborting
			}
			if err := teamSaveProgress(store, q, record.State, next, result, plan); err != nil {
				return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the launch refusal could not be saved", err)
			}
			return result
		}
		decisions = mergeTeamDecisions(decisions, answerDecisions, prepared.RequiredActions)
		if len(decisions) != len(prepared.RequiredActions) {
			remaining := make([]board.TeamCreateChoice, 0)
			decided := make(map[string]bool, len(decisions))
			for _, d := range decisions {
				decided[d.ActionID] = true
			}
			for _, choice := range choices {
				if !decided[choice.ActionID] {
					remaining = append(remaining, choice)
				}
			}
			plan.Decisions = decisions
			if err := teamSaveProgress(store, q, record.State, teamLaunchPrepared, result, plan); err != nil {
				return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the launch decisions could not be saved", err)
			}
			result.Choices = remaining
			return result
		}
	}
	if record.State == teamSetupApplied {
		plan.SubjectDigest = prepared.SubjectDigest
		plan.Choices = choices
		if err := teamSaveProgress(store, q, teamSetupApplied, teamLaunchPrepared, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamLaunchPrepared, "the launch authorization could not be saved", err)
		}
		record.State = teamLaunchPrepared
	}
	if err := teamSaveProgress(store, q, teamLaunchPrepared, teamLaunchApplying, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, "the launch apply authorization could not be saved", err)
	}
	record.State = teamLaunchApplying
	applied, err := operations.apply(ctx, launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: launchapi.SubjectSchemaV2, SubjectDigest: plan.SubjectDigest, Decisions: decisions})
	if applied.Disposition == launchapi.MutationDispositionNotAppliedV1 && applied.ResultVersion == launchapi.ResultVersionV1 &&
		applied.SubjectSchema == launchapi.SubjectSchemaV2 || err != nil && reflect.DeepEqual(applied, launchapi.ApplyResultV1{}) {
		return undoTeamLaunch(ctx, store, env, record, q, plan, operations, "launch was refused before it was applied")
	}
	if err != nil {
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, "launch Apply outcome is unknown; "+teamStartAgain(teamLaunchApplying, store.BaseRoot, plan.Request.Name), err)
	}
	if applied.ResultVersion != launchapi.ResultVersionV1 || applied.SubjectSchema != launchapi.SubjectSchemaV2 ||
		applied.SubjectDigest != plan.SubjectDigest || applied.Outcome != "applied" || applied.Disposition != launchapi.MutationDispositionCommittedV1 || applied.Backend != plan.Launcher ||
		!teamRosterMatches(plan, applied.Roster) {
		reason := "launch apply did not confirm a committed result"
		if applied.FailureDetail != "" {
			// Hide a path only in its own line of the ended program.
			lines := strings.Split(applied.FailureDetail, " | ")
			for i := range lines {
				lines[i] = teamCreateLogCause(nil, lines[i])
			}
			reason += ": " + strings.Join(lines, " | ")
		}
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, reason+"; "+teamStartAgain(teamLaunchApplying, store.BaseRoot, plan.Request.Name), err)
	}
	if applied.BindingGeneration == "" {
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, "launch committed without a close generation; inspect its journal and session before continuing", nil)
	}
	plan.LaunchGeneration = applied.BindingGeneration
	if !teamHubUnchanged(plan, store) {
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, "launch changed the hub roster; inspect the session before sending Mission", nil)
	}
	linkTeamLaunchPhone(plan, applied)
	if operations.afterLaunchCommit != nil {
		operations.afterLaunchCommit()
	}
	if err := teamSaveProgress(store, q, teamLaunchApplying, teamApplied, result, plan); err != nil {
		return teamIndeterminate(result, store, plan.Request, teamLaunchApplying, "launch committed but its progress could not be saved; inspect before sending Mission", err)
	}
	record.State = teamApplied
	return runTeamMission(ctx, store, env, record, q, plan, operations)
}

const teamLeadTagRule = "Task tags are model-quality metadata on messages that agents already send. Coder dispatches and lead reviews of coder deliveries must carry `task:<id>`. Do not send a separate metadata-only message.\n" +
	"\n" +
	"## Delivered\n" +
	"\n" +
	"A builder's completion reply may carry the label `task:<id>` and this context:\n" +
	"\n" +
	"```json\n" +
	"{\"event\":\"delivered\",\"task\":\"<id>\",\"sha\":\"<commit>\",\"size\":\"S|M|L\"}\n" +
	"```\n" +
	"\n" +
	"`size` is `S` under 50 changed lines, `M` under 300, and `L` above 300.\n" +
	"\n" +
	"## Reviewed\n" +
	"\n" +
	"A lead's review response or dispatch/finish message must carry the label `task:<id>` and this context:\n" +
	"\n" +
	"```json\n" +
	"{\n" +
	"  \"event\": \"reviewed\",\n" +
	"  \"task\": \"<id>\",\n" +
	"  \"verdict\": \"pass|fix|takeover\",\n" +
	"  \"round\": 1,\n" +
	"  \"findings\": [\n" +
	"    {\"sev\": \"high|med|low\", \"miss\": \"X1..X8\", \"in_brief\": true, \"summary\": \"The error path is not tested.\"}\n" +
	"  ],\n" +
	"  \"false_done\": false\n" +
	"}\n" +
	"```\n" +
	"\n" +
	"- `verdict`: `pass` means accepted as delivered, `fix` means sent back, and `takeover` means the lead finished it.\n" +
	"- `round`: 1 for the first review of the task, plus 1 for each later review.\n" +
	"- `in_brief`: true when the brief asked for the thing that was missed.\n" +
	"- `brief_changed` is optional. Set it to the id of the AMQ message that changed the brief only for a `fix` round caused solely by that change, with no findings and `false_done` false. The referenced message must exist in the board's retained history, carry the same task tag in the same message scope, and be sent after the later of the delivery message's send time and the time of the previous review of a different round, and before the current review. A delivery message, whether typed or a legacy `handoff` or `review_request`, is never a valid reference. Every ordinary `task:` label on the reference must name the same task. A message outside retained history, a message sent by any seat with a delivery processed before the review, or any other failed check makes the round ordinary rework. For a verified reference, the board does not add a coder rework round, counts the mark in `brief_changed_rounds` on settled tasks, and keeps the task awaiting review until a later pass.\n" +
	"- `false_done`: true when the worker said done but the commit is missing, CI is red, or the work does not run.\n" +
	"- `summary` is optional plain-language evidence for the owner: one trimmed,\n" +
	"  non-blank line, at most 120 Unicode code points. Say what the finding\n" +
	"  missed. Do not include file paths, code, diffs, or backtick code markup.\n" +
	"  Absolute Unix, home-relative, and Windows drive-letter path tokens are\n" +
	"  refused. Before writing\n" +
	"  it, replace control and bidi formatting characters with ordinary spaces\n" +
	"  and remove outer whitespace. The text must be valid UTF-8, with no control\n" +
	"  or bidi formatting characters remaining. Omit the member if you cannot\n" +
	"  provide an accurate summary; older events without it remain valid.\n" +
	"- An empty findings list with verdict `pass` is the normal good case.\n" +
	"\n" +
	"Miss types, one per finding:\n" +
	"\n" +
	"| Code | Meaning |\n" +
	"| --- | --- |\n" +
	"| X1 | Tests missing or weak |\n" +
	"| X2 | Edge or error path missed |\n" +
	"| X3 | A requirement in the brief ignored |\n" +
	"| X4 | Changed what was not asked |\n" +
	"| X5 | False claim |\n" +
	"| X6 | Security or guard gap |\n" +
	"| X7 | Quality-bar miss |\n" +
	"| X8 | Documentation not updated |\n" +
	"\n" +
	"A later fix for a bug that escaped a passed task may add `fix-of:<id>` to the existing message's labels, for example `--labels fix-of:<id>`.\n" +
	"Tag honestly: the numbers measure the models, not the agent.\n\n" +
	"For the independent `audited` event, nullable audit agreement, exact field rules and forward-compatible extra members, see [task quality events](../../amq-cli/references/message-format.md#task-quality-events)."

const teamLeadQualityBar = `- Idiomatic and best practice for the language, the framework and the repo. Follow the repo's existing patterns.
- Reuse first: an existing helper, module or library before new code.
- Generic: no hard-coded people, paths, hosts or one-project values.
- KISS and YAGNI: the smallest design that solves the real problem. No speculative options or layers.
- Structure: split into files, classes or modules when one unit does more than one job. Use a design pattern only
  where it removes real complexity.
- Tests: unit tests for the logic and an end-to-end test of the user-visible path. Each test must be able to fail for
  a real reason.
- Docs: update the README, docs and wiki pages the change affects, in the same change.
Quality is not optional: a change that misses one of these is not done.`

// linkTeamLaunchPhone shares a committed team's live seats without changing
// the public Apply result or making phone setup a launch dependency.
func linkTeamLaunchPhone(plan teamCreatePlan, applied launchapi.ApplyResultV1) {
	configured, err := mailboxsetup.Configured()
	if err != nil {
		log.Printf("team create: phone link session=%s reason=%q", plan.Request.Name, err)
		return
	}
	if !configured {
		return
	}
	identity, err := fsq.SnapshotDeliveryRoot(plan.SessionRoot)
	if err != nil {
		log.Printf("team create: phone link session=%s reason=%q", plan.Request.Name, err)
		return
	}
	root, err := fsq.OpenDeliveryRoot(plan.SessionRoot, identity)
	if err != nil {
		log.Printf("team create: phone link session=%s reason=%q", plan.Request.Name, err)
		return
	}
	defer func() { _ = root.Close() }()
	agents := make(map[string]internallaunch.ProjectAgentConfig, len(plan.Fleet.Agents))
	for _, agent := range plan.Fleet.Agents {
		agents[agent.Handle] = agent
	}
	seats := make([]mailboxsetup.Seat, 0, len(applied.Observations))
	for _, observation := range applied.Observations {
		agent, ok := agents[observation.Handle]
		if !observation.Runnable || observation.ReasonCode != "" || !ok {
			continue
		}
		conversationID := ""
		conversation, loadErr := internallaunch.LoadConversation(root, observation.Handle)
		switch {
		case loadErr == nil:
			conversationID = conversation.Identity.ID
		case !errors.Is(loadErr, os.ErrNotExist):
			log.Printf("team create: phone link session=%s seat=%s conversation=%q", plan.Request.Name, observation.Handle, loadErr)
		}
		provider, _ := internallaunch.ManagedProvider(agent.Adapter)
		seat := mailboxsetup.NewSeat(observation.Handle, internallaunch.HarnessForProvider(provider), conversationID, agent.Cwd, agent.Env)
		seat.ReplaceExisting = conversationID == "" && observation.StartMode == internallaunch.StartModeFresh
		seats = append(seats, seat)
	}
	for handle, link := range mailboxsetup.Link(root, seats) {
		if link.State == mailboxsetup.StateUnavailable {
			log.Printf("team create: phone link session=%s seat=%s state=unavailable reason=%q", plan.Request.Name, handle, link.Reason)
		}
	}
}

func teamLeadBrief(request board.TeamCreateRequest, coordinator board.TeamCoordinator) (string, error) {
	brief := request.Mission + "\n\n"
	var consultantHandles []string
	if request.SchemaVersion == 2 {
		allocations, err := allocateTeamCreateSeats(request)
		if err != nil {
			return "", err
		}
		for _, allocation := range allocations {
			if allocation.Seat.Type == "consultant" {
				consultantHandles = append(consultantHandles, allocation.Handle)
			}
		}
	}
	if len(consultantHandles) != 0 {
		brief += "Consultants: " + strings.Join(consultantHandles, ", ") + ". Send them design questions over AMQ. Do not assign implementation work or file edits. Treat their answers as advice, not approvals.\n\n"
	}
	if coordinator.Routed() {
		target := "--session " + coordinator.Session
		brief += "Team operating rule:\n"
		brief += "When the owner writes directly to you with an instruction, decision, approval, or standing order, relay his exact words upward to your coordinator.\n"
		brief += "Replace only the placeholder line with his exact words. The quoted heredoc keeps dollar signs, quotes, and backticks literal. If his words contain a line exactly AMQ_OWNER_WORDS, choose a different quoted delimiter that does not occur in the text.\n"
		brief += fmt.Sprintf("amq send --to %s %s --kind event --notify passive --body - <<'AMQ_OWNER_WORDS'\nOWNER SAID: <the owner's exact words>\nAMQ_OWNER_WORDS\n", coordinator.Handle, target)
		brief += "Preserve OWNER SAID. Do not forward questions, status checks or chat. When unsure, forward. Keep passive delivery unless his words ask for immediate action. Wake the coordinator only for an act-now request.\n\n"
	} else {
		brief += "No coordinator was present when this team was created. No upward relay command was included.\n\n"
	}
	return brief + "Engineering quality bar (every change):\n" + teamLeadQualityBar + "\n\nTask tags:\n" + teamLeadTagRule, nil
}

func committedTeamRecord(plan teamCreatePlan, coordinator string) (team.Record, error) {
	root := plan.Repository.ProjectRoot
	var allocations []teamCreateSeatAllocation
	if plan.Request.SchemaVersion == 2 {
		var err error
		allocations, err = allocateTeamCreateSeats(plan.Request)
		if err != nil {
			return team.Record{}, err
		}
		if len(plan.Fleet.Agents) != len(allocations) {
			return team.Record{}, errors.New("team record does not match the allocated fleet")
		}
	}
	lead := plan.Fleet.Agents[0]
	record := team.Record{Schema: team.SchemaVersion, Name: plan.Request.Name, Repo: root, Session: plan.Request.Name, State: "open",
		SubjectDigest: plan.SubjectDigest, Coordinator: coordinator, CreatedUTC: plan.Created.UTC().Format(time.RFC3339),
		Lead: team.Seat{Handle: lead.Handle, Program: lead.Command[0], Model: lead.Command[2], Worktree: root}, Coders: []team.Seat{}}
	if plan.Request.SchemaVersion != 2 {
		for _, coder := range plan.Fleet.Agents[1:] {
			record.Coders = append(record.Coders, team.Seat{Handle: coder.Handle, Program: coder.Command[0], Model: coder.Command[2],
				Worktree: filepath.Join(root, filepath.FromSlash(coder.Worktree.Path))})
		}
		return record, nil
	}
	for i, allocation := range allocations[1:] {
		agent := plan.Fleet.Agents[i+1]
		if agent.Handle != allocation.Handle || (allocation.Seat.Type == "consultant") != (agent.LaunchRole == "consultant") {
			return team.Record{}, errors.New("team record does not match the allocated fleet")
		}
		seat := team.Seat{Handle: agent.Handle, Program: agent.Command[0], Model: agent.Command[2], Worktree: root}
		if allocation.Seat.Type == "consultant" {
			seat.Role = "consultant"
		} else {
			seat.Worktree = filepath.Join(root, filepath.FromSlash(agent.Worktree.Path))
		}
		record.Coders = append(record.Coders, seat)
	}
	return record, nil
}

func runTeamMission(ctx context.Context, store board.Store, env board.Env, record board.OwnerActionRecord, q board.AnswerRequest, plan teamCreatePlan, operations teamCreateOperations) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name}
	if record.State == teamCompensating {
		return undoTeamLaunch(ctx, store, env, record, q, plan, operations, record.Result.Reason)
	}
	if record.State == teamApplied && operations.beforeMission != nil {
		operations.beforeMission()
	}
	child, err := teamChildEnvironment(ctx, store, env, plan)
	if err != nil {
		return teamIndeterminate(result, store, plan.Request, teamApplied, "launch is committed but the authenticated team session cannot be verified", err)
	}
	lead := plan.Request.Name + "-lead"
	if record.State == teamApplied {
		declarations := roster.For(plan.SessionRoot, store.BaseRoot)
		if declarations.Err() != nil {
			return teamIndeterminate(result, store, plan.Request, teamApplied, "launch is committed but the real child roster cannot be read; inspect setup and launch before sending Mission", declarations.Err())
		}
		if !declarations.AnyPresent() || !declarations.Declares(lead) {
			return undoTeamLaunch(ctx, store, env, record, q, plan, operations, "the team lead is absent from the real child roster")
		}
		if !teamHubUnchanged(plan, store) {
			return teamIndeterminate(result, store, plan.Request, teamApplied, "launch is committed but the hub roster changed; inspect the session before sending Mission", nil)
		}
		if err := teamSaveProgress(store, q, teamApplied, teamMissionSending, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamApplied, "launch is committed but Mission could not be authorized for delivery", err)
		}
		request, err := board.DecodeTeamCreatePayload(q.Payload)
		if err != nil {
			return teamIndeterminate(result, store, plan.Request, teamApplied, "Mission could not be reconstructed from the immutable action", err)
		}
		missionCtx := ctx
		if operations.expectedTrust == nil {
			missionCtx = context.WithoutCancel(ctx)
		}
		sendCtx, cancel := context.WithTimeout(missionCtx, answerTimeout)
		defer cancel()
		if operations.exec == nil {
			operations.exec = execPinnedOwnerAMQ
		}
		brief, err := teamLeadBrief(request, plan.Coordinator)
		if err != nil {
			return teamIndeterminate(result, store, plan.Request, teamApplied, "Mission could not be prepared; no message was sent", err)
		}
		sent := deliverOwnerMessageWithExec(sendCtx, child, plan.SessionRoot, plan.Request.Name, lead, "todo", brief, operations.exec)
		if sent.ID == "" || sent.Thread == "" || sent.Reason != "" {
			result.CheckThread = sent.CheckThread
			if result.CheckThread == "" {
				result.CheckThread = ownerSendThreadCommand(plan.SessionRoot, plan.Request.Name, ownerSendRequestThread(board.AnswerRequest{Handle: lead}))
			}
			reason := sent.Reason
			if reason == "" {
				reason = "Mission returned no confirmed message ID"
			}
			return teamIndeterminate(result, store, plan.Request, teamMissionSending, "Mission delivery result is unknown; inspect the thread and board log before retrying", errors.New(reason))
		}
		plan.Mission = board.AnswerResult{ActionID: q.ActionID, Session: plan.Request.Name, ID: sent.ID, Thread: sent.Thread, Recipient: lead, DialogHooks: plan.Mission.DialogHooks}
		if err := teamSaveProgress(store, q, teamMissionSending, teamMissionSent, result, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamMissionSending, "Mission committed but its result could not be saved; inspect the exact outbox before completion", err)
		}
		record.State = teamMissionSent
	}
	if (record.State != teamMissionSent && record.State != teamStarting) || plan.Mission.ID == "" || plan.Mission.Thread == "" || plan.Mission.Recipient != plan.Request.Name+"-lead" {
		return teamIndeterminate(result, store, plan.Request, teamMissionSent, "the saved Mission result is invalid; inspect the exact outbox before completion", nil)
	}
	coordinator := ""
	if record.TeamRequest != nil {
		coordinator = record.TeamRequest.Requester.Handle
	}
	teamRecord, err := committedTeamRecord(plan, coordinator)
	if err == nil {
		err = team.EnsureRecord(store.BaseRoot, teamRecord)
	}
	if err != nil {
		return teamIndeterminate(result, store, plan.Request, teamMissionSent, "Mission was sent but the Team record could not be written; do not resend it", err)
	}
	if record.State != teamStarting {
		plan.Mission.Outcome, plan.Mission.OK, plan.Mission.Reason = "starting", false, "Team "+plan.Request.Name+" is starting."
		if err := teamSaveProgress(store, q, teamMissionSent, teamStarting, plan.Mission, plan); err != nil {
			return teamIndeterminate(result, store, plan.Request, teamMissionSent, "The Team record was written but startup could not be saved. Do not resend Mission", err)
		}
		record.State = teamStarting
	}
	if operations.exec == nil {
		operations.exec = execPinnedOwnerAMQ
	}
	return checkTeamStartup(ctx, store, env, record, q, plan, operations, child)
}
