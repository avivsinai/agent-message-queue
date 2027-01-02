package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"golang.org/x/term"
)

const (
	setupConfigPath      = ".amq/launch.json"
	setupLocalConfigPath = ".amq/launch.local.json"
	setupAmqrcPath       = ".amqrc"
	// setupCoordinator is the handle and the role of the --coordinator seat.
	setupCoordinator         = "coordinator"
	setupCoordinatorRolePath = ".amq/roles/" + setupCoordinator + ".json"
)

type setupChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

type setupPreview struct {
	Digest             string                      `json:"digest"`
	ProjectRoot        string                      `json:"project_root"`
	QueueRoot          string                      `json:"queue_root"`
	DefaultSession     string                      `json:"default_session"`
	Agents             []launch.ProjectAgentConfig `json:"agents"`
	Authority          []string                    `json:"authority,omitempty"`
	External           []string                    `json:"external,omitempty"`
	Roles              []launch.RoleSource         `json:"roles,omitempty"`
	Layout             launch.LayoutIntent         `json:"layout"`
	Named              *bool                       `json:"named"`
	RecoverExitedSeats bool                        `json:"recover_exited_seats"`
	LauncherPreference []string                    `json:"launcher_preference"`
	AvailableLaunchers []string                    `json:"available_launchers"`
	Changes            []setupChange               `json:"changes"`
}

type setupResult struct {
	Status      string             `json:"status"`
	Preview     setupPreview       `json:"preview"`
	Written     []string           `json:"written"`
	DialogHooks []dialogHookNotice `json:"dialog_hooks,omitempty"`
	// Board says whether a coordinator setup made the board, and the next step.
	Board string `json:"board,omitempty"`
}

type setupConfigRefusalError struct {
	Handle  string
	Adapter string
	Err     error
}

func (e *setupConfigRefusalError) Error() string {
	return fmt.Sprintf("refused committed configuration for agent %q through adapter %q: %v", e.Handle, e.Adapter, e.Err)
}

func (e *setupConfigRefusalError) Unwrap() error { return e.Err }

type setupState struct {
	projectRoot   string
	queueRoot     string
	projectConfig launch.ProjectConfig
	roles         []launch.RoleSource
	localConfig   launch.LocalConfig
	projectData   []byte
	localData     []byte
	amqrcData     []byte
	gitignoreData []byte
	roleData      []byte // the coordinator role file that setup writes, or nil
	coordinator   bool   // the first seat is the --coordinator seat
	// boardDir is the board folder of a coordinator setup whose queue has no
	// board, else empty. newQueue marks a queue root that this setup makes, so
	// it never had a board.
	boardDir string
	newQueue bool
	// declarationAtStart is .amq/launch.json as setup first read it, nil when
	// there was none, and canonicalAtStart is its canonical form.
	declarationAtStart []byte
	canonicalAtStart   []byte
	// amqrcAtStart is the project's .amqrc before setup asked its questions,
	// nil when there was none.
	amqrcAtStart []byte
	// rosterAtStart is the queue's config.json before setup looked for
	// harnesses and asked its questions, nil when there was none.
	rosterAtStart     []byte
	baseConfig        config.Config
	baseConfigData    []byte
	unionConfigData   []byte
	needsProvision    bool
	sessionRootDirect bool
	changes           []setupChange
	available         []string
	noGitignore       bool
}

func defaultSetupHarnessAdapters() []launch.HarnessAdapter {
	return []launch.HarnessAdapter{
		launch.NewClaudeAdapter(launch.ClaudeProvider),
		launch.NewCodexAdapter(launch.CodexProvider),
		launch.NewCursorAdapter(setupCursorCommand()),
		launch.NewGrokAdapter(launch.GrokProvider),
		launch.NewPiAdapter(launch.PiProvider),
		launch.NewAgyAdapter(launch.AgyProvider),
		launch.NewOpenCodeAdapter(launchAMQPath()),
	}
}

var (
	setupHarnessAdapters = defaultSetupHarnessAdapters
	setupLookPath        = exec.LookPath
	setupCmuxAvailable   = func() bool {
		return launch.NewCmuxBackend("").Detect().Available
	}
	setupGhosttyAvailable = func() bool {
		return launch.NewGhosttyBackend().Detect().Available
	}
	// setupBoardInit makes the board of the project in the current folder.
	setupBoardInit    = runSetupBoardInit
	setupRexAvailable = func() bool {
		return launch.NewRexBackend("").Detect().Available
	}
	setupIsTerminal = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd()))
	}
	// setupCommitStepHook is a fault-injection seam. Production leaves it nil.
	setupCommitStepHook func(string) error
)

func setupCursorCommand() string {
	if _, err := setupLookPath("cursor-agent"); err == nil {
		return "cursor-agent"
	}
	return "agent"
}

func runSetup(args []string) (returnErr error) {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	rootFlag := fs.String("root", defaultCoopRoot, "Queue root written to .amqrc")
	externalFlag := fs.String("external", "", "Comma-separated mailbox handles that launch never opens")
	agentsFlag := fs.String("agents", "", "Comma-separated agents: an adapter (claude) or handle=adapter (reviewer=claude)")
	fleetFlag := fs.String("fleet", "", "Fleet file, in the format of .amq/launch.json, to check, preview, and write as this project's declaration")
	coordinatorFlag := fs.String("coordinator", "", "Harness of the one coordinator seat: --agents coordinator=<harness> --default-session office, with the role coordinator. Run it in a new, empty hub folder that holds no product code")
	modelFlag := fs.String("model", "", "Full model id for the --coordinator role file")
	sessionFlag := fs.String("default-session", "", "Default session name")
	launchersFlag := fs.String("launcher-preference", "", "Comma-separated launcher preference")
	layoutFlag := fs.String("layout", launch.LayoutColumns, "Advisory layout intent (columns or main)")
	noGitignoreFlag := fs.Bool("no-gitignore", false, "Do not modify .gitignore")
	previewFlag := fs.Bool("preview", false, "Preview changes without writing")
	applyFlag := fs.String("apply", "", "Apply only when the recomputed preview matches this digest")
	yesFlag := fs.Bool("y", false, "Accept the preview without prompting")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")
	projectRootFlag := fs.String("project-root", "", "Directory treated as the project root (writes .amqrc, .amq, and .gitignore there)")
	usage := usageWithFlags(fs, "amq setup [options]",
		"Configure this project after previewing every change.",
		"Detects Claude, Codex, Cursor, Grok, agy, pi, and OpenCode through their adapter capability probes.",
		"Launcher detection is probe-only; setup never calls a launcher backend.",
		"Setup reports missing dialog hooks for declared Claude, Codex, or Cursor seats in dialog_hooks. Setup never installs them.",
		"With --coordinator, an owner terminal also makes the board of a new queue; an agent session gets the command for the owner.",
		"When --root names a session root whose parent is .agent-mail or is named by an .amqrc ancestor, setup provisions it without appending the default session again.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	applyExplicit := flagWasVisited(fs, "apply")
	if *previewFlag && *yesFlag {
		return UsageError("--preview and -y are mutually exclusive")
	}
	if *previewFlag && applyExplicit {
		return UsageError("--preview and --apply are mutually exclusive")
	}
	if applyExplicit && *yesFlag {
		return UsageError("--apply and -y are mutually exclusive")
	}
	if applyExplicit && !validSetupDigest(*applyFlag) {
		return UsageError("--apply requires a sha256:<hex> digest")
	}
	nonInteractive := *previewFlag || applyExplicit || *yesFlag
	if *jsonFlag && !nonInteractive {
		return UsageError("--json requires --preview, --apply, or -y")
	}
	if !nonInteractive && !setupIsTerminal() {
		return UsageError("non-interactive setup requires -y")
	}
	fleetExplicit := flagWasVisited(fs, "fleet")
	if fleetExplicit && flagWasVisited(fs, "external") {
		return UsageError("--fleet and --external are mutually exclusive; set external in the fleet file")
	}
	if fleetExplicit && flagWasVisited(fs, "agents") {
		return UsageError("--fleet and --agents are mutually exclusive; fleet file %s supplies the agents", *fleetFlag)
	}
	coordinatorExplicit := flagWasVisited(fs, "coordinator")
	if coordinatorExplicit && (fleetExplicit || flagWasVisited(fs, "agents")) {
		return UsageError("--coordinator, --agents and --fleet are mutually exclusive; --coordinator declares the coordinator seat")
	}
	for name, value := range map[string]string{"--coordinator": *coordinatorFlag, "--model": *modelFlag} {
		if strings.ContainsFunc(value, format.IsControl) {
			return UsageError("%s must not hold control characters", name)
		}
	}
	if coordinatorExplicit && (*coordinatorFlag == "" || strings.ContainsAny(*coordinatorFlag, ", =")) {
		return UsageError("--coordinator names one harness, for example claude")
	}
	if flagWasVisited(fs, "model") && !coordinatorExplicit {
		return UsageError("--model requires --coordinator")
	}
	agents, agentsExplicit := *agentsFlag, flagWasVisited(fs, "agents")
	session, sessionExplicit := *sessionFlag, flagWasVisited(fs, "default-session")
	if coordinatorExplicit {
		agents, agentsExplicit = setupCoordinator+"="+*coordinatorFlag, true
		if !sessionExplicit {
			session, sessionExplicit = "office", true
		}
	}
	if fleetExplicit && flagWasVisited(fs, "layout") {
		return UsageError("--fleet and --layout are mutually exclusive; fleet file %s supplies the layout", *fleetFlag)
	}
	if err := launch.ValidateLayoutIntent(*layoutFlag); err != nil {
		return UsageError("%v", err)
	}
	projectRootExplicit := flagWasVisited(fs, "project-root")
	if projectRootExplicit && strings.TrimSpace(*projectRootFlag) == "" {
		return UsageError("--project-root must not be blank")
	}
	// The fleet file is read here, in the caller's directory and with the path
	// as given, so the operating system resolves it as it does for the caller;
	// setup may enter the project root below.
	var fleetData []byte
	if fleetExplicit {
		data, readErr := readSetupFleet(*fleetFlag)
		if readErr != nil {
			return readErr
		}
		fleetData = data
	}

	originalCWD, err := os.Getwd()
	if err != nil {
		return err
	}
	// An existing explicit project config in cwd is authority: a nested
	// directory that already owns .amq/launch.json is the project root without
	// --project-root, so upward base discovery cannot redirect writes into a
	// parent repo's live base root.
	cwdOwnsProjectConfig := projectConfigExistsInDir(originalCWD)
	projectRoot := originalCWD
	if projectRootExplicit {
		resolved, resolveErr := resolveSetupProjectRoot(*projectRootFlag, originalCWD)
		if resolveErr != nil {
			return resolveErr
		}
		projectRoot = resolved
	} else if !cwdOwnsProjectConfig {
		// Without an explicit root or a local config, preserve the v0.61
		// behavior: a Git worktree top is the project root, and a plain Git
		// repo without a worktree refuses.
		if top, worktree := gitWorktreeTopFromCWD(); worktree {
			projectRoot = top
		} else if boundary, insideGit := gitWorktreeRootFromCWD(); insideGit {
			return noEligibleRootInGitError(boundary)
		}
	}
	if !sameTreeIdentity(originalCWD, projectRoot) {
		if err := os.Chdir(projectRoot); err != nil {
			return fmt.Errorf("enter project root %q: %w", projectRoot, err)
		}
		resetAmqrcCache()
		defer func() {
			if err := os.Chdir(originalCWD); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("restore working directory %q: %w", originalCWD, err))
			}
			resetAmqrcCache()
		}()
	}

	var input *bufio.Reader
	if !nonInteractive {
		input = bufio.NewReader(os.Stdin)
	}
	state, err := buildSetupState(setupOptions{
		projectRoot: projectRoot, projectRootExplicit: projectRootExplicit || cwdOwnsProjectConfig,
		root: *rootFlag, rootExplicit: flagWasVisited(fs, "root"),
		external: *externalFlag, externalExplicit: flagWasVisited(fs, "external"),
		agents: agents, agentsExplicit: agentsExplicit,
		coordinator: *coordinatorFlag, model: *modelFlag,
		fleet: *fleetFlag, fleetData: fleetData, fleetExplicit: fleetExplicit,
		defaultSession: session, sessionExplicit: sessionExplicit,
		launchers: *launchersFlag, launchersExplicit: flagWasVisited(fs, "launcher-preference"),
		layout: *layoutFlag, noGitignore: *noGitignoreFlag, nonInteractive: nonInteractive, input: input,
	})
	if err != nil {
		return err
	}
	preview, err := state.preview()
	if err != nil {
		return err
	}
	dialogHooks := dialogHookNotices(preview.Agents)
	if !*jsonFlag {
		if err := printSetupPreview(preview); err != nil {
			return err
		}
	}
	if *previewFlag {
		if *jsonFlag {
			return writeJSON(os.Stdout, setupResult{Status: "preview", Preview: preview, Written: []string{}, DialogHooks: dialogHooks})
		}
		return printDialogHookNotices(dialogHooks)
	}
	if applyExplicit && *applyFlag != preview.Digest {
		return ActionRequiredError("setup approval digest mismatch: approved %s, recomputed %s", *applyFlag, preview.Digest)
	}
	if !nonInteractive {
		confirmed, err := setupConfirm(input, "Create this setup?")
		if err != nil {
			return err
		}
		if !confirmed {
			return writeStdoutLine("Aborted.")
		}
	}
	// setup takes admission before its first write to the queue root.
	admission, admitErr := admitZapGate(state.queueRoot)
	if admitErr != nil {
		return admitErr
	}
	defer admission.Release()
	written, err := commitSetup(state)
	if err != nil {
		return err
	}
	// The board companion runs amq commands that take their own admission.
	admission.Release()
	boardNote := setupBoard(state)
	status := "configured"
	if len(written) == 0 {
		status = "unchanged"
	}
	result := setupResult{Status: status, Preview: preview, Written: written, DialogHooks: dialogHooks, Board: boardNote}
	if *jsonFlag {
		return writeJSON(os.Stdout, result)
	}
	line := fmt.Sprintf("Setup committed (%d step(s)).", len(written))
	if status == "unchanged" {
		line = "Setup already matches; no writes performed."
	}
	if err := writeStdoutLine(line); err != nil {
		return err
	}
	if err := printDialogHookNotices(dialogHooks); err != nil {
		return err
	}
	if boardNote != "" {
		if err := writeStdoutLine(boardNote); err != nil {
			return err
		}
	}
	if coordinatorExplicit {
		return writeStdout("Start the coordinator in an owner terminal:\n  amq launch --session %s\n", preview.DefaultSession)
	}
	return nil
}

