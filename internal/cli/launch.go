package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/launch/adoption"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"golang.org/x/term"
)

const maxLaunchAPIDocumentBytes = 4 << 20

var (
	launchIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	launchInput      = func() *bufio.Reader { return bufio.NewReader(os.Stdin) }
	launchStateDir   = launch.DefaultLaunchStateDir
	launchAMQPath    = func() string {
		if path, err := os.Executable(); err == nil {
			return path
		}
		return "amq"
	}
	launchAdapters = defaultLaunchAdapters
	launchBackends = func() map[string]launch.Backend {
		return launch.DefaultBackends()
	}
	launchHostname = os.Hostname
	// launchHostIdentity maps a host name to the identity a launch request
	// carries (machine form when a stable identity is readable). Stubbed in tests.
	launchHostIdentity = launch.RequestHostIdentity
)

func runLaunch(args []string) error {
	if len(args) > 0 && args[0] == "resume" {
		return runLaunchResumeAll(args[1:])
	}
	if len(args) > 0 && args[0] == "close" {
		return runLaunchClose(args[1:])
	}
	if len(args) > 0 && args[0] == "seat" {
		return runLaunchSeat(args[1:])
	}
	return runLaunchEngine(args)
}

func runLaunchEngine(args []string) error {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	common := addCommonFlags(fs)
	sessionFlag := fs.String("session", "", "Named session to launch or resume")
	launcherFlag := fs.String("launcher", launch.LauncherAuto, "Launcher backend ("+strings.Join(append([]string{launch.LauncherAuto}, launch.KnownLaunchers()...), ", ")+")")
	freshFlag := fs.Bool("fresh", false, "Start fresh conversations for this launch. This session shares trust across fresh and resume commands. Other sessions confirm independently.")
	allowFreshFlag := fs.Bool("allow-fresh-fallback", false, "Allow fresh conversations when saved identities are stale")
	resumeOnlyFlag := fs.Bool("resume-only", false, "Resume each seat that has a ready saved conversation; a seat declared fresh or disabled starts a new conversation")
	approvePiFlag := fs.Bool("approve-pi", false, "Pass pi --approve for this launch after checking the saved project trust decision")
	rebindFlag := fs.Bool("rebind", false, "Confirm a deliberate launcher binding change")
	onLiveFlag := fs.String("on-live", launch.OnLiveRefuse, "Live seats of a running layout: refuse, or keep them and open the declared seats that it lacks (refuse, keep)")
	requireAgentFlag := fs.Bool("require-agent", false, "Require at least one agent to launch or attach")
	itermTabFlag := fs.Bool("iterm-tab", false, "When a running tmux team cannot attach to this run's terminal, request the attach in a new tab of the calling iTerm window instead of printing the command")
	dryRunFlag := fs.Bool("dry-run", false, "Validate and print the plan without leases, trust writes, journals, tickets, or backend creation")
	askOwnerFlag := fs.Bool("ask-owner", false, "Create or reuse a signed Inbox launch request without starting seats")
	trustDigestFlag := fs.String("trust-digest", "", "Approve exactly this plan digest after a signed Inbox request (requires --json)")
	planFlag := fs.String("plan", "", "Public LaunchIntentV1 file, or - for stdin")
	prepareFlag := fs.Bool("prepare", false, "Prepare the public launch intent without mutation (requires --plan or --request, and --json)")
	applyFlag := fs.String("apply", "", "Public ApplyRequestV1 file, or - for stdin (requires --json)")
	placementFlag := fs.String("placement", "", "Public PlacementV1 JSON object (with --plan)")
	requestFlag := fs.String("request", "", "Public PrepareRequestV1 file, or - for stdin (requires --json)")
	baseUsage := usageWithFlags(fs, "amq launch [options]",
		"Reconcile one existing AMQ session from the committed launch declaration.",
		"--ask-owner only creates or reuses a signed Inbox request. --trust-digest admits the exact approved digest and requires --json.",
		"Guide: docs/launch-api.md. Recovery: docs/launch-recovery.md.",
		"Unknown sessions are never created. Non-interactive trust, stale identity, and Inspect uncertainty exit 6.",
		"Direct launch reconciliation, including --dry-run and --resume-only, reports missing dialog hooks for declared Claude, Codex, or Cursor seats in dialog_hooks. Launch never installs them.",
		"Public API modes (--plan, --prepare, --apply, --request), launch resume, launch seat, reconciliation errors, and owner-error returns do not report dialog hooks.",
		"An action-required result keeps `reason` as a stable machine code. An optional `remedy` carries actionable guidance for a person: the missing Ghostty seats' window and recovery command, or how the owner confirms an untrusted launch plan from a terminal outside an agent session or authorizes it explicitly with `trust_exact_subject` from that terminal.",
		"With an enrolled AMQ Remote machine-agent credential, each live seat gets its owner mailbox binding and an optional phone_link result (linked, off, or unavailable). Without it, phone files and output stay unchanged. Link failures do not change launch success. Explicit /amq-remote off wins.")
	usage := func() {
		baseUsage()
		_ = writeStdout("\nSubcommands:\n")
		for _, child := range findCommand("launch").Children {
			_ = writeStdout("  %s  %s\n", child.Name, child.Summary)
		}
	}
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if requested := strings.TrimSpace(*launcherFlag); requested != "" && requested != launch.LauncherAuto && !slices.Contains(launch.KnownLaunchers(), requested) {
		accepted := append([]string{launch.LauncherAuto}, launch.KnownLaunchers()...)
		return UsageError("--launcher must be one of %s", strings.Join(accepted, ", "))
	}
	onLive := strings.TrimSpace(*onLiveFlag)
	if onLive != launch.OnLiveRefuse && onLive != launch.OnLiveKeep {
		return UsageError("--on-live must be %s or %s", launch.OnLiveRefuse, launch.OnLiveKeep)
	}
	if flagWasVisited(fs, "on-live") && *resumeOnlyFlag {
		return UsageError("--resume-only does not accept --on-live")
	}
	publicMode := flagWasVisited(fs, "plan") || flagWasVisited(fs, "prepare") || flagWasVisited(fs, "apply") || flagWasVisited(fs, "placement") || flagWasVisited(fs, "request")
	if publicMode && (*askOwnerFlag || *trustDigestFlag != "") {
		return UsageError("--ask-owner and --trust-digest do not accept public launch modes")
	}
	if publicMode && *dryRunFlag {
		return UsageError("--dry-run uses the committed launch declaration; use --prepare for a public launch intent")
	}
	interactive := !common.JSON && launchIsTerminal()
	if *itermTabFlag {
		switch launcher := strings.TrimSpace(*launcherFlag); {
		case publicMode || *dryRunFlag:
			return UsageError("--iterm-tab does not take --dry-run, --plan, --prepare, --apply, --placement, or --request: they never open a terminal tab")
		case launcher != "" && launcher != launch.LauncherAuto && launcher != launch.LauncherTMux:
			return UsageError("--iterm-tab works only with the tmux launcher, not --launcher %s", launcher)
		case strings.TrimSpace(os.Getenv("TMUX")) != "":
			return UsageError("--iterm-tab does not run inside tmux: there launch moves the tmux client to the team, or prints the attach command when no client is attached")
		case interactive:
			return UsageError("--iterm-tab does not run in a terminal for a person: there launch attaches the team in place")
		}
	}
	if publicMode {
		if *resumeOnlyFlag {
			return UsageError("--resume-only does not accept --plan, --prepare, --apply, or --request")
		}
		if flagWasVisited(fs, "fresh") || flagWasVisited(fs, "allow-fresh-fallback") ||
			flagWasVisited(fs, "rebind") || flagWasVisited(fs, "require-agent") {
			return UsageError("--plan, --prepare, --apply, and --request do not accept legacy launch decision flags")
		}
		return runPublicLaunch(common, *sessionFlag, *launcherFlag, *planFlag, *prepareFlag, *applyFlag, *placementFlag, *requestFlag, onLive, *approvePiFlag, fs)
	}
	if *dryRunFlag && !*askOwnerFlag && flagWasVisited(fs, "on-live") {
		return UsageError("--dry-run does not accept --on-live; preview the seats with --plan FILE --on-live %s --prepare --json", onLive)
	}
	if *trustDigestFlag != "" {
		if !flagWasVisited(fs, "session") {
			return UsageError("--trust-digest requires --session")
		}
		if !common.JSON {
			return UsageError("--trust-digest requires --json")
		}
		if *dryRunFlag {
			return UsageError("--trust-digest does not take --dry-run")
		}
		if !launch.ValidTrustDigest(*trustDigestFlag) {
			return UsageError("--trust-digest must be a lowercase SHA-256 plan digest")
		}
	}
	if *askOwnerFlag {
		if !flagWasVisited(fs, "session") {
			return UsageError("--ask-owner requires --session")
		}
		if *dryRunFlag || *freshFlag || *allowFreshFlag || *rebindFlag || *trustDigestFlag != "" || publicMode || *resumeOnlyFlag || *itermTabFlag || *approvePiFlag || *requireAgentFlag {
			return UsageError("--ask-owner is a plain session launch request and does not take --dry-run, --fresh, --allow-fresh-fallback, --rebind, --trust-digest, public launch modes, --resume-only, --iterm-tab, --approve-pi, or --require-agent")
		}
	}
	if *freshFlag && *allowFreshFlag {
		return UsageError("--fresh and --allow-fresh-fallback are mutually exclusive")
	}
	if *resumeOnlyFlag && (*freshFlag || *allowFreshFlag) {
		return UsageError("--resume-only is mutually exclusive with --fresh and --allow-fresh-fallback")
	}
	if flagWasVisited(fs, "session") && strings.TrimSpace(*sessionFlag) == "" {
		return UsageError("--session must not be blank")
	}
	if strings.TrimSpace(*launcherFlag) == "" {
		return UsageError("--launcher must not be blank")
	}
	if *rebindFlag && strings.TrimSpace(*launcherFlag) == launch.LauncherAuto {
		return UsageError("--rebind requires an explicit --launcher")
	}
	if *rebindFlag && onLive == launch.OnLiveKeep {
		return UsageError("--rebind and --on-live keep are mutually exclusive")
	}

	cfg, declarationDigest, present, err := loadProjectLaunchConfigWithDigest()
	if err != nil {
		return err
	}
	if !present {
		return NotFoundError("committed launch config not found; run 'amq setup'")
	}
	projectConfigPath, _, err := findProjectLaunchJSONPath()
	if err != nil {
		return err
	}
	projectRoot := filepath.Dir(filepath.Dir(projectConfigPath))
	session := strings.TrimSpace(*sessionFlag)
	if session == "" && !common.rootExplicit() {
		session = cfg.DefaultSession
	}
	if common.rootExplicit() {
		if flagWasVisited(fs, "session") {
			return UsageError("--session and --root are mutually exclusive")
		}
		session = resolveSessionName(common.Root)
		if session == "" {
			return UsageError("--root must select a named session root")
		}
	}
	if err := validateSessionName(session); err != nil {
		return UsageError("--session: %v", err)
	}
	if *resumeOnlyFlag && !common.rootExplicit() {
		record, routed, routeErr := declaredCoordinatorTeam(session)
		if routeErr != nil {
			return routeErr
		}
		if routed {
			if err := requireOpenCoordinatorTeam(record); err != nil {
				return err
			}
			projectRoot = record.Repo
			cfg, declarationDigest, present, err = loadProjectLaunchConfigAtWithDigest(projectRoot)
			if err != nil {
				return err
			}
			if !present {
				return NotFoundError("committed launch config not found in team project; run 'amq setup'")
			}
			if cfg.DefaultSession != session {
				return ContextMismatchError("team project declaration selects session %q, not %q", cfg.DefaultSession, session)
			}
		}
	}
	routeSession := session
	if common.rootExplicit() {
		routeSession = ""
	}
	root, routed, err := resolveMailboxRoot(common, routeSession)
	if err != nil {
		return err
	}
	if err := guardMailboxContext(fs, "launch", root, routed, false, common.rootExplicit()); err != nil {
		return err
	}
	for _, agent := range cfg.Agents {
		if err := requireMailbox(root, agent.Handle); err != nil {
			return err
		}
	}
	identity, err := snapshotMailboxDeliveryRoot(root, routed, false)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()

	if *trustDigestFlag != "" {
		if err := guardLaunchTrustOwner(root); err != nil {
			return err
		}
	}
	if err := guardDeclaredTeamLaunch(filepath.Dir(root), session); err != nil {
		return err
	}
	request, err := sessionLaunchRequest(projectRoot, session, deliveryRoot, cfg)
	if err != nil {
		return err
	}
	if common.rootExplicit() {
		request.RootOverride = root
	}
	request.DeclarationDigest = declarationDigest
	request.Launcher = strings.TrimSpace(*launcherFlag)
	request.Fresh, request.AllowFreshFallback = *freshFlag, *allowFreshFlag
	request.ResumeOnly, request.Rebind = *resumeOnlyFlag, *rebindFlag
	request.ApprovePi = *approvePiFlag
	request.ITermTab = *itermTabFlag
	if onLive == launch.OnLiveKeep {
		request.OnLive = make(map[string]string, len(cfg.Agents))
		for _, agent := range cfg.Agents {
			request.OnLive[agent.Handle] = launch.OnLiveKeep
		}
	}
	request.DryRun = *dryRunFlag || *askOwnerFlag
	if *trustDigestFlag != "" {
		request.ConfirmTrust = func(_ launch.Plan, current string) (bool, error) {
			return current == *trustDigestFlag, nil
		}
	}
	// launch writes roster, trust, journal, and backend state: admit before
	// any mutation. --dry-run, --ask-owner and --prepare mutate no launch state and skip admission.
	var admission *zapgate.Handle
	if !request.DryRun && !*prepareFlag {
		var err error
		admission, err = admitZapGate(root)
		if err != nil {
			return err
		}
		defer func() { admission.Release() }()
	}
	request.Admission = admission
	request.AdmissionSource = func() *zapgate.Handle { return admission }
	request.Interactive = interactive
	var ownerErr error
	if interactive {
		reader := launchInput()
		// A person can leave a prompt open indefinitely. Recheck the gate
		// before reconciliation continues, even after a declined prompt.
		confirm := func(question string) (bool, error) {
			ok, err := setupConfirm(reader, question)
			if err == nil && admission != nil {
				admission, err = admitZapGate(root)
			}
			return ok, err
		}
		request.ConfirmTrust = func(plan launch.Plan, digest string) (bool, error) {
			// Only the owner answers the trust question.
			if ownerErr = guardLaunchTrustOwner(root); ownerErr != nil {
				return false, ownerErr
			}
			text, err := launchTrustText(request, plan, digest)
			if err != nil {
				return false, err
			}
			if err := writeStdout("%s", text); err != nil {
				return false, err
			}
			admission.Release()
			return confirm("Trust this declaration and its fresh and resume commands for this session?")
		}
		request.ConfirmRebind = func(binding launch.BindingRecord, foreign bool, evidence string) (launch.RebindDisposition, bool, error) {
			defaultDisposition := string(launch.RebindClose)
			if foreign {
				defaultDisposition = string(launch.RebindLeave)
			}
			admission.Release()
			if evidence != "" {
				if err := writeStdout("%s\n", evidence); err != nil {
					return "", false, err
				}
			}
			value, err := setupPromptLine(reader, "Old resource disposition (close or leave)", defaultDisposition)
			if err != nil {
				return "", false, err
			}
			disposition := launch.RebindDisposition(value)
			confirmed, err := confirm(fmt.Sprintf("Rebind from %s with disposition %s?", binding.Backend, disposition))
			return disposition, confirmed, err
		}
	}
	result, err := launch.Reconcile(request)
	if err != nil {
		return launchCLIError(err)
	}
	if *askOwnerFlag {
		return requestLaunchApproval(root, request, result)
	}
	if ownerErr != nil {
		if request.ResumeOnly {
			if result.Detail != "" {
				ownerErr = fmt.Errorf("%w\n%s", ownerErr, result.Detail)
			}
			if result.Remedy != "" {
				ownerErr = fmt.Errorf("%w\n%s", ownerErr, result.Remedy)
			}
		}
		return ownerErr
	}
	if admission != nil {
		admission.Release()
		admission = nil
	}
	launch.ReportExecutionOutcomes(request.Context, deliveryRoot, &result, launch.ExecutionOutcomeDeadline)
	phoneLinks := linkLaunchPhone(&result, deliveryRoot, cfg)
	if *requireAgentFlag && result.Outcome == launch.OutcomeNoAction && result.AggregateCode == ExitSuccess {
		result.AggregateCode = ExitActionRequired
		result.Reason = launch.ReasonNoAgentLaunched
	}
	if *dryRunFlag && !common.JSON && result.Plan != nil {
		if err := printLaunchPlan(*result.Plan, cfg, result.SemanticDigest, true); err != nil {
			return err
		}
	}
	dialogHooks := dialogHookNotices(cfg.Agents)
	if err := outputLaunchResult(common.JSON, result, phoneLinks, dialogHooks); err != nil {
		return err
	}
	if result.AggregateCode == ExitSuccess {
		return nil
	}
	reason := result.Reason
	if reason == "" {
		reason = "launch did not complete"
	}
	if !common.JSON && len(result.Agents) == 1 && result.Agents[0].Reason != "" && result.Agents[0].Reason == result.Reason {
		reason = result.Agents[0].Handle + ": " + reason
	}
	if result.Detail != "" {
		reason += ": " + result.Detail
	}
	if result.Remedy != "" {
		reason += "\n" + result.Remedy
	}
	switch result.AggregateCode {
	case ExitActionRequired:
		return ActionRequiredError("%s", reason)
	case ExitTimeout:
		return TimeoutError("%s", reason)
	default:
		return WithExitCode(ExitError, errors.New(reason))
	}
}

