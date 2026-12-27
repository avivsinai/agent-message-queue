package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// routeRefusal rewrites the peer-not-configured routing refusal with its one
// remedy and the project's obligation expiry, under the not-found exit code:
// the peer entry is a resource this project's .amqrc does not have. Every
// other route error keeps its own shape.
func routeRefusal(err error) error {
	if pec, ok := route.PeerNotConfigured(err); ok {
		return exitcode.NotFoundError("%s", pec.Message(thread.DefaultObligationMaxAge))
	}
	return err
}

type routeExplainResult struct {
	SchemaVersion int  `json:"schema_version"`
	Routable      bool `json:"routable"`
	// Registration is the recipient's registration status in the delivery
	// root. It is independent of Routable: an unregistered handle can still
	// be routable. RegistrationDiagnostics names what kept that status from
	// being complete (an unreadable roster, an invalid identity record) and
	// changes neither Registration nor Routable.
	Registration            registrationStatus `json:"registration,omitempty"`
	RegistrationDiagnostics []string           `json:"registration_diagnostics,omitempty"`
	Argv                    []string           `json:"argv"`
	DisplayCommand          string             `json:"display_command"`
	SourceRoot              string             `json:"source_root"`
	// RootSource names where the source root came from, in the vocabulary
	// of `amq env --json`.
	RootSource string `json:"root_source,omitempty"`
	// SourceConfig is the .amqrc that decided the route: the one whose peers
	// map chose the peer, or else the one that supplied the source root.
	SourceConfig string `json:"source_config,omitempty"`
	// PeerKey is the peers-map key a cross-project route went through.
	PeerKey       string `json:"peer_key,omitempty"`
	DeliveryRoot  string `json:"delivery_root"`
	SourceProject string `json:"source_project"`
	TargetProject string `json:"target_project"`
	SourceSession string `json:"source_session"`
	TargetSession string `json:"target_session"`
	Error         string `json:"error,omitempty"`
}

func runRoute(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("route"))
	}

	switch args[0] {
	case "explain":
		return runRouteExplain(args[1:])
	case "peers":
		return runRoutePeers(args[1:])
	default:
		return formatUnknownSubcommand("route", args[0])
	}
}

func runRouteExplain(args []string) error {
	fs := flag.NewFlagSet("route explain", flag.ContinueOnError)
	toFlag := fs.String("to", "", "Receiver handle")
	projectFlag := fs.String("project", "", "Target peer project name")
	sessionFlag := fs.String("session", "", "Target session")
	fromRootFlag := fs.String("from-root", "", "Source AMQ root to explain from")
	rootFlag := fs.String("root", "", "Source AMQ root to explain from (alias for --from-root)")
	fromCwdFlag := fs.String("from-cwd", "", "Working directory to resolve .amqrc and auto-detection from")
	meFlag := fs.String("me", defaultMe(), "Sender handle (or AM_ME)")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq route explain --to <handle> [--project <project>] [--session <session>] --json",
		"Explains canonical AMQ routing without sending a message.",
		"root_source names where the source root came from (as in 'amq env --json'),",
		"source_config names the .amqrc that decided the route, and peer_key names",
		"the peers-map key a cross-project route went through.",
		"",
		"Examples:",
		"  amq route explain --to codex --json",
		"  amq route explain --to qa --project project-b --session qa --json",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if !*jsonFlag {
		return UsageError("route explain requires --json")
	}
	if strings.TrimSpace(*fromRootFlag) != "" && strings.TrimSpace(*rootFlag) != "" {
		return UsageError("--from-root and --root are mutually exclusive")
	}

	restore, err := chdirForRouteExplain(*fromCwdFlag)
	if err != nil {
		result := newRouteExplainResult()
		result.Error = err.Error()
		return writeJSON(os.Stdout, result)
	}
	defer restore()

	result := explainRoute(routeExplainOptions{
		Flags:    fs,
		To:       *toFlag,
		Project:  *projectFlag,
		Session:  *sessionFlag,
		FromRoot: firstNonEmpty(*fromRootFlag, *rootFlag),
		Me:       *meFlag,
	})
	return writeJSON(os.Stdout, result)
}

type routeExplainOptions struct {
	Flags    *flag.FlagSet
	To       string
	Project  string
	Session  string
	FromRoot string
	Me       string
}