// setupCoordinatorInput is the first input of a new coordinator and of each
// resume. The rules themselves live only in the skill.
const setupCoordinatorInput = `You are the coordinator of this AMQ hub. Load the amq-lead skill and follow its section "Coordinator team lifecycle".`

// coordinatorRoleFile returns the role file for command. It leaves out each
// input that the harness of the command does not take.
func coordinatorRoleFile(command []string) ([]byte, error) {
	type roleInput struct {
		Kind   launch.InitialInputKind `json:"kind"`
		Value  string                  `json:"value"`
		SHA256 string                  `json:"sha256"`
	}
	role := struct {
		Schema       int        `json:"schema"`
		Command      []string   `json:"command"`
		InitialInput *roleInput `json:"initial_input,omitempty"`
		ResumeInput  *roleInput `json:"resume_input,omitempty"`
	}{Schema: launch.RoleSchema, Command: command}
	provider, err := launch.ManagedProvider(command[0])
	if err != nil {
		return nil, err
	}
	input := &roleInput{Kind: launch.InitialInputArgument, Value: setupCoordinatorInput,
		SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(setupCoordinatorInput)))}
	if slices.Contains(launch.ProviderStaticInputCapabilities(provider).InitialInputKinds, launch.InitialInputArgument) {
		role.InitialInput = input
	}
	// The declaration takes resume_input only under a built-in harness name,
	// not under a user alias of pi.
	if launch.SupportsResumeInput(launch.ProviderForExecutable(command[0])) {
		role.ResumeInput = input
	}
	data, err := json.Marshal(role)
	return append(data, '\n'), err
}

const setupBoardInitCommand = "amq-board sync --init"

// setupBoard makes the board of a new coordinator hub, so the coordinator can
// request the first team, and returns what setup says about it. Only the
// owner makes a board here, and only for a queue that this setup made: no
// record shows that an older queue never had one. In every other case the
// setup stands, and the note gives the reason and the owner's command.
func setupBoard(state setupState) string {
	if state.boardDir == "" {
		return ""
	}
	next := "To make it, run in " + state.projectRoot + ", in a terminal that runs no agent:\n  " + setupBoardInitCommand
	if !state.newQueue {
		return "Board: none. If this queue had a board, restore " + state.boardDir + " instead. " + next
	}
	if err := guardOwnerProofWrite(os.Getenv(envRoot), reservedHumanHandle); err != nil {
		return "Board: none; only the owner makes the first one. " + next
	}
	steps, err := setupBoardInit()
	if err == nil {
		return strings.TrimSpace("Board: made.\n" + steps)
	}
	if _, statErr := os.Lstat(state.boardDir); statErr == nil {
		return fmt.Sprintf("Board: made, but its first update failed: %v. Fix the cause, then run: amq-board sync", err)
	}
	return fmt.Sprintf("Board: none: %v. %s", err, next)
}

// runSetupBoardInit runs the init of the matching board companion and returns
// the next steps that it prints.
func runSetupBoardInit() (string, error) {
	path, err := findTeamBoardCompanion()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := validateTeamBoardCompanionVersion(ctx, path); err != nil {
		return "", err
	}
	// The sync bounds each of its own reads. Killing it could leave a board
	// that needs recovery, so it has no time limit here.
	command := exec.Command(path, "sync", "--init")
	command.Stderr = os.Stderr
	steps, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", setupBoardInitCommand, err)
	}
	return string(steps), nil
}

type setupOptions struct {
	external                           string
	externalExplicit                   bool
	projectRoot                        string
	root, agents, defaultSession       string
	launchers, layout, fleet           string
	rootExplicit, agentsExplicit       bool
	fleetExplicit                      bool
	fleetData                          []byte
	coordinator, model                 string
	sessionExplicit, launchersExplicit bool
	projectRootExplicit                bool
	noGitignore, nonInteractive        bool
	input                              *bufio.Reader
}