// trustPlanView is the plan printed at the trust question. Each seat that
// names a role shows the role, the path it was found at, and the file read
// through a symbolic link when that file is elsewhere; none of them is part of
// the plan or its digest, which cover the resolved fields.
type trustPlanView struct {
	launch.Plan
	Agents []trustAgentView `json:"agents"`
}

type trustAgentView struct {
	launch.AgentPlan
	Role             string `json:"role,omitempty"`
	RoleFile         string `json:"role_file,omitempty"`
	RoleFileResolved string `json:"role_file_resolved,omitempty"`
}

func trustPlanWithRoles(plan launch.Plan, cfg launch.ProjectConfig) trustPlanView {
	roles := make(map[string]launch.ProjectAgentConfig, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		roles[agent.Handle] = agent
	}
	view := trustPlanView{Plan: plan, Agents: make([]trustAgentView, len(plan.Agents))}
	for i, agent := range plan.Agents {
		seat := roles[agent.Handle]
		view.Agents[i] = trustAgentView{AgentPlan: agent, Role: seat.Role, RoleFile: seat.RoleFile, RoleFileResolved: seat.RoleFileResolved}
	}
	return view
}

func printLaunchPlan(plan launch.Plan, cfg launch.ProjectConfig, digest string, dryRun bool) error {
	data, err := json.MarshalIndent(trustPlanWithRoles(plan, cfg), "", "  ")
	if err != nil {
		return err
	}
	lines, err := launch.PlanAuthorityLines(plan)
	if err != nil {
		return err
	}
	if err := printAuthorityBlock(lines); err != nil {
		return err
	}
	label := fmt.Sprintf("Launch plan (%s):", digest)
	if dryRun {
		label = fmt.Sprintf("Launch plan (dry-run, %s):", digest)
	}
	return writeStdout("%s\n%s\n", label, data)
}