func explainRoute(opts routeExplainOptions) routeExplainResult {
	result := newRouteExplainResult()

	source, me, err := resolveRouteSource(opts.FromRoot, opts.Me)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	sourceRoot := source.Root
	result.SourceRoot = sourceRoot
	result.RootSource = string(source.Source)
	result.SourceConfig = source.ConfigPath
	result.SourceProject = resolveProject(sourceRoot)
	result.SourceSession = resolveSessionName(sourceRoot)

	me, err = normalizeHandle(me)
	if err != nil {
		result.Error = fmt.Sprintf("--me: %v", err)
		return result
	}

	targetProject := strings.TrimSpace(opts.Project)
	targetSession := strings.TrimSpace(opts.Session)
	rawTo := strings.TrimSpace(opts.To)
	if targetProject == "" && rawTo != "" && strings.Contains(rawTo, "@") {
		if handle, project, session, ok := parseInlineRecipient(rawTo); ok {
			rawTo = handle
			targetProject = project
			if targetSession == "" {
				targetSession = session
			}
		}
	}
	result.TargetProject = targetProject
	result.TargetSession = targetSession

	recipients, err := splitRecipients(rawTo)
	if err != nil {
		result.Error = fmt.Sprintf("--to: %v", err)
		return result
	}
	recipients = dedupeStrings(recipients)
	if len(recipients) != 1 {
		result.Error = fmt.Sprintf("--to requires exactly one recipient for route explain (got %d)", len(recipients))
		return result
	}
	target := recipients[0]

	// Validate the source context exactly as the emitted send will. An explicit
	// --from-root confirms the cwd choice, but it does not waive an active pin or
	// cross-tree mismatch. Cross-project routing disambiguates the cwd boundary;
	// a target session never authorizes a mismatched source.
	explicitRoot := strings.TrimSpace(opts.FromRoot) != ""
	crossProject := targetProject != ""
	if err := guardPinnedSourceContextJSON(opts.Flags, "send", sourceRoot, crossProject, explicitRoot); err != nil {
		result.Error = err.Error()
		return result
	}

	plan, err := routeWalker().PlanDelivery(sourceRoot, targetProject, targetSession, route.DeliveryOptions{
		MirrorPeerSession: true,
	})
	if err != nil {
		result.TargetSession = plan.TargetSession
		result.Error = err.Error()
		return result
	}
	if err := validatePlannedMailbox(plan, target); err != nil {
		result.TargetSession = plan.TargetSession
		result.Error = err.Error()
		return result
	}

	result.Routable = true
	result.DeliveryRoot = plan.DeliveryRoot
	if plan.PeerBaseRoot != "" {
		result.PeerKey = plan.TargetProject
		result.SourceConfig = plan.SourceConfigPath
	}
	deliveryBase := plan.PeerBaseRoot
	if targetProject == "" {
		deliveryBase = classifyRoot(plan.DeliveryRoot)
	}
	registration := roster.ClassifyAt(roster.For(plan.DeliveryRoot, deliveryBase), plan.DeliveryRoot, target).JSON()
	result.Registration = registration.RegistrationStatus
	result.RegistrationDiagnostics = registration.RegistrationDiagnostics
	if plan.SourceProject != "" {
		result.SourceProject = plan.SourceProject
	}
	result.TargetSession = plan.TargetSession
	if result.TargetProject == "" {
		result.TargetProject = targetProject
	}
	if result.TargetSession == "" {
		result.TargetSession = result.SourceSession
	}
	result.Argv = buildRouteArgv(sourceRoot, me, target, targetProject, plan.TargetSession)
	result.DisplayCommand = displayCommand(result.Argv)
	return result
}

func newRouteExplainResult() routeExplainResult {
	return routeExplainResult{
		SchemaVersion: 1,
		Argv:          []string{},
	}
}

// routeSource is a resolved source root and where it came from.
type routeSource struct {
	Root       string
	Source     rootSource
	ConfigPath string
}

func resolveRouteSource(fromRoot, meFlag string) (source routeSource, me string, err error) {
	if strings.TrimSpace(fromRoot) != "" {
		source = routeSource{Root: resolveRoot(fromRoot), Source: rootSourceFlag}
		me = strings.TrimSpace(meFlag)
		if me == "" {
			return source, "", fmt.Errorf("--me is required (or set AM_ME)")
		}
		return source, me, nil
	}

	root, kind, configPath, resolvedMe, err := resolveEnvConfigWithProvenance("", meFlag)
	if err != nil {
		return routeSource{}, "", err
	}
	source = routeSource{Root: resolveRoot(root), Source: kind, ConfigPath: configPath}
	if strings.TrimSpace(resolvedMe) == "" {
		return source, "", fmt.Errorf("--me is required (or set AM_ME)")
	}
	return source, resolvedMe, nil
}