func buildSetupState(options setupOptions) (setupState, error) {
	if err := validateSetupConfigDirectory(); err != nil {
		return setupState{}, err
	}
	existingProject, existingProjectData, projectExists, err := loadOptionalProjectConfig(options.projectRoot, setupConfigPath)
	if err != nil {
		return setupState{}, err
	}
	existingLocal, existingLocalData, localExists, err := loadOptionalLocalConfig(setupLocalConfigPath)
	if err != nil {
		return setupState{}, err
	}
	// A fleet file is a whole declaration: it supplies the agents and the
	// default session that a first setup otherwise needs as flags.
	if !projectExists && options.nonInteractive && (!options.launchersExplicit ||
		!options.fleetExplicit && (!options.agentsExplicit || !options.sessionExplicit)) {
		return setupState{}, UsageError("first non-interactive setup requires explicit --agents, --default-session, and --launcher-preference, or --fleet or --coordinator with --launcher-preference")
	}
	var fleet launch.ProjectConfig
	if options.fleetExplicit {
		// The fleet's seats resolve their roles as the project's declaration
		// does.
		if fleet, err = parseSetupFleet(options.fleet, options.fleetData, options.projectRoot); err != nil {
			return setupState{}, err
		}
	}

	// This read comes before setupRoot, so a file that appears between the two
	// is a change. setupRoot names the cause of a file that cannot be used.
	amqrcAtStart, _, amqrcErr := readOptionalRegular(setupAmqrcPath)
	root, amqrcData, amqrcExists, err := setupRoot(options.root, options.rootExplicit, options.projectRoot, options.projectRootExplicit)
	if err != nil {
		return setupState{}, err
	}
	if amqrcErr != nil {
		return setupState{}, amqrcErr
	}
	// An agent that registers after this read is new to setup and is kept. The
	// read therefore comes before the harness probes and the questions.
	rosterAtStart, _, err := readOptionalRegular(filepath.Join(root, "meta", "config.json"))
	if err != nil {
		return setupState{}, err
	}
	dispatchLead := ""
	if amqrcExists {
		var selected amqrc
		if err := json.Unmarshal(amqrcData, &selected); err != nil {
			return setupState{}, err
		}
		if selected.Dispatch != nil {
			dispatchLead = selected.Dispatch.Lead
		}
	}
	roles, err := launch.ListRoles(options.projectRoot)
	if err != nil {
		return setupState{}, err
	}
	adapters := setupHarnessAdapters()
	// Taken before DeclaredAgents leaves out the consultant seats.
	handlesAtStart := projectRosterHandles(existingProject)
	if projectExists {
		if err := validateSetupCommittedConfig(existingProject, options.projectRoot, adapters); err != nil {
			return setupState{}, err
		}
		existingProject.Agents, err = existingProject.DeclaredAgents()
		if err != nil {
			return setupState{}, err
		}
	}
	if options.fleetExplicit {
		if err := validateSetupCommittedConfig(fleet, options.projectRoot, adapters); err != nil {
			return setupState{}, fmt.Errorf("fleet file %s: %w", options.fleet, err)
		}
		fleet.Agents, err = fleet.DeclaredAgents()
		if err != nil {
			return setupState{}, fmt.Errorf("fleet file %s: %w", options.fleet, err)
		}
	}
	capabilities, err := detectSetupAgents(adapters, options.projectRoot)
	if err != nil {
		return setupState{}, err
	}
	var agents []launch.ProjectAgentConfig
	var defaultSession string
	if options.fleetExplicit {
		// The fleet file is the complete declaration: its seats replace the
		// project's in the file's order, and only --default-session replaces
		// one of its fields.
		agents = append(agents, fleet.Agents...)
		options.layout = fleet.Layout.Type
		defaultSession = fleet.DefaultSession
		if options.sessionExplicit {
			defaultSession = strings.TrimSpace(options.defaultSession)
			err = validateSessionName(defaultSession)
		}
	} else {
		if agents, err = chooseSetupAgents(options, capabilities, existingProject, projectExists); err != nil {
			return setupState{}, err
		}
		defaultSession, err = chooseSetupSession(options, existingProject, projectExists)
	}
	if err != nil {
		return setupState{}, err
	}
	var roleData []byte
	if options.coordinator != "" {
		// Without a coordinator role file in the project or the user's roles,
		// setup writes the project's: the harness command and --model.
		agents[0].Role = setupCoordinator
		if !slices.ContainsFunc(roles, func(role launch.RoleSource) bool { return role.Name == setupCoordinator }) {
			// A role path that the role list skips, like a folder, is not replaced.
			if _, err := os.Lstat(setupCoordinatorRolePath); !errors.Is(err, os.ErrNotExist) {
				return setupState{}, ActionRequiredError("%s is not a role file that setup can read; setup does not replace it: remove it, then run setup again", filepath.Join(options.projectRoot, setupCoordinatorRolePath))
			}
			command := agents[0].Command[:1]
			if options.model != "" {
				command = append(slices.Clone(command), "--model", options.model)
			}
			if roleData, err = coordinatorRoleFile(command); err != nil {
				return setupState{}, err
			}
		}
	}
	availableLaunchers := detectSetupLaunchers()
	launcherPreference, err := chooseSetupLaunchers(options, availableLaunchers, existingLocal, localExists)
	if err != nil {
		return setupState{}, err
	}

	projectConfig := launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: defaultSession, Agents: agents,
		RecoverExitedSeats: true,
		Layout:             launch.LayoutIntent{Type: options.layout},
	}
	if options.fleetExplicit {
		projectConfig.Layout = fleet.Layout
		projectConfig.External = fleet.External
		projectConfig.Named = fleet.Named
		projectConfig.RecoverExitedSeats = fleet.RecoverExitedSeats
		projectConfig.Consultants = fleet.Consultants
	} else if projectExists {
		projectConfig.Layout.Target = existingProject.Layout.Target
		projectConfig.External = existingProject.External
		projectConfig.Named = existingProject.Named
		projectConfig.RecoverExitedSeats = existingProject.RecoverExitedSeats
		projectConfig.Consultants = existingProject.Consultants
	}
	if options.externalExplicit {
		projectConfig.External = splitHandleList(options.external)
	}
	projectData, err := launch.MarshalProjectConfig(projectConfig)
	if err != nil {
		return setupState{}, err
	}
	projectConfig, err = launch.ParseProjectConfigWithRole(filepath.Join(options.projectRoot, setupConfigPath), projectData, setupCoordinator, roleData)
	if err != nil {
		return setupState{}, err
	}
	if options.coordinator != "" {
		// A role file that setup does not write is used as it is, so it must
		// run the given harness, and the given model if there is one: setting
		// that model in its command changes nothing.
		seat := projectConfig.Agents[0]
		harness := func(adapter string) string { return cmp.Or(launch.ProviderForExecutable(adapter), adapter) }
		withModel, err := launch.ProjectAgentWithModel(launch.ProjectAgentConfig{Adapter: seat.Adapter, Command: seat.Command, Env: seat.Env}, options.model)
		if err != nil || harness(seat.Adapter) != harness(options.coordinator) || !slices.Equal(withModel.Command, seat.Command) {
			return setupState{}, ActionRequiredError("role file %s runs %q, not the harness and model that --coordinator and --model give; setup does not change a role file: edit or remove it, or pass the harness and model that it runs, then run setup again",
				seat.RoleFile, seat.Command)
		}
		if err := validateSetupCommittedConfig(projectConfig, options.projectRoot, adapters); err != nil {
			return setupState{}, err
		}
	}
	var existingCanonical []byte
	if projectExists {
		if existingCanonical, err = launch.MarshalProjectConfig(existingProject); err != nil {
			return setupState{}, err
		}
		if bytes.Equal(projectData, existingCanonical) {
			projectData = existingProjectData
		}
	}
	if len(projectData) > setupMaxFileBytes {
		return setupState{}, fmt.Errorf("proposed %s is %d bytes, over the %d bytes that setup reads; make the declaration smaller",
			setupConfigPath, len(projectData), setupMaxFileBytes)
	}
	localConfig := launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: launcherPreference}
	localData, err := launch.MarshalLocalConfig(localConfig)
	if err != nil {
		return setupState{}, err
	}
	if localExists {
		existingCanonical, marshalErr := launch.MarshalLocalConfig(existingLocal)
		if marshalErr != nil {
			return setupState{}, marshalErr
		}
		if bytes.Equal(localData, existingCanonical) {
			localData = existingLocalData
		}
	}
	if !amqrcExists {
		value, marshalErr := json.MarshalIndent(amqrc{Root: root}, "", "  ")
		if marshalErr != nil {
			return setupState{}, marshalErr
		}
		amqrcData = append(value, '\n')
	}

	handles := projectRosterHandles(projectConfig)
	baseConfig, currentAgents, err := setupBaseConfig(rosterAtStart, projectConfig, dispatchLead)
	if err != nil {
		return setupState{}, err
	}
	var unionAgents []string
	unionAgents, baseConfig.Agents = setupRosterAgents(currentAgents, handles)
	baseConfigData, err := marshalSetupBaseConfig(baseConfig, rosterAtStart)
	if err != nil {
		return setupState{}, err
	}
	unionConfig := baseConfig
	unionConfig.Agents = unionAgents
	unionConfigData, err := marshalSetupCompatibleConfig(unionConfig, rosterAtStart)
	if err != nil {
		return setupState{}, err
	}

	gitignoreData, gitignoreChanged, err := setupGitignoreData(root, options.noGitignore)
	if err != nil {
		return setupState{}, err
	}
	sessionRootDirect := setupExistingSessionRoot(root, defaultSession)
	needsProvision, err := setupNeedsProvisioning(root, defaultSession, handles, sessionRootDirect)
	if err != nil {
		return setupState{}, err
	}
	state := setupState{
		projectRoot: options.projectRoot, queueRoot: root, projectConfig: projectConfig, roles: roles,
		localConfig: localConfig, projectData: projectData, localData: localData,
		amqrcData: amqrcData, gitignoreData: gitignoreData, roleData: roleData, coordinator: options.coordinator != "",
		declarationAtStart: existingProjectData, canonicalAtStart: existingCanonical,
		amqrcAtStart:  amqrcAtStart,
		rosterAtStart: rosterAtStart, baseConfig: baseConfig,
		baseConfigData: baseConfigData, unionConfigData: unionConfigData,
		needsProvision: needsProvision, sessionRootDirect: sessionRootDirect, available: availableLaunchers, noGitignore: options.noGitignore,
	}
	provisionPath := root
	if !sessionRootDirect {
		provisionPath = filepath.Join(root, defaultSession)
	}
	base := root
	if sessionRootDirect {
		base = filepath.Dir(root)
	}
	boardDir := filepath.Join(base, "extensions", "board")
	// The team commands and the board do not run on Windows.
	if state.coordinator && runtime.GOOS != "windows" {
		if _, err := os.Lstat(boardDir); errors.Is(err, os.ErrNotExist) {
			state.boardDir = absPath(boardDir)
			_, baseErr := os.Lstat(base)
			state.newQueue = errors.Is(baseErr, os.ErrNotExist)
		}
	}
	state.addChange(roleData != nil, setupCoordinatorRolePath, "write coordinator role")
	state.addChange(needsProvision, provisionPath, "ensure queue and roster mailboxes")
	state.addChange(!bytes.Equal(rosterAtStart, unionConfigData), filepath.Join(root, "meta", "config.json"), "update compatible roster")
	state.addChange(fileDiffers(setupConfigPath, projectData), setupConfigPath,
		setupRemovalAction("write project declaration", handlesAtStart, handles))
	state.addChange(!bytes.Equal(unionConfigData, baseConfigData), filepath.Join(root, "meta", "config.json"),
		setupRemovalAction("finalize roster", currentAgents, handles))
	state.addChange(fileDiffers(setupLocalConfigPath, localData), setupLocalConfigPath, "write local preferences")
	state.addChange(gitignoreChanged, ".gitignore", "append AMQ ignore entries")
	amqrcAction := "activate project root discovery"
	if !amqrcExists && amqrcAtStart != nil {
		amqrcAction = "replace the root of an ended team"
	}
	state.addChange(!amqrcExists, setupAmqrcPath, amqrcAction)
	state.addChange(state.newQueue, boardDir, "make the board (in an owner terminal only)")
	return state, nil
}

func (state *setupState) addChange(condition bool, path, action string) {
	if condition {
		state.changes = append(state.changes, setupChange{Path: path, Action: action})
	}
}

// setupRemovalAction adds to action each handle that a file lists now and does
// not list after setup, without the human handle, which needs no roster entry.
func setupRemovalAction(action string, listed, declared []string) string {
	declared = withReservedHumanHandle(declared)
	removed := slices.DeleteFunc(sortedUnion(listed, nil), func(handle string) bool { return slices.Contains(declared, handle) })
	if len(removed) == 0 {
		return action
	}
	return action + "; removes " + strings.Join(removed, ", ")
}