func projectAuthorityLines(cfg launch.ProjectConfig) []string {
	var lines []string
	for _, agent := range cfg.Agents {
		lines = append(lines, launch.AuthorityLines(agent)...)
	}
	return lines
}

func printAuthorityBlock(lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	if err := writeStdout("Authority:\n"); err != nil {
		return err
	}
	for _, line := range lines {
		if err := writeStdout("  %s\n", line); err != nil {
			return err
		}
	}
	return nil
}

// launchPlace says where a launch opened its new layout. Seats that joined
// a layout that was already open open in that layout, so they get no place.
// The words follow what each backend opens: Rex opens a tab, tmux a tmux
// window, and cmux a workspace that does not take the focus.
func launchPlace(result launch.ReconcileResult) string {
	if result.Outcome != launch.OutcomeCreated || result.Joined {
		return ""
	}
	switch result.Placement.Effective.Target {
	case launch.PlacementTargetNewWindow:
		switch result.Backend {
		case launch.LauncherRex:
			return " in a new tab"
		case launch.LauncherTMux:
			return " in a new tmux window"
		}
		return " in a new window"
	case launch.PlacementTargetCurrentWindow:
		if result.Backend == launch.LauncherCMux {
			return " in a new cmux workspace"
		}
		return " in the current window"
	case launch.PlacementTargetSession:
		return " in a new " + result.Backend + " session"
	}
	return ""
}