func validatePlannedMailbox(plan route.DeliveryPlan, target string) error {
	identity, err := fsq.SnapshotDeliveryRoot(plan.DeliveryRoot)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(plan.DeliveryRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	layoutErr := fsq.ValidateExistingMailboxLayout(root, target)
	if plan.TargetProject != "" {
		return layoutErr
	}

	pin, err := loadSessionPin()
	if err != nil {
		return err
	}
	authorization, cleanup, err := openLocalMailboxAuthorization(root, plan.DeliveryRoot, pin, false, false)
	if err != nil {
		return err
	}
	defer cleanup()
	if authorization == nil {
		return layoutErr
	}
	if layoutErr == nil {
		return nil
	}
	return validateAuthorizedLocalMailbox(root, authorization, target)
}

func buildRouteArgv(sourceRoot, me, target, targetProject, targetSession string) []string {
	// Keep argv self-contained for tooling; display_command is presentation only.
	argv := []string{"amq", "send", "--root", sourceRoot, "--me", me, "--to", target}
	if targetProject != "" {
		argv = append(argv, "--project", targetProject)
	}
	if targetSession != "" {
		argv = append(argv, "--session", targetSession)
	}
	return argv
}

func displayCommand(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, arg := range argv {
		parts = append(parts, shellQuotePosix(arg))
	}
	return strings.Join(parts, " ")
}

func chdirForRouteExplain(fromCwd string) (func(), error) {
	fromCwd = strings.TrimSpace(fromCwd)
	if fromCwd == "" {
		return func() {}, nil
	}
	info, err := os.Stat(fromCwd)
	if err != nil {
		return nil, fmt.Errorf("--from-cwd: %v", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("--from-cwd is not a directory: %s", fromCwd)
	}
	oldWd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(fromCwd); err != nil {
		return nil, fmt.Errorf("--from-cwd: %v", err)
	}
	return func() { _ = os.Chdir(oldWd) }, nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

type routePeersResult struct {
	SchemaVersion int    `json:"schema_version"`
	SourceRoot    string `json:"source_root"`
	route.PeerGraph
	Error string `json:"error,omitempty"`
}

func runRoutePeers(args []string) error {
	fs := flag.NewFlagSet("route peers", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "Source AMQ root (default: resolved like other commands)")
	depthFlag := fs.Int("depth", route.DefaultPeerDepth, fmt.Sprintf("Follow peers' own .amqrc this many hops (1-%d)", route.MaxPeerDepth))
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq route peers [--depth N] [--json]",
		"Lists each peer in this project's .amqrc peers map and whether it can answer.",
		"status is ok, unreadable, missing_root, or no_amqrc. reply_back is yes only",
		"when the peer's .amqrc lists this project under its exact project name and",
		"that entry is this project's base root; with no, replies from that peer fail.",
		fmt.Sprintf("--depth follows the peers' own .amqrc, visiting each project once (at most %d).", route.MaxPeerProjects),
		"Reads only .amqrc files and base roots, never message files.",
		"",
		"Examples:",
		"  amq route peers",
		"  amq route peers --depth 2 --json",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *depthFlag < 1 || *depthFlag > route.MaxPeerDepth {
		return UsageError("--depth must be between 1 and %d", route.MaxPeerDepth)
	}

	result := routePeersResult{SchemaVersion: 1, PeerGraph: route.PeerGraph{Peers: []route.PeerEdge{}}}
	root, _, _, err := resolveEnvConfigWithSource(*rootFlag, "")
	if err == nil {
		result.SourceRoot = resolveRoot(root)
		var graph route.PeerGraph
		if graph, err = routeWalker().Peers(result.SourceRoot, *depthFlag); err == nil {
			result.PeerGraph = graph
		}
	}
	if *jsonFlag {
		if err != nil {
			result.Error = err.Error()
		}
		return writeJSON(os.Stdout, result)
	}
	if err != nil {
		return err
	}
	return writeRoutePeersText(result.PeerGraph)
}

func writeRoutePeersText(graph route.PeerGraph) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)\n", graph.Project, graph.Config)
	if len(graph.Peers) == 0 {
		b.WriteString("  no peers configured\n")
	}
	for _, peer := range graph.Peers {
		name := peer.Name
		if peer.Depth > 1 {
			name = peer.Via + " -> " + peer.Name
		}
		fmt.Fprintf(&b, "  %s  %s  reply_back: %s  %s\n", name, peer.Status, peer.ReplyBack, peer.BaseRoot)
		switch {
		case peer.ReplyBack == route.ReplyBackNo:
			fmt.Fprintf(&b, "    warning: reply_back: no: %s\n", peer.Detail)
		case peer.Status != route.PeerOK && peer.Detail != "":
			fmt.Fprintf(&b, "    %s\n", peer.Detail)
		}
	}
	if graph.Truncated {
		fmt.Fprintf(&b, "  truncated at %d projects\n", route.MaxPeerProjects)
	}
	_, err := os.Stdout.WriteString(b.String())
	return err
}