func (state setupState) preview() (setupPreview, error) {
	preview := setupPreview{
		ProjectRoot: state.projectRoot, QueueRoot: state.queueRoot,
		DefaultSession:     state.projectConfig.DefaultSession,
		Agents:             append([]launch.ProjectAgentConfig(nil), state.projectConfig.Agents...),
		External:           state.projectConfig.External,
		Roles:              append([]launch.RoleSource(nil), state.roles...),
		Layout:             state.projectConfig.Layout,
		Named:              state.projectConfig.Named,
		RecoverExitedSeats: state.projectConfig.RecoverExitedSeats,
		LauncherPreference: append([]string(nil), state.localConfig.LauncherPreference...),
		AvailableLaunchers: append([]string(nil), state.available...),
		Changes:            append(make([]setupChange, 0, len(state.changes)), state.changes...),
	}
	authorityAgents := slices.Clone(preview.Agents)
	for i := range authorityAgents {
		if authorityAgents[i].Adapter != "" {
			authorityAgents[i].Adapter = setupAdapterIdentity(authorityAgents[i].Adapter)
		}
		if len(authorityAgents[i].Command) == 0 || launch.IsACPHostProvider(authorityAgents[i].Adapter) {
			continue
		}
		provider := authorityAgents[i].Adapter
		if provider == "" {
			provider = authorityAgents[i].Command[0]
		}
		if launch.HarnessForProvider(provider) == harness.Other {
			resolved, err := launch.ManagedProvider(provider)
			if err != nil {
				return setupPreview{}, ActionRequiredError("authority for %s: %v", authorityAgents[i].Handle, err)
			}
			if resolved != "" {
				authorityAgents[i].Adapter = resolved
				provider = resolved
			}
		}
		if _, _, err := launch.PartitionStaticProviderArgs(provider, authorityAgents[i].Command[1:]); err != nil {
			return setupPreview{}, ActionRequiredError("authority for %s: %v", authorityAgents[i].Handle, err)
		}
	}
	preview.Authority = projectAuthorityLines(launch.ProjectConfig{Agents: authorityAgents})
	digest, err := setupPreviewDigest(preview)
	if err != nil {
		return setupPreview{}, err
	}
	preview.Digest = digest
	return preview, nil
}

func setupPreviewDigest(preview setupPreview) (string, error) {
	// Seat identity is launch evidence, not execution authority. Keep it out
	// of the approval digest while the preview itself carries it.
	digestAgents := slices.Clone(preview.Agents)
	for i := range digestAgents {
		digestAgents[i].LaunchRole = ""
	}
	canonical, err := json.Marshal(struct {
		Version            int                         `json:"version"`
		ProjectRoot        string                      `json:"project_root"`
		QueueRoot          string                      `json:"queue_root"`
		DefaultSession     string                      `json:"default_session"`
		Agents             []launch.ProjectAgentConfig `json:"agents"`
		External           []string                    `json:"external,omitempty"`
		Layout             launch.LayoutIntent         `json:"layout"`
		Named              *bool                       `json:"named"`
		RecoverExitedSeats bool                        `json:"recover_exited_seats"`
		LauncherPreference []string                    `json:"launcher_preference"`
		// Retain the empty v2 explanation slot so unrelated approved digests
		// remain valid after the preview field was removed.
		Explanations []string      `json:"explanations"`
		Changes      []setupChange `json:"changes"`
	}{
		Version: 2, ProjectRoot: preview.ProjectRoot, QueueRoot: preview.QueueRoot,
		DefaultSession: preview.DefaultSession, Agents: digestAgents, External: preview.External, Layout: preview.Layout,
		Named: preview.Named, RecoverExitedSeats: preview.RecoverExitedSeats,
		LauncherPreference: preview.LauncherPreference, Changes: preview.Changes,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return fmt.Sprintf("sha256:%x", sum), nil
}

func validSetupDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+sha256.Size*2 {
		return false
	}
	for _, char := range strings.TrimPrefix(value, "sha256:") {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func printSetupPreview(preview setupPreview) error {
	if err := writeStdout("Set up AMQ in %s\n\n", preview.ProjectRoot); err != nil {
		return err
	}
	if err := printAuthorityBlock(preview.Authority); err != nil {
		return err
	}
	if err := writeStdout("Agents:\n"); err != nil {
		return err
	}
	for _, agent := range preview.Agents {
		if err := writeStdout("  - %s: %s\n", agent.Handle, strings.Join(setupSeatFields(agent), ", ")); err != nil {
			return err
		}
	}
	if len(preview.External) > 0 {
		if err := writeStdout("External mailboxes (no launch): %s\n", strings.Join(preview.External, ", ")); err != nil {
			return err
		}
		if err := writeStdoutLine(launch.ClaudeJoinAdvice("", preview.External...)); err != nil {
			return err
		}
	}
	for _, role := range preview.Roles {
		if err := writeStdout("Role %s (%s): %s\n", role.Name, role.Scope, role.Path); err != nil {
			return err
		}
	}
	if err := writeStdout("Default session: %s\n", preview.DefaultSession); err != nil {
		return err
	}
	if err := writeStdout("Launcher preference: %s\n", strings.Join(preview.LauncherPreference, ", ")); err != nil {
		return err
	}
	named := "not set (true)"
	if preview.Named != nil {
		named = fmt.Sprint(*preview.Named)
	}
	layout := preview.Layout.Type
	if preview.Layout.Target != "" {
		layout += ", target " + preview.Layout.Target
	}
	if err := writeStdout("Queue root: %s\nLayout: %s\nNamed (project default): %s\nRecover exited seats: %t\n\nChanges:\n",
		preview.QueueRoot, layout, named, preview.RecoverExitedSeats); err != nil {
		return err
	}
	if len(preview.Changes) == 0 {
		if err := writeStdoutLine("  (none)"); err != nil {
			return err
		}
	} else {
		for _, change := range preview.Changes {
			if err := writeStdout("  - %s: %s\n", change.Path, change.Action); err != nil {
				return err
			}
		}
	}
	return writeStdout("\nApproval digest: %s\n", preview.Digest)
}

// setupSeatFields describes a seat with every field the JSON preview holds
// for it, so the text preview changes whenever the proposed seat does. A
// role seat also names the role file its fields were read from.
func setupSeatFields(agent launch.ProjectAgentConfig) []string {
	var fields []string
	if agent.Role != "" {
		fields = append(fields, fmt.Sprintf("role %s (%s)", agent.Role, agent.RoleFile))
	}
	fields = append(fields, "adapter "+agent.Adapter, fmt.Sprintf("command %q", agent.Command),
		fmt.Sprintf("resume_policy %s", agent.ResumePolicy))
	if agent.AdoptConversation != "" {
		fields = append(fields, "adopt_conversation "+agent.AdoptConversation)
	}
	if agent.Cwd != "" {
		fields = append(fields, fmt.Sprintf("cwd %q", agent.Cwd))
	}
	if agent.Named != nil {
		fields = append(fields, fmt.Sprintf("named %t", *agent.Named))
	}
	if len(agent.Env) > 0 {
		env := make([]string, 0, len(agent.Env))
		for key, value := range agent.Env {
			env = append(env, key+"="+value)
		}
		sort.Strings(env)
		fields = append(fields, fmt.Sprintf("env %q", env))
	}
	if agent.InitialInput != nil {
		fields = append(fields, fmt.Sprintf("initial_input %s %q (%s)", agent.InitialInput.Kind, agent.InitialInput.Value, agent.InitialInput.SHA256))
	}
	if agent.ResumeInput != nil {
		fields = append(fields, fmt.Sprintf("resume_input %s %q (%s)", agent.ResumeInput.Kind, agent.ResumeInput.Value, agent.ResumeInput.SHA256))
	}
	if agent.Wrapper != nil {
		fields = append(fields, fmt.Sprintf("wrapper %q", append([]string{agent.Wrapper.Executable}, agent.Wrapper.Args...)))
	}
	return fields
}

type setupCapabilityProber interface {
	SetupCapabilities(context.Context, string) launch.AdapterCapabilities
}

func detectSetupAgents(adapters []launch.HarnessAdapter, projectRoot string) ([]launch.AdapterCapabilities, error) {
	capabilities := make([]launch.AdapterCapabilities, 0, len(adapters))
	for _, adapter := range adapters {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var capability launch.AdapterCapabilities
		if prober, ok := adapter.(setupCapabilityProber); ok {
			capability = prober.SetupCapabilities(ctx, projectRoot)
		} else {
			capability = adapter.Capabilities(ctx)
		}
		cancel()
		if err := launch.ValidateAdapterCapabilities(adapter, capability); err != nil {
			return nil, err
		}
		capabilities = append(capabilities, capability)
	}
	sort.Slice(capabilities, func(i, j int) bool { return capabilities[i].Provider < capabilities[j].Provider })
	return capabilities, nil
}

func validateSetupCommittedConfig(cfg launch.ProjectConfig, projectRoot string, adapters []launch.HarnessAdapter) error {
	byName := make(map[string]launch.HarnessAdapter, len(adapters))
	for _, adapter := range adapters {
		byName[adapter.Name()] = adapter
		if adapter.Name() == launch.CursorProvider {
			byName["agent"] = adapter
			byName["agent.exe"] = adapter
			byName["cursor-agent.exe"] = adapter
		}
	}
	// An acp seat is written by hand, never detected; it still validates.
	byName[launch.ACPProvider] = launch.NewACPAdapter(launchAMQPath())
	if _, ok := byName[launch.OpenCodeProvider]; !ok {
		byName[launch.OpenCodeProvider] = launch.NewOpenCodeAdapter(launchAMQPath())
	}
	for _, agent := range cfg.Agents {
		adapter, ok := byName[agent.Adapter]
		if !ok {
			provider, err := launch.ManagedProvider(agent.Command[0])
			if err != nil {
				return err
			}
			switch provider {
			case launch.PiProvider:
				adapter, ok = launch.NewPiAdapter(agent.Command[0]), true
			case launch.AgyProvider:
				adapter, ok = launch.NewAgyAdapter(agent.Command[0]), true
			}
		}
		if !ok {
			return &setupConfigRefusalError{
				Handle: agent.Handle, Adapter: agent.Adapter,
				Err: fmt.Errorf("adapter is not supported by this AMQ build"),
			}
		}
		if err := launch.ValidateCommittedConfig(adapter, launch.CommittedConfigRequest{
			ProjectRoot: projectRoot,
			Cwd:         agent.Cwd,
			Args:        append([]string(nil), agent.Command[1:]...),
			EnvOverlay:  agent.Env,
		}); err != nil {
			return &setupConfigRefusalError{Handle: agent.Handle, Adapter: agent.Adapter, Err: err}
		}
	}
	return nil
}

func chooseSetupAgents(options setupOptions, detected []launch.AdapterCapabilities, existing launch.ProjectConfig, exists bool) ([]launch.ProjectAgentConfig, error) {
	available := make(map[string]launch.AdapterCapabilities, len(detected))
	probed := make(map[string]launch.AdapterCapabilities, len(detected))
	names := make([]string, 0, len(detected))
	for _, capability := range detected {
		probed[capability.Provider] = capability
		if capability.Available && capability.Fresh {
			available[capability.Provider] = capability
			names = append(names, capability.Provider)
		}
	}
	existingByHandle := make(map[string]launch.ProjectAgentConfig, len(existing.Agents))
	for _, agent := range existing.Agents {
		existingByHandle[agent.Handle] = agent
		if _, ok := available[agent.Handle]; !ok {
			names = append(names, agent.Handle)
		}
	}
	names = dedupeStrings(names)
	sort.Strings(names)
	var selected []setupAgentSelection
	switch {
	case options.agentsExplicit:
		var err error
		selected, err = parseSetupAgents(options.agents)
		if err != nil {
			return nil, err
		}
	case exists && options.nonInteractive:
		return append([]launch.ProjectAgentConfig(nil), existing.Agents...), nil
	case options.nonInteractive:
		for _, name := range names {
			selected = append(selected, setupAgentSelection{Handle: name, Adapter: name})
		}
	default:
		if len(names) == 0 {
			return nil, fmt.Errorf("no supported agent CLI detected")
		}
		defaultSelection := names
		if exists {
			defaultSelection = projectAgentHandles(existing.Agents)
		}
		line, err := setupPromptLine(options.input, "Agents (comma-separated)", strings.Join(defaultSelection, ","))
		if err != nil {
			return nil, err
		}
		selected, err = parseSetupAgents(line)
		if err != nil {
			return nil, err
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no supported agent CLI detected")
	}
	agents := make([]launch.ProjectAgentConfig, 0, len(selected))
	for _, selection := range selected {
		adapterName := setupAdapterIdentity(selection.Adapter)
		// An existing entry is kept byte-for-byte unless the selection names
		// a different adapter for its handle.
		if agent, ok := existingByHandle[selection.Handle]; ok && (!selection.Explicit || setupAdapterIdentity(agent.Adapter) == adapterName) {
			agents = append(agents, agent)
			continue
		}
		if _, ok := available[adapterName]; !ok {
			if capability, ok := probed[adapterName]; ok && capability.Reason != "" {
				program := selection.Adapter
				if adapterName == launch.CursorProvider {
					program = setupCursorCommand()
				}
				return nil, UsageError("agent %q is not available: %s (probed %s)", selection.Adapter, capability.Reason, program)
			}
			provider, err := launch.ManagedProvider(selection.Adapter)
			if err != nil {
				return nil, err
			}
			if provider != launch.PiProvider || launch.ProviderForExecutable(selection.Adapter) != "" {
				return nil, UsageError("agent %q is not available through a supported adapter probe", selection.Adapter)
			}
			if err := launch.ValidateExecutableContainment(selection.Adapter, options.projectRoot, provider); err != nil {
				return nil, err
			}
			if cap := launch.NewPiAdapter(selection.Adapter).Capabilities(context.Background()); !cap.Available {
				return nil, UsageError("agent %q: %s", selection.Adapter, cap.Reason)
			}
		}
		command := []string{selection.Adapter}
		resumePolicy := launch.ResumeEnabled
		switch adapterName {
		case launch.CursorProvider:
			command = []string{setupCursorCommand()}
		case launch.OpenCodeProvider:
			command = launch.DefaultOpenCodeCommand()
			resumePolicy = launch.ResumeFresh
		}
		agents = append(agents, launch.ProjectAgentConfig{
			Handle: selection.Handle, Adapter: adapterName, Command: command, ResumePolicy: resumePolicy,
		})
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].Handle < agents[j].Handle })
	return agents, nil
}

// setupAdapterIdentity returns the adapter that serves an adapter name, as
// stored or selected: every Cursor executable alias is the Cursor adapter.
func setupAdapterIdentity(adapter string) string {
	if adapter == harness.Cursor || launch.ProviderForExecutable(adapter) == launch.CursorProvider {
		return launch.CursorProvider
	}
	return adapter
}

// setupAgentSelection is one --agents entry. A bare name is both the handle
// and the adapter; handle=adapter names the agent apart from its harness.
type setupAgentSelection struct {
	Handle   string
	Adapter  string
	Explicit bool
}

// parseSetupAgents parses a comma-separated agent list sorted by handle. Only
// the handle reaches rosters and mailboxes; one handle maps to one adapter.
func parseSetupAgents(raw string) ([]setupAgentSelection, error) {
	byHandle := map[string]setupAgentSelection{}
	for _, part := range splitHandleList(raw) {
		handlePart, adapter, explicit := strings.Cut(part, "=")
		handle, err := normalizeHandle(handlePart)
		if err != nil {
			return nil, err
		}
		adapter = strings.TrimSpace(adapter)
		if !explicit {
			adapter = handle
		} else if adapter == "" {
			return nil, UsageError("agent %q names no adapter after '='", handle)
		}
		if previous, ok := byHandle[handle]; ok {
			if previous.Adapter != adapter {
				return nil, UsageError("agent %q is given two adapters: %q and %q", handle, previous.Adapter, adapter)
			}
			if previous.Explicit {
				continue
			}
		}
		byHandle[handle] = setupAgentSelection{Handle: handle, Adapter: adapter, Explicit: explicit}
	}
	if len(byHandle) == 0 {
		return nil, UsageError("at least one agent required")
	}
	selected := make([]setupAgentSelection, 0, len(byHandle))
	for _, selection := range byHandle {
		selected = append(selected, selection)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Handle < selected[j].Handle })
	return selected, nil
}

func chooseSetupSession(options setupOptions, existing launch.ProjectConfig, exists bool) (string, error) {
	value := defaultSessionName
	if exists {
		value = existing.DefaultSession
	}
	if options.sessionExplicit {
		value = strings.TrimSpace(options.defaultSession)
	} else if !options.nonInteractive {
		line, err := setupPromptLine(options.input, "Default session", value)
		if err != nil {
			return "", err
		}
		value = line
	}
	if err := validateSessionName(value); err != nil {
		return "", err
	}
	return value, nil
}

func chooseSetupLaunchers(options setupOptions, detected []string, existing launch.LocalConfig, exists bool) ([]string, error) {
	preference := append([]string(nil), detected...)
	if exists {
		preference = append([]string(nil), existing.LauncherPreference...)
	}
	var raw string
	if options.launchersExplicit {
		raw = options.launchers
	} else if !options.nonInteractive {
		line, err := setupPromptLine(options.input, "Launcher preference (comma-separated)", strings.Join(preference, ","))
		if err != nil {
			return nil, err
		}
		raw = line
	}
	if raw != "" {
		preference = splitSetupList(raw)
	}
	if !slices.Contains(preference, launch.LauncherCommands) {
		preference = append(preference, launch.LauncherCommands)
	}
	preference = dedupeStrings(preference)
	cfg := launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: preference}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return preference, nil
}