func projectPlacement(cfg launch.ProjectConfig) *launch.Placement {
	// An empty target lets ResolvePlacement fill the backend's legacy default
	// (Ghostty new_window, tmux session, cmux current). A declared
	// current_window names no pane: the backend names the one that runs the
	// launch.
	target := cfg.Layout.Target
	if cfg.HasConsultants() {
		return &launch.Placement{Target: target, Layout: launch.PlacementLayoutMain, ConsultantNs: cfg.ConsultantNs()}
	}
	if cfg.Layout.Type == launch.LayoutMain {
		return &launch.Placement{Target: target, Layout: launch.PlacementLayoutMain}
	}
	if target == "" {
		return nil
	}
	return &launch.Placement{Target: target, Layout: launch.PlacementLayoutColumns}
}

func defaultLaunchAdapters(cfg launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
	adapters := make(map[string]launch.HarnessAdapter, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		if agent.Adapter == launch.ACPProvider {
			adapters[agent.Adapter] = launch.NewACPAdapter(launchAMQPath())
			continue
		}
		if agent.Adapter == launch.OpenCodeProvider {
			adapters[agent.Adapter] = launch.NewOpenCodeAdapter(launchAMQPath(), agent.Command...)
			continue
		}
		provider, err := launch.ManagedProvider(agent.Adapter)
		if err != nil {
			return nil, err
		}
		switch provider {
		case launch.ClaudeProvider:
			adapters[agent.Adapter] = launch.NewClaudeAdapter(agent.Command[0])
		case launch.CodexProvider:
			adapters[agent.Adapter] = codexlaunch.New(agent.Command[0])
		case launch.CursorProvider:
			adapters[agent.Adapter] = launch.NewCursorAdapter(agent.Command[0])
		case launch.GrokProvider:
			adapters[agent.Adapter] = launch.NewGrokAdapter(agent.Command[0])
		case launch.AgyProvider:
			adapters[agent.Adapter] = launch.NewAgyAdapter(agent.Command[0])
		case launch.PiProvider:
			adapters[agent.Adapter] = launch.NewPiAdapter(agent.Command[0])
		}
	}
	return adapters, nil
}