func detectSetupLaunchers() []string {
	result := make([]string, 0, 5)
	for _, name := range []string{launch.LauncherCMux, launch.LauncherGhostty, launch.LauncherRex, launch.LauncherTMux} {
		if setupLauncherAvailable(name) {
			result = append(result, name)
		}
	}
	return append(result, launch.LauncherCommands)
}

func setupLauncherAvailable(name string) bool {
	switch name {
	case launch.LauncherCMux:
		return setupCmuxAvailable()
	case launch.LauncherGhostty:
		return setupGhosttyAvailable()
	case launch.LauncherRex:
		return setupRexAvailable()
	}
	_, err := setupLookPath(name)
	return err == nil
}

func setupPromptLine(reader *bufio.Reader, label, defaultValue string) (string, error) {
	if reader == nil {
		return "", fmt.Errorf("interactive setup reader is unavailable")
	}
	if err := writeStdout("%s [%s]: ", label, defaultValue); err != nil {
		return "", err
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return defaultValue, nil
	}
	return line, nil
}

func setupConfirm(reader *bufio.Reader, prompt string) (bool, error) {
	if reader == nil {
		return false, fmt.Errorf("interactive setup reader is unavailable")
	}
	if err := writeStdout("%s [Y/n]: ", prompt); err != nil {
		return false, err
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return false, err
	}
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "" || line == "y" || line == "yes", nil
}

func splitSetupList(raw string) []string {
	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			result = append(result, value)
		}
	}
	return result
}

// projectConfigExistsInDir reports whether dir contains the committed
// project launch config (.amq/launch.json). An existing explicit config is
// authority: setup treats such a directory as the project root without
// --project-root, so upward base discovery cannot redirect writes into a
// parent repo's live base root.
func projectConfigExistsInDir(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, setupConfigPath))
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	return true
}

// resolveSetupProjectRoot keeps setup's usage-error contract while sharing
// canonical path resolution with other owner commands.
func resolveSetupProjectRoot(value, originalCWD string) (string, error) {
	resolved, err := launch.ResolveProjectRoot(value, originalCWD)
	if err != nil {
		return "", UsageError("%v", err)
	}
	return resolved, nil
}

func setupRoot(requested string, explicit bool, projectRoot string, projectRootExplicit bool) (string, []byte, bool, error) {
	result, err := findAndLoadAmqrc()
	if err == nil {
		own, compareErr := sameSetupFolder(result.Dir, projectRoot)
		if compareErr != nil {
			return "", nil, false, fmt.Errorf("cannot tell whether %s belongs to this project: %w", result.Path, compareErr)
		}
		if !own {
			if projectRootExplicit {
				// Explicit beats inferred: an explicit --project-root (or a
				// cwd that owns .amq/launch.json) suppresses upward base
				// discovery. A parent .amqrc found above the project root is
				// ignored, not adopted, so setup writes into the project root
				// and the parent tree stays byte-identical. The implicit case
				// still refuses an upward-discovered parent .amqrc.
				err = errAmqrcNotFound
			} else {
				return "", nil, false, fmt.Errorf("project setup resolved parent .amqrc at %s", result.Path)
			}
		}
		if err == nil {
			raw, readErr := os.ReadFile(result.Path)
			if readErr != nil {
				return "", nil, false, readErr
			}
			var fields map[string]json.RawMessage
			if jsonErr := json.Unmarshal(raw, &fields); jsonErr != nil {
				return "", nil, false, jsonErr
			}
			if _, conflict := fields["default_session"]; conflict {
				return "", nil, false, &launch.ConfigAuthorityConflictError{Path: ".amqrc", Field: "default_session"}
			}
			if strings.TrimSpace(result.Config.Root) == "" {
				return "", nil, false, setupNoRootRefusal(result.Path, raw, fields, requested, explicit)
			}
			if explicit && requested != result.Config.Root {
				if endedTeamRoot(fields, result.QueueRoot(), requested, projectRoot) {
					return requested, nil, false, nil
				}
				return "", nil, false, fmt.Errorf(".amqrc already selects root %q", result.Config.Root)
			}
			return result.Config.Root, raw, true, nil
		}
	}
	if !errors.Is(err, errAmqrcNotFound) {
		return "", nil, false, err
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", nil, false, UsageError("--root must not be blank")
	}
	return requested, nil, false, nil
}

// endedTeamRoot reports whether an .amqrc selects only the session folder of a
// team of this project that has ended, beside the requested root. That folder
// is gone and its name stays reserved, so the project may select another root.
// A file with another field also holds a choice of a person and is kept.
func endedTeamRoot(fields map[string]json.RawMessage, selected, requested, projectRoot string) bool {
	if len(fields) != 1 || !filepath.IsAbs(requested) {
		return false
	}
	selected = filepath.Clean(selected) // a slash at its end names the same folder
	bases := []string{filepath.Dir(selected), filepath.Dir(requested)}
	if same, err := sameSetupFolder(bases[0], bases[1]); err != nil || !same {
		return false
	}
	// Both paths name the queue folder, but one can be a link, and a link need
	// not count as a base root.
	return slices.ContainsFunc(bases, func(base string) bool {
		ended, err := team.EndedInProject(base, filepath.Base(selected), projectRoot)
		return err == nil && ended
	})
}

// sameSetupFolder reports whether two paths name the same existing folder. It
// proves no ownership. relateTrees also compares folders on Windows. If it
// cannot decide, for example on a volume without file IDs, try os.SameFile.
// An inconclusive comparison must return an error because setup replaces
// the .amqrc it found when the folders differ.
func sameSetupFolder(a, b string) (bool, error) {
	switch relateTrees(a, b) {
	case TreeRelationSame:
		return true, nil
	case TreeRelationDifferent:
		return false, nil
	}
	var folders [2]os.FileInfo
	for i, path := range []string{a, b} {
		info, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		// SameFile is also false for a folder whose identity it cannot read. Such
		// a folder is not the same as itself.
		if !os.SameFile(info, info) {
			return false, fmt.Errorf("cannot read the identity of folder %s", path)
		}
		folders[i] = info
	}
	return os.SameFile(folders[0], folders[1]), nil
}

// setupNoRootRefusal refuses an .amqrc that names no queue root and gives the
// text that corrects it. Setup does not write the root itself, because the file
// can hold other fields that a person wrote. The refusal is one line, because
// amq-board logs only the last line of a failed command.
func setupNoRootRefusal(path string, raw []byte, fields map[string]json.RawMessage, requested string, explicit bool) error {
	names, values, err := setupRootEntries(raw)
	if err != nil {
		return err
	}
	// The one value in the file is the queue folder that the project uses, so it
	// comes before --root and the default.
	root, fromFile := strings.TrimSpace(requested), len(values) == 1
	if fromFile {
		root = values[0]
	} else if root == "" {
		root = defaultCoopRoot
	}
	value, err := json.Marshal(root)
	if err != nil {
		return err
	}
	entry := fmt.Sprintf(`"root": %s`, value)
	var advice string
	switch {
	case len(names) > 1:
		advice = fmt.Sprintf("the file has %d root entries, and upper and lower case make no difference; keep only one, as `%s`", len(names), entry)
	case len(names) == 1:
		// A second root entry would not help: the last one in the file counts.
		advice = fmt.Sprintf("replace the empty %q entry with `%s`", names[0], entry)
	case len(fields) == 0:
		advice = fmt.Sprintf("make `{%s}` the complete content of the file", entry)
	default:
		advice = fmt.Sprintf("add `%s,` (with the comma) directly after the first `{` of the file", entry)
	}
	switch {
	case fromFile && explicit && root != requested:
		advice += "; then run setup without --root, because the file already selects a queue folder"
	case !fromFile && root == defaultCoopRoot:
		// The default would hide the mail of a project that uses another folder.
		advice = fmt.Sprintf("the root must be the queue folder that this project already uses, and %s is only the default for a project that has none; %s", root, advice)
	}
	return ActionRequiredError("%s names no queue root; %s", path, advice)
}

// setupRootEntries returns the name of each root entry in an .amqrc, in the
// order of the file, and each different value that is not blank. A decoded map
// shows only the last of two entries with the same name.
func setupRootEntries(raw []byte) (names, values []string, err error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, nil, err
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, nil, err
		}
		var field json.RawMessage
		if err := decoder.Decode(&field); err != nil {
			return nil, nil, err
		}
		if key, ok := name.(string); ok && strings.EqualFold(key, "root") {
			names = append(names, key)
			var value string
			if err := json.Unmarshal(field, &value); err != nil {
				return nil, nil, err
			}
			if strings.TrimSpace(value) != "" && !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
	}
	return names, values, nil
}

func validateSetupConfigDirectory() error {
	info, err := os.Lstat(".amq")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf(".amq must be a real directory")
	}
	return nil
}

// loadOptionalProjectConfig reads the declaration at path, relative to the
// working directory, which is projectRoot; its seat roles resolve against
// projectRoot.
func loadOptionalProjectConfig(projectRoot, path string) (launch.ProjectConfig, []byte, bool, error) {
	data, exists, err := readOptionalRegular(path)
	if err != nil || !exists {
		return launch.ProjectConfig{}, nil, exists, err
	}
	declarationPath := filepath.Join(projectRoot, path)
	cfg, err := launch.ParseProjectConfig(declarationPath, data)
	if err != nil {
		return launch.ProjectConfig{}, nil, false, fmt.Errorf("parse %s: %w", declarationPath, err)
	}
	return cfg, data, true, nil
}