type launchAgentOutput struct {
	launch.AgentReconcileResult
	PhoneLink *phoneLinkResult `json:"phone_link,omitempty"`
}

type launchResultOutput struct {
	launch.ReconcileResult
	Agents      []launchAgentOutput `json:"agents"`
	DialogHooks []dialogHookNotice  `json:"dialog_hooks,omitempty"`
}

func outputLaunchResult(jsonOutput bool, result launch.ReconcileResult, phoneLinks map[string]*phoneLinkResult, dialogHooks []dialogHookNotice) error {
	for i := range result.Agents {
		if result.Agents[i].PiBridgeNotice != "" {
			result.Agents[i].PiBridgeNotice += launch.PiBridgeRemedy(cliVersion)
		}
	}
	if jsonOutput {
		out := launchResultOutput{ReconcileResult: result, DialogHooks: dialogHooks}
		if result.Agents != nil {
			out.Agents = make([]launchAgentOutput, len(result.Agents))
			for i, agent := range result.Agents {
				out.Agents[i] = launchAgentOutput{AgentReconcileResult: agent, PhoneLink: phoneLinks[agent.Handle]}
			}
		}
		return writeJSON(os.Stdout, out)
	}
	if len(result.External) > 0 {
		if err := writeStdout("Skipped external mailboxes: %s\n", strings.Join(result.External, ", ")); err != nil {
			return err
		}
	}
	if result.Backend != "" {
		if err := writeStdout("Session %s: %s via %s%s\n", result.Session, result.Outcome, result.Backend, launchPlace(result)); err != nil {
			return err
		}
		if result.Placement.ReasonCode == launch.PlacementFallbackReason {
			if err := writeStdout("Layout fallback: backend %s does not support main; using default columns\n", result.Backend); err != nil {
				return err
			}
		}
	}
	decisions := make(map[string]string, len(result.Seats))
	for _, seat := range result.Seats {
		decisions[seat.Handle] = ", " + seat.Decision
	}
	for _, agent := range result.Agents {
		if err := writeStdout("  %s: %s%s", agent.Handle, agent.ConversationDisposition, decisions[agent.Handle]); err != nil {
			return err
		}
		if agent.RecoveredPane != "" {
			if err := writeStdout(" pane %s, conversation %s", agent.RecoveredPane, agent.ResumedID); err != nil {
				return err
			}
		}
		// The command also prints the aggregate refusal with its seat prefix.
		if agent.Reason != "" && agent.Reason != result.Reason && result.Reason != "seat "+agent.Handle+": "+agent.Reason {
			if err := writeStdout(" (%s)", agent.Reason); err != nil {
				return err
			}
		}
		if err := writeStdout("\n"); err != nil {
			return err
		}
	}
	for _, agent := range result.Agents {
		if agent.TerminalOnlyReason != "" {
			if err := writeStdout("  %s: Buzz approvals: terminal only: %s\n", agent.Handle, agent.TerminalOnlyReason); err != nil {
				return err
			}
		}
		if agent.PiBridgeNotice != "" && agent.PiBridgeNotice != agent.Reason {
			if err := writeStdout("  %s: %s\n", agent.Handle, agent.PiBridgeNotice); err != nil {
				return err
			}
		}
		if agent.Warning != "" {
			if err := writeStdout("  %s: %s\n", agent.Handle, sanitizeForTTY(agent.Warning)); err != nil {
				return err
			}
		}
		if phoneLink := phoneLinks[agent.Handle]; phoneLink != nil {
			line := "phone: " + phoneLink.State
			if phoneLink.State == phoneLinkLinked && phoneLink.Name != "" {
				line = "phone: " + phoneLink.Name
			} else if phoneLink.Reason != "" {
				line += " (" + phoneLink.Reason + ")"
			}
			if err := writeStdout("  %s: %s\n", agent.Handle, line); err != nil {
				return err
			}
		}
		if agent.ApprovalReviewer != "" {
			if err := writeStdout("  %s: %s\n", agent.Handle, launch.CodexReviewerLine(agent.ApprovalReviewer)); err != nil {
				return err
			}
		}
	}
	if result.Recovery != nil && result.Recovery.Evidence != "" && result.AggregateCode != ExitSuccess {
		if err := writeStdout("Recovery: %s: %s\n", result.Recovery.Status, result.Recovery.Evidence); err != nil {
			return err
		}
	}
	if result.Evidence != "" {
		if err := writeStdout("Observed: %s\n", sanitizeForTTY(result.Evidence)); err != nil {
			return err
		}
	}
	for _, command := range result.Commands {
		if err := writeStdout("  %s\n", command.Line); err != nil {
			return err
		}
	}
	return printDialogHookNotices(dialogHooks)
}