// readSetupFleet reads the fleet file at path under the rules of the
// project's own declaration: a regular file of at most setupMaxFileBytes.
func readSetupFleet(path string) ([]byte, error) {
	data, exists, err := readOptionalRegular(path)
	if err != nil {
		return nil, fmt.Errorf("read fleet file: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("read fleet file %s: %w", path, os.ErrNotExist)
	}
	return data, nil
}

// parseSetupFleet parses the fleet file read from path as the declaration of
// the project at projectRoot, so its seats' roles resolve there. The refusal
// names the fleet file.
func parseSetupFleet(path string, data []byte, projectRoot string) (launch.ProjectConfig, error) {
	cfg, err := launch.ParseProjectConfig(filepath.Join(projectRoot, setupConfigPath), data)
	if err != nil {
		return launch.ProjectConfig{}, fmt.Errorf("fleet file %s: %w", path, err)
	}
	return cfg, nil
}

func loadOptionalLocalConfig(path string) (launch.LocalConfig, []byte, bool, error) {
	data, exists, err := readOptionalRegular(path)
	if err != nil || !exists {
		return launch.LocalConfig{}, nil, exists, err
	}
	cfg, err := launch.ParseLocalConfig(path, data)
	return cfg, data, true, err
}

// setupMaxFileBytes bounds every file setup reads: queue and project
// configuration and .gitignore.
const setupMaxFileBytes = 1 << 20

func readOptionalRegular(path string) ([]byte, bool, error) {
	data, err := fsq.ReadRegularNoFollowBounded(path, setupMaxFileBytes)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if errors.Is(err, fsq.ErrNotRegularFile) {
		return nil, false, fmt.Errorf("%s must be a regular file, not a symlink", path)
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func setupBaseConfig(data []byte, project launch.ProjectConfig, dispatchLead string) (config.Config, []string, error) {
	peers, err := setupSendPeers(project, dispatchLead)
	if err != nil {
		return config.Config{}, nil, err
	}
	cfg := config.Config{Version: format.CurrentVersion, CreatedUTC: time.Now().UTC().Format(time.RFC3339), Agents: projectRosterHandles(project), SendPeers: peers}
	var current []string
	if data != nil {
		var existing struct {
			CreatedUTC string   `json:"created_utc"`
			Agents     []string `json:"agents"`
		}
		if err := json.Unmarshal(data, &existing); err != nil {
			return config.Config{}, nil, fmt.Errorf("parse existing config: %w", err)
		}
		for _, agent := range existing.Agents {
			if err := fsq.ValidateHandle(agent); err != nil {
				return config.Config{}, nil, fmt.Errorf("invalid agent in existing config: %w", err)
			}
		}
		cfg.CreatedUTC = existing.CreatedUTC
		current = append([]string(nil), existing.Agents...)
	}
	return cfg, current, nil
}

func setupSendPeers(project launch.ProjectConfig, dispatchLead string) (config.SendPeers, error) {
	if len(project.Consultants) == 0 {
		return nil, nil
	}
	first := ""
	if len(project.Agents) != 0 {
		first = project.Agents[0].Handle
		if dispatchLead == "" {
			for i, agent := range project.Agents {
				if i > 0 && agent.Role == "lead" {
					return nil, fmt.Errorf("consultant role lead %q must be the first declared agent; move that seat first", agent.Handle)
				}
			}
		}
	}
	lead := dispatchLead
	if lead == "" {
		lead = first
	}
	if lead == "" {
		return nil, errors.New("consultants require .amqrc dispatch.lead or a first declared agent")
	}
	peers := make(config.SendPeers, len(project.Consultants))
	for _, consultant := range project.Consultants {
		handle := fmt.Sprintf("%s-consultant-%d", project.DefaultSession, consultant.N)
		peers[handle] = []string{lead}
	}
	declared := slices.Contains(projectRosterHandles(project), lead)
	if !declared || peers[lead] != nil {
		return nil, fmt.Errorf("consultant lead %q must be a declared non-consultant agent or external mailbox", lead)
	}
	return peers, nil
}

// marshalSetupCompatibleConfig keeps every old peer rule and adds rules for
// new restricted handles before their mailboxes join the compatible roster.
func marshalSetupCompatibleConfig(cfg config.Config, original []byte) ([]byte, error) {
	finalPeers := cfg.SendPeers
	cfg.SendPeers = nil
	data, err := config.MarshalPreservingUnknowns(original, cfg)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	var peers map[string]json.RawMessage
	if raw, present := fields["send_peers"]; present {
		if err := json.Unmarshal(raw, &peers); err != nil {
			peers = nil
		}
	}
	if peers == nil {
		peers = make(map[string]json.RawMessage)
	}
	for handle, allowed := range finalPeers {
		if _, exists := peers[handle]; exists {
			continue
		}
		raw, err := json.Marshal(allowed)
		if err != nil {
			return nil, err
		}
		peers[handle] = raw
	}
	if len(peers) > 0 || finalPeers != nil {
		raw, err := json.Marshal(peers)
		if err != nil {
			return nil, err
		}
		fields["send_peers"] = raw
	}
	data, err = json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// marshalSetupBaseConfig serializes the setup config while preserving every
// unmodelled key already present in the on-disk config.json, so `amq setup`
// never wipes default_agent/project/routing from a live root. original
// carries the raw existing document (empty when the file does not exist yet).
func marshalSetupBaseConfig(cfg config.Config, original []byte) ([]byte, error) {
	if cfg.SendPeers == nil && len(original) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(original, &raw); err != nil {
			return nil, err
		}
		delete(raw, "send_peers")
		var err error
		original, err = json.Marshal(raw)
		if err != nil {
			return nil, err
		}
	}
	data, err := config.MarshalPreservingUnknowns(original, cfg)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func sortedUnion(left, right []string) []string {
	result := dedupeStrings(append(append([]string(nil), left...), right...))
	sort.Strings(result)
	return result
}

// setupRosterAgents returns the agents of the compatible and of the final
// roster. The order of a roster has no meaning, so a roster that already lists
// exactly the declared agents keeps its order and is not written again.
func setupRosterAgents(current, declared []string) (union, final []string) {
	union = sortedUnion(current, declared)
	if slices.Equal(union, sortedUnion(current, nil)) && slices.Equal(union, sortedUnion(declared, nil)) {
		return current, current
	}
	return union, declared
}

func projectRosterHandles(project launch.ProjectConfig) []string {
	return append(projectAgentHandles(project.Agents), project.External...)
}

func projectAgentHandles(agents []launch.ProjectAgentConfig) []string {
	result := make([]string, 0, len(agents))
	for _, agent := range agents {
		result = append(result, agent.Handle)
	}
	return result
}

func setupExistingSessionRoot(root, session string) bool {
	resolved := absPath(resolveRoot(root))
	if filepath.Base(resolved) != session {
		return false
	}
	parent := filepath.Dir(resolved)
	defaultParent := filepath.Join(filepath.Dir(parent), route.DefaultRootName)
	// A parent that cannot be compared, for example because no default root
	// exists, is not the default root.
	persistentBase, _ := sameSetupFolder(parent, defaultParent)
	if !persistentBase {
		result, err := routeWalker().FindAmqrcForRoot(resolved)
		if err == nil && result.Config.Root != "" {
			base := result.Config.Root
			if !filepath.IsAbs(base) {
				base = filepath.Join(result.Dir, base)
			}
			persistentBase = sameCleanPath(absPath(base), parent)
		}
	}
	if !persistentBase {
		return false
	}
	_, _, skip := classifySessionChild(parent, session)
	return !skip
}

func setupNeedsProvisioning(root, session string, agents []string, sessionRootDirect bool) (bool, error) {
	roots := []string{root}
	if !sessionRootDirect {
		roots = append(roots, filepath.Join(root, session))
	}
	var paths []string
	for _, base := range roots {
		paths = append(paths, filepath.Join(base, "agents"), filepath.Join(base, "threads"), filepath.Join(base, "meta"))
	}
	for _, base := range roots {
		for _, agent := range agents {
			for _, leaf := range fsq.RequiredMailboxLeaves() {
				paths = append(paths, filepath.Join(base, "agents", agent, filepath.FromSlash(string(leaf))))
			}
		}
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return true, nil
		}
	}
	return false, nil
}

func setupGitignoreData(root string, disabled bool) ([]byte, bool, error) {
	if disabled {
		return nil, false, nil
	}
	data, exists, err := readOptionalRegular(".gitignore")
	if err != nil {
		return nil, false, err
	}
	patterns := []string{setupLocalConfigPath}
	if !filepath.IsAbs(root) {
		patterns = append([]string{strings.TrimSuffix(filepath.ToSlash(root), "/") + "/"}, patterns...)
	}
	missing := make([]string, 0, len(patterns))
	lines := strings.Split(string(data), "\n")
	for _, pattern := range patterns {
		found := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == pattern || trimmed == "/"+pattern || trimmed == strings.TrimSuffix(pattern, "/") {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, pattern)
		}
	}
	if len(missing) == 0 {
		return data, false, nil
	}
	var suffix strings.Builder
	if exists && len(data) > 0 {
		suffix.WriteByte('\n')
	}
	suffix.WriteString("# Agent Message Queue local state\n")
	suffix.WriteString(strings.Join(missing, "\n"))
	suffix.WriteByte('\n')
	return append(append([]byte(nil), data...), []byte(suffix.String())...), true, nil
}

func fileDiffers(path string, desired []byte) bool {
	current, exists, err := readOptionalRegular(path)
	return err != nil || !exists || !bytes.Equal(current, desired)
}

// SHORTCUT: setup does not take dispatch locks; a concurrent land can merge
// before a new rule refuses finish. Add per-item dispatch locking if setup and
// landing must be atomic.
func commitSetup(state setupState) (written []string, err error) {
	if !setupStepsPending(state) {
		return []string{}, nil
	}
	err = withSetupProjectLock(state.projectRoot, func() error {
		written, err = commitSetupLocked(state)
		return err
	})
	return written, err
}

// setupStepsPending reports whether setup still has a file to write. Without
// one, setup takes no project lock and makes no lock file.
func setupStepsPending(state setupState) bool {
	return setupRosterStepsPending(state) ||
		fileDiffers(setupLocalConfigPath, state.localData) ||
		!state.noGitignore && len(state.gitignoreData) > 0 && fileDiffers(".gitignore", state.gitignoreData) ||
		fileDiffers(setupAmqrcPath, state.amqrcData)
}

// withSetupProjectLock runs fn under the lock that every setup of the project
// takes, also when the setups name different queue roots.
//
// Where the lock file cannot be opened, for example in a sandbox that permits
// writes only in the project, fn runs without the lock and setup says so. Every
// later failure, in the wait or in fn, is returned: fn never runs twice.
//
// Lock order: this lock comes before the config lock of a queue root.
func withSetupProjectLock(projectRoot string, fn func() error) error {
	file, err := openSetupProjectLock(projectRoot)
	if err != nil {
		cause := strings.TrimSuffix(err.Error(), "; refusing")
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			cause = pathErr.Err.Error()
		}
		_ = writeStderr("warning: setup cannot open its lock below ~/.amq/setup-locks (%s) and continues without it; do not run another setup of this project at the same time\n", cause)
		return fn()
	}
	defer func() { _ = file.Close() }()
	if err := lock.Lock(file); err != nil {
		return fmt.Errorf("wait for the setup lock %s: %w; the project is not changed", file.Name(), err)
	}
	defer func() { _ = lock.Unlock(file) }()
	return fn()
}

// openSetupProjectLock opens the lock file of the project in the user's AMQ
// home and makes it when it is missing. It does not take the lock.
func openSetupProjectLock(projectRoot string) (*os.File, error) {
	// The identity of the folder is the same for each path to it. Where there is
	// none (Windows), the resolved path is.
	key, err := resolveTreeIdentityToken(projectRoot)
	if err != nil {
		if key, err = filepath.EvalSymlinks(projectRoot); err != nil {
			return nil, err
		}
	}
	home, err := amqhome.EnsureDir()
	if err != nil {
		return nil, err
	}
	const dir = "setup-locks"
	// A project that is or holds the home folder has the locks below it, so
	// their folder hides itself from git.
	if _, err := setupWriteAtomicIfChanged(home, filepath.Join(dir, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(key))
	return os.OpenFile(filepath.Join(home, dir, hex.EncodeToString(sum[:])+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
}

// commitSetupLocked writes the setup. The caller holds the project lock.
func commitSetupLocked(state setupState) ([]string, error) {
	if err := setupAmqrcAtCommit(state); err != nil {
		return []string{}, err
	}
	// A role path taken after the preview is refused before the first write,
	// and so is a coordinator role that no longer resolves to the seat that
	// the preview showed: another file, harness, model or other field.
	if _, err := os.Lstat(setupCoordinatorRolePath); state.roleData != nil && !errors.Is(err, os.ErrNotExist) {
		return []string{}, setupChangedRefusal(setupCoordinatorRolePath, "the file was created")
	}
	if state.coordinator {
		cfg, err := launch.ParseProjectConfigWithRole(filepath.Join(state.projectRoot, setupConfigPath), state.projectData, setupCoordinator, state.roleData)
		if err != nil || !reflect.DeepEqual(cfg.Agents[0], state.projectConfig.Agents[0]) {
			return []string{}, setupChangedRefusal("role "+setupCoordinator, "it no longer resolves to the role file and the command that the preview showed")
		}
	}
	written := make([]string, 0, len(state.changes))
	step := func(name string) error {
		written = append(written, name)
		if setupCommitStepHook != nil {
			return setupCommitStepHook(name)
		}
		return nil
	}
	if setupRosterStepsPending(state) {
		if state.rosterAtStart == nil {
			// A first setup makes the queue root that holds the config lock, so
			// the declaration needs a check of its own before that write.
			if _, err := setupDeclarationAtCommit(state); err != nil {
				return written, err
			}
			if err := fsq.EnsureRootDirs(state.queueRoot); err != nil {
				return written, fmt.Errorf("failed to create root directories: %w", err)
			}
		}
		// The config lock covers every step from the second read of the
		// declaration and the roster to the final roster, so a refusal comes
		// before the first write, a second setup of the same queue root waits
		// and then sees this declaration, and an agent that registers in between
		// is then added.
		opened := false
		err := config.UpdateAt(state.queueRoot, func(current []byte, exists bool, write config.WriteFunc) error {
			opened = true
			declaration, err := setupDeclarationAtCommit(state)
			if err != nil {
				return err
			}
			union, final, err := setupRosterAtCommit(state, current, exists)
			if err != nil {
				return err
			}
			if state.roleData != nil {
				// The role file comes before the declaration that names it, and
				// never replaces a file: one made after the preview is refused.
				if err := os.MkdirAll(filepath.Dir(setupCoordinatorRolePath), 0o755); err != nil {
					return err
				}
				created, err := fsq.CreateNewFile(setupCoordinatorRolePath, state.roleData, 0o644)
				if err == nil && !created {
					err = setupChangedRefusal(setupCoordinatorRolePath, "the file was created")
				}
				if err != nil {
					return err
				}
				if err := step("role"); err != nil {
					return err
				}
			}
			if state.needsProvision {
				if err := provisionSetupMailboxes(state); err != nil {
					return err
				}
				if err := step("provision"); err != nil {
					return err
				}
			}
			if changed, err := write(union); err != nil {
				return err
			} else if changed {
				if err := step("roster_compatible"); err != nil {
					return err
				}
			}
			if changed, err := setupWriteAtomicIfChanged(".", setupConfigPath, declaration, 0o644); err != nil {
				return err
			} else if changed {
				if err := step("project_config"); err != nil {
					return err
				}
			}
			if changed, err := write(final); err != nil {
				return err
			} else if changed {
				return step("roster_final")
			}
			return nil
		})
		if !opened && state.rosterAtStart != nil && errors.Is(err, os.ErrNotExist) {
			// Without the queue folder there is no roster either.
			_, _, err = setupRosterAtCommit(state, nil, false)
		}
		if err != nil {
			return written, err
		}
	}
	if changed, err := setupWriteAtomicIfChanged(".", setupLocalConfigPath, state.localData, 0o600); err != nil {
		return written, err
	} else if changed {
		if err := step("local_config"); err != nil {
			return written, err
		}
	}
	if !state.noGitignore && len(state.gitignoreData) > 0 {
		if changed, err := setupWriteAtomicIfChanged(".", ".gitignore", state.gitignoreData, 0o644); err != nil {
			return written, err
		} else if changed {
			if err := step("gitignore"); err != nil {
				return written, err
			}
		}
	}
	if changed, err := setupWriteAtomicIfChanged(".", setupAmqrcPath, state.amqrcData, 0o644); err != nil {
		return written, err
	} else if changed {
		if err := step("amqrc"); err != nil {
			return written, err
		}
	}
	return written, nil
}

// provisionSetupMailboxes creates the queue directories and the mailboxes of
// the declared handles.
func provisionSetupMailboxes(state setupState) error {
	handles := projectRosterHandles(state.projectConfig)
	if !state.sessionRootDirect {
		return provisionCoopBaseAndSession(state.queueRoot, state.projectConfig.DefaultSession, handles)
	}
	if err := fsq.EnsureRootDirs(state.queueRoot); err != nil {
		return fmt.Errorf("failed to create root directories: %w", err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(state.queueRoot)
	if err != nil {
		return err
	}
	sessionRoot, err := fsq.OpenDeliveryRoot(state.queueRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = sessionRoot.Close() }()
	for _, agent := range withReservedHumanHandle(handles) {
		if err := sessionRoot.EnsureAgentDirs(agent); err != nil {
			return fmt.Errorf("failed to create session mailbox for %s: %w", agent, err)
		}
	}
	return nil
}

// setupRosterStepsPending reports whether setup still has a role file, a
// mailbox, a roster, or a declaration to write. Without one, setup takes no config lock.
func setupRosterStepsPending(state setupState) bool {
	return state.roleData != nil || state.needsProvision ||
		!bytes.Equal(state.unionConfigData, state.baseConfigData) ||
		fileDiffers(filepath.Join(state.queueRoot, "meta", "config.json"), state.baseConfigData) ||
		fileDiffers(setupConfigPath, state.projectData)
}

// setupPreviewAgain ends the advice to run setup again. --preview takes no typed
// answers and refuses -y and --apply.
const setupPreviewAgain = "with --preview in place of -y or --apply <digest>, or interactively and read the preview before you confirm; the preview names each agent that setup would remove; to keep one, declare it, for example in the complete --external list (with --fleet: in the external list of the fleet file), because that list replaces the declared one"

// setupChangedRefusal refuses to write because the file at path is not the one
// that the confirmed preview was made from.
func setupChangedRefusal(path, reason string) error {
	return setupChangedError(path, reason, "run the same command again "+setupPreviewAgain)
}

// setupUnreadableRefusal is setupChangedRefusal for a file that setup cannot
// parse any more, so --preview fails too.
func setupUnreadableRefusal(path, reason string) error {
	return setupChangedError(path, reason, "correct the file first, because setup and its preview fail until then")
}

func setupChangedError(path, reason, next string) error {
	return ActionRequiredError("%s changed while setup ran: %s; nothing was written; %s", path, reason, next)
}

// setupAmqrcAtCommit refuses when .amqrc is neither as setup first read it nor
// what this setup writes: another setup, command, or edit then chose the queue
// root or another field, and writing the older content would undo that choice.
func setupAmqrcAtCommit(state setupState) error {
	current, exists, err := readOptionalRegular(setupAmqrcPath)
	if err != nil {
		return setupUnreadableRefusal(setupAmqrcPath, err.Error())
	}
	if exists == (state.amqrcAtStart != nil) && bytes.Equal(current, state.amqrcAtStart) ||
		exists && bytes.Equal(current, state.amqrcData) {
		return nil
	}
	if !exists {
		return setupChangedRefusal(setupAmqrcPath, fmt.Sprintf("the file was removed, and without it setup and --preview need --root %q to keep that root", state.queueRoot))
	}
	// --preview reads the file in the same way and fails for the same cause.
	if _, _, _, err := setupRoot(state.queueRoot, false, state.projectRoot, true); err != nil {
		return setupUnreadableRefusal(setupAmqrcPath, err.Error())
	}
	var selected amqrc
	if err := json.Unmarshal(current, &selected); err != nil {
		return setupUnreadableRefusal(setupAmqrcPath, err.Error())
	}
	if selected.Root == state.queueRoot {
		return setupChangedRefusal(setupAmqrcPath, fmt.Sprintf("it selects the same root %q as this setup", selected.Root))
	}
	return setupChangedError(setupAmqrcPath, fmt.Sprintf("it now selects root %q, and setup and --preview refuse another --root", selected.Root),
		fmt.Sprintf("run the command again without --root or with --root %q, and %s", selected.Root, setupPreviewAgain))
}

// setupDeclarationAtCommit returns the bytes to write to .amq/launch.json, or
// refuses when another command or an edit changed the declaration after setup
// read it. A rewrite that declares the same is not a change, and a file that
// already declares what setup writes keeps its bytes.
func setupDeclarationAtCommit(state setupState) ([]byte, error) {
	current, exists, err := readOptionalRegular(setupConfigPath)
	if err != nil {
		return nil, setupUnreadableRefusal(setupConfigPath, err.Error())
	}
	if exists == (state.declarationAtStart != nil) && bytes.Equal(current, state.declarationAtStart) {
		return state.projectData, nil
	}
	if !exists {
		return nil, setupChangedRefusal(setupConfigPath, "the file was removed, and without it --preview also needs --agents, --default-session, and --launcher-preference, or --fleet and --launcher-preference")
	}
	cfg, err := launch.ParseProjectConfig(filepath.Join(state.projectRoot, setupConfigPath), current)
	if err != nil {
		return nil, setupUnreadableRefusal(setupConfigPath, err.Error())
	}
	canonical, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		return nil, err
	}
	desired, err := launch.MarshalProjectConfig(state.projectConfig)
	if err != nil {
		return nil, err
	}
	switch {
	case bytes.Equal(canonical, desired):
		return current, nil
	case state.declarationAtStart == nil:
		return nil, setupChangedRefusal(setupConfigPath, "the file was created")
	case bytes.Equal(canonical, state.canonicalAtStart):
		return state.projectData, nil
	}
	return nil, setupChangedRefusal(setupConfigPath, "the declaration is different")
}

// setupRosterAtCommit returns the compatible and the final config.json for the
// roster that is on disk now, which the caller read under the config lock. An
// agent that registered after setup started is kept in both. A change that the
// confirmed preview contradicts is refused.
func setupRosterAtCommit(state setupState, current []byte, exists bool) (union, final []byte, err error) {
	if exists == (state.rosterAtStart != nil) && bytes.Equal(current, state.rosterAtStart) {
		return state.unionConfigData, state.baseConfigData, nil
	}
	declared := projectRosterHandles(state.projectConfig)
	var added []string
	path := filepath.Join(state.queueRoot, "meta", "config.json")
	if !exists {
		return nil, nil, setupChangedRefusal(path, "the file was removed")
	}
	type roster struct {
		Version    any      `json:"version"`
		CreatedUTC string   `json:"created_utc"`
		Agents     []string `json:"agents"`
		SendPeers  any      `json:"send_peers"`
	}
	// Without a file at the start, a new roster that holds only agents is the
	// one that a registration creates.
	before, now := roster{Version: float64(state.baseConfig.Version)}, roster{}
	if state.rosterAtStart != nil {
		before.Version = nil
		if err := json.Unmarshal(state.rosterAtStart, &before); err != nil {
			return nil, nil, err
		}
	}
	if err := json.Unmarshal(current, &now); err != nil {
		return nil, nil, setupUnreadableRefusal(path, "the file is not valid JSON")
	}
	for _, handle := range now.Agents {
		if err := fsq.ValidateHandle(handle); err != nil {
			return nil, nil, setupUnreadableRefusal(path, fmt.Sprintf("invalid agent: %v", err))
		}
		if !slices.Contains(before.Agents, handle) && !slices.Contains(declared, handle) && !slices.Contains(added, handle) {
			added = append(added, handle)
		}
	}
	if !reflect.DeepEqual(before.Version, now.Version) {
		return nil, nil, setupChangedRefusal(path, "version is different")
	}
	if !reflect.DeepEqual(before.SendPeers, now.SendPeers) {
		return nil, nil, setupChangedRefusal(path, "the send_peers rules are different")
	}
	for _, handle := range before.Agents {
		if slices.Contains(declared, handle) && !slices.Contains(now.Agents, handle) {
			return nil, nil, setupChangedRefusal(path, fmt.Sprintf("agent %s was removed", handle))
		}
	}
	cfg := state.baseConfig
	cfg.CreatedUTC = now.CreatedUTC
	var unionAgents []string
	unionAgents, cfg.Agents = setupRosterAgents(now.Agents, append(slices.Clone(declared), added...))
	if final, err = marshalSetupBaseConfig(cfg, current); err != nil {
		return nil, nil, err
	}
	cfg.Agents = unionAgents
	if union, err = marshalSetupCompatibleConfig(cfg, current); err != nil {
		return nil, nil, err
	}
	return union, final, nil
}

// setupWriteAtomicIfChanged replaces rel below root (the queue root or the
// project directory) when its bytes differ; no directory below root is
// followed as a link.
// Invariant: running session writers hold the launch lease from their
// original-bytes compare through the write and join.
// SHORTCUT: setup compares the declaration again under the config lock, but it
// takes no launch lease, so a session writer, or a setup that runs without the
// project lock, can still write between that compare and the write; add the
// same lease if setup needs that guarantee.
func setupWriteAtomicIfChanged(root, rel string, data []byte, mode os.FileMode) (bool, error) {
	current, exists, err := readOptionalRegular(filepath.Join(root, rel))
	if err != nil {
		return false, err
	}
	if exists && bytes.Equal(current, data) {
		return false, nil
	}
	_, err = fsq.WriteStateFile(root, rel, data, mode)
	return err == nil, err
}