// launchCLIError keeps uncertain native acquisition actionable at every
// public launch entry point rather than converting it into a generic failure.
func launchCLIError(err error) error {
	var worktreeErr *launch.WorktreeError
	if errors.As(err, &worktreeErr) {
		return ActionRequiredError("%s", err)
	}
	if errors.Is(err, launch.ErrCodexAcquisitionUncertain) || errors.Is(err, launch.ErrCodexExecutionRecoveryRequired) ||
		errors.Is(err, launch.ErrCodexConversationProvenance) {
		return ActionRequiredError("%s", err)
	}
	return err
}

func sessionLaunchRequest(projectRoot, session string, deliveryRoot *fsq.DeliveryRoot, cfg launch.ProjectConfig) (launch.ReconcileRequest, error) {
	local := launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherCommands}}
	localPath := filepath.Join(projectRoot, setupLocalConfigPath)
	if parsed, _, exists, loadErr := loadOptionalLocalConfig(localPath); loadErr != nil {
		return launch.ReconcileRequest{}, loadErr
	} else if exists {
		local = parsed
	}
	stateDir, err := launchStateDir()
	if err != nil {
		return launch.ReconcileRequest{}, err
	}
	trust, err := launch.OpenSessionTrustStore(stateDir, projectRoot, "", deliveryRoot.Base())
	if err != nil {
		return launch.ReconcileRequest{}, ActionRequiredError("open launch trust store: %v", err)
	}
	adapters, err := launchAdapters(cfg)
	if err != nil {
		return launch.ReconcileRequest{}, WithExitCode(ExitUsage, err)
	}
	host, _ := launchHostname()
	request := launch.ReconcileRequest{
		ProjectRoot: projectRoot, Session: session, AMQPath: launchAMQPath(), Root: deliveryRoot,
		Config: cfg, Preferences: local.LauncherPreference,
		Placement: projectPlacement(cfg), Backends: launchBackends(), Adapters: adapters,
		CheckSeatRuntime: func(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
			return checkManagedSeatRuntime(ticket, state, deliveryRoot.Base())
		},
		CheckReplacementExecutable: refuseNodeLaunchedCodex,
		TrustStore:                 trust,
		TrustDeclaration:           true,
		GateWarningOutput:          os.Stderr,
		HostIdentity:               launchHostIdentity(host),
		Preflight: func() error {
			return guardDeclaredTeamLaunch(filepath.Dir(deliveryRoot.Base()), session)
		},
		NativeConversationInspectors: map[string]launch.NativeConversationInspector{
			launch.ClaudeProvider: adoption.NewClaude(),
			launch.PiProvider:     adoption.NewPi(),
			launch.AgyProvider:    adoption.NewAgy(),
		},
	}
	return request, nil
}
