package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runSession(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("session"))
	}
	switch args[0] {
	case "create":
		return runSessionCreate(args[1:])
	case "list":
		return runSessionList(args[1:])
	case "resume":
		if len(args) == 1 || (len(args) > 1 && isHelp(args[1])) {
			return runLaunchEngine([]string{"--help"}, launchCLIOptions{resumeOnly: true})
		}
		name, remaining, err := peelSessionResumeName(args[1:])
		if err != nil {
			return err
		}
		return runSessionResume(name, remaining)
	default:
		return formatUnknownSubcommand("session", args[0])
	}
}

func peelSessionResumeName(args []string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", nil, UsageError("session name required (e.g., amq session resume feature-x)")
	}
	if err := validateSessionName(args[0]); err != nil {
		return "", nil, UsageError("session name: %v", err)
	}
	return args[0], args[1:], nil
}

type sessionExistsError struct {
	Name string
	Path string
}

func (e *sessionExistsError) Error() string {
	return fmt.Sprintf("session %q already exists at %s", e.Name, e.Path)
}

type sessionCreateResult struct {
	Name   string   `json:"name"`
	Path   string   `json:"path"`
	Agents []string `json:"agents"`
}

func runSessionCreate(args []string) error {
	fs := flag.NewFlagSet("session create", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq session create <name> [options]",
		"Create a named session and its roster mailboxes under the base root.",
		"Canonical names only ([a-z0-9_-]+). Existing sessions fail loudly; create is never silent.")
	name, flagArgs, peelErr := peelSessionCreateName(fs, args)
	if peelErr != nil {
		flagArgs = args
	}
	if handled, err := parseFlags(fs, flagArgs, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if peelErr != nil {
		return peelErr
	}
	if err := validateSessionName(name); err != nil {
		return err
	}

	base, err := sessionCreateBaseRoot(common.Root)
	if err != nil {
		return err
	}

	// session create publishes a new child root and roster mailboxes: admit
	// before any mutation.
	admission, err := admitZapGate(base)
	if err != nil {
		return err
	}
	defer admission.Release()

	agents, fromLaunch, err := loadSessionCreateAgents(base)
	if err != nil {
		return err
	}
	var roster []string
	if fromLaunch {
		roster = agents
	}
	created, err := provisionNewNamedSession(base, name, agents, roster)
	if err != nil {
		var exists *fsq.DirectChildExistsError
		if errors.As(err, &exists) {
			return &sessionExistsError{Name: name, Path: filepath.Join(base, name)}
		}
		return err
	}
	if agents == nil {
		agents = []string{}
	}
	// If the base is a registered zap slot, stamp the new child with the
	// same binding.
	if admission.Env() != "" {
		if err := zapgate.StampChild(base, created, admission.Env(), admission.Incarnation()); err != nil {
			return fmt.Errorf("stamp child binding: %w", err)
		}
	}
	result := sessionCreateResult{Name: name, Path: created, Agents: agents}
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	return writeStdout("Created session %q at %s\n", name, created)
}

type sessionListEntry struct {
	Reboot        *launch.RebootState   `json:"reboot,omitempty"`
	Name          string                `json:"name"`
	Path          string                `json:"path"`
	Kind          string                `json:"kind"`
	Agents        []string              `json:"agents"`
	AgentDetails  []sessionAgentInfo    `json:"agent_details"`
	Hint          string                `json:"hint"`
	Conversations []sessionConversation `json:"conversations"`
}

// sessionAgentInfo annotates each mailbox of a session or of the base queue
// whose name is an inspectable handle with its registration and layout.
type sessionAgentInfo struct {
	Handle string `json:"handle"`
	agentRegistrationJSON
	MailboxStatus string   `json:"mailbox_status"`
	MailboxIssues []string `json:"mailbox_issues,omitempty"`
}

// sessionListBase is the base queue's own mailboxes. It is not a session and
// has no name to pass to --session.
type sessionListBase struct {
	Path         string             `json:"path"`
	Agents       []string           `json:"agents"`
	AgentDetails []sessionAgentInfo `json:"agent_details"`
}

type sessionSkipEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type sessionListResult struct {
	Sessions []sessionListEntry `json:"sessions"`
	Base     *sessionListBase   `json:"base,omitempty"`
	Skipped  []sessionSkipEntry `json:"skipped,omitempty"`
}

func runSessionList(args []string) error {
	fs := flag.NewFlagSet("session list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq session list [options]",
		"List named sessions under the base root.",
		"Canonical sessions are listed normally. Safe legacy roots are marked legacy_name with an exact --root hint.",
		"--json includes reboot.status and reboot.reason for each canonical session.",
		"--json adds conversations[] per session: {handle, provider, id, state, source}, the harness sessions that exact AMQ records tie to an agent. source is launch (managed launch record), codex-thread (the Codex thread coop exec created), exec-pid (the Claude Code process coop exec became, joined with Claude's sessions/<pid>.json), or remote (an amq-remote binding of that process). state is ready, revoked (a later coop exec replaced it; listed for 7 days), or uncertain. Nothing is inferred from a cwd.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}

	result := sessionListResult{Sessions: []sessionListEntry{}}
	sources := loadConversationSources(time.Now())
	host, _ := launchHostname()
	backends := launchBackends()
	for _, entry := range entries {
		item, skipped, skip := classifySessionChild(base, entry.Name())
		if skip {
			result.Skipped = append(result.Skipped, skipped)
			continue
		}
		if common.JSON && item.Kind == sessionKindCanonical {
			state := sessionRebootStatus(item.Path, host, backends)
			item.Reboot = &state
		}
		item.AgentDetails = sessionAgentDetails(inventoryDeliveryRoot(item.Path, base))
		item.Conversations = sources.forSession(item.Path, item.Agents)
		result.Sessions = append(result.Sessions, item)
	}
	if baseScope := inventoryDeliveryRoot(base, ""); len(baseScope.Agents) > 0 {
		result.Base = &sessionListBase{Path: base, Agents: listSessionAgents(base), AgentDetails: sessionAgentDetails(baseScope)}
	}
	sort.Slice(result.Sessions, func(i, j int) bool {
		return result.Sessions[i].Name < result.Sessions[j].Name
	})
	sort.Slice(result.Skipped, func(i, j int) bool {
		return result.Skipped[i].Name < result.Skipped[j].Name
	})

	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	if len(result.Sessions) == 0 && result.Base == nil {
		return writeStdoutLine("No sessions found.")
	}
	width := 0
	for _, item := range result.Sessions {
		if len(item.Name) > width {
			width = len(item.Name)
		}
	}
	if result.Base != nil {
		if err := writeStdout("  %-*s  %s\n", width, "(base root)", sessionAgentsText(result.Base.AgentDetails)); err != nil {
			return err
		}
	}
	for _, item := range result.Sessions {
		agents := sessionAgentsText(item.AgentDetails)
		if item.Kind == sessionKindLegacy {
			if err := writeStdout("  %-*s  (legacy_name)  use: %s\n", width, item.Name, item.Hint); err != nil {
				return err
			}
			continue
		}
		if err := writeStdout("  %-*s  %s\n", width, item.Name, agents); err != nil {
			return err
		}
	}
	return nil
}

func sessionBaseRoot(root string) (string, error) {
	base := absPath(baseRootOf(resolveRoot(root)))
	if !dirExists(base) {
		return "", NotFoundError("base root not found at %s", base)
	}
	return base, nil
}

func sessionCreateBaseRoot(root string) (string, error) {
	base := absPath(baseRootOf(resolveRoot(root)))
	if dirExists(base) {
		return base, nil
	}
	_, err := findAndLoadAmqrc()
	if errors.Is(err, errAmqrcNotFound) {
		return "", NotFoundError("base root not found at %s; run 'amq setup' or 'amq coop init'", base)
	}
	if err != nil {
		return "", err
	}
	if err := fsq.EnsureRootDirs(base); err != nil {
		return "", fmt.Errorf("failed to create base root %q: %w", base, err)
	}
	return base, nil
}

// loadSessionCreateAgents returns the handles a new session provisions and
// whether they came from the project's launch.json. Launch handles are
// declared in the session itself; base roster handles are already declared
// by the base.
func loadSessionCreateAgents(base string) ([]string, bool, error) {
	if handles, ok, err := loadLaunchRosterHandles(); err != nil {
		return nil, false, err
	} else if ok {
		return handles, true, nil
	}
	cfg, err := config.LoadConfig(filepath.Join(base, "meta", "config.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return cfg.Agents, false, nil
}

func loadLaunchRosterHandles() ([]string, bool, error) {
	parsed, ok, err := loadProjectLaunchConfig()
	if err != nil || !ok {
		return nil, ok, err
	}
	handles := make([]string, 0, len(parsed.Agents))
	for _, agent := range parsed.Agents {
		handle := strings.TrimSpace(agent.Handle)
		normalized, err := normalizeHandle(handle)
		if err != nil {
			return nil, false, fmt.Errorf("launch.json roster handle %q: %w", handle, err)
		}
		handles = append(handles, normalized)
	}
	return handles, true, nil
}

func peelSessionCreateName(fs *flag.FlagSet, args []string) (string, []string, error) {
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			if i+1 >= len(args) {
				return "", nil, UsageError("session name required (e.g., amq session create feature-x)")
			}
			name := args[i+1]
			rest := append(append([]string{}, args[:i]...), args[i+2:]...)
			return name, rest, nil
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			span := sessionCreateFlagSpan(fs, arg)
			if i+span > len(args) {
				break
			}
			i += span
			continue
		}
		rest := append(append([]string{}, args[:i]...), args[i+1:]...)
		return arg, rest, nil
	}
	return "", nil, UsageError("session name required (e.g., amq session create feature-x)")
}

func sessionCreateFlagSpan(fs *flag.FlagSet, arg string) int {
	name := strings.TrimLeft(arg, "-")
	if strings.Contains(name, "=") {
		return 1
	}
	fl := fs.Lookup(name)
	if fl == nil {
		return 1
	}
	type boolFlag interface {
		IsBoolFlag() bool
	}
	if bf, ok := fl.Value.(boolFlag); ok && bf.IsBoolFlag() {
		return 1
	}
	return 2
}

func classifySessionChild(base, name string) (sessionListEntry, sessionSkipEntry, bool) {
	path := filepath.Join(base, name)
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	skip := func(reason string) (sessionListEntry, sessionSkipEntry, bool) {
		return sessionListEntry{}, sessionSkipEntry{Name: name, Path: abs, Reason: reason}, true
	}
	info, err := os.Lstat(path)
	if err != nil {
		return skip("unreadable")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return skip("symlink")
	}
	if !info.IsDir() {
		return skip("not_a_directory")
	}
	agentsDir := filepath.Join(path, "agents")
	agentsInfo, err := os.Lstat(agentsDir)
	if err != nil || !agentsInfo.IsDir() || agentsInfo.Mode()&os.ModeSymlink != 0 {
		return skip("not_a_session")
	}

	agents := listSessionAgents(path)
	switch {
	case isCanonicalSessionName(name):
		return sessionListEntry{
			Name:   name,
			Path:   abs,
			Kind:   sessionKindCanonical,
			Agents: agents,
		}, sessionSkipEntry{}, false
	case isSafeLegacySessionName(name):
		return sessionListEntry{
			Name:   name,
			Path:   abs,
			Kind:   sessionKindLegacy,
			Agents: agents,
			Hint:   fmt.Sprintf("amq list --root %s", abs),
		}, sessionSkipEntry{}, false
	default:
		return skip("non_canonical_name")
	}
}

func listSessionAgents(sessionRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(sessionRoot, "agents"))
	if err != nil {
		return []string{}
	}
	var agents []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		agents = append(agents, entry.Name())
	}
	sort.Strings(agents)
	if agents == nil {
		return []string{}
	}
	return agents
}

func sessionAgentDetails(scope agentInventoryScope) []sessionAgentInfo {
	details := make([]sessionAgentInfo, 0, len(scope.Agents))
	for _, row := range scope.Agents {
		details = append(details, sessionAgentInfo{
			Handle:                row.Handle,
			agentRegistrationJSON: row.Registration.JSON(),
			MailboxStatus:         inventoryMailboxStatus(row),
			MailboxIssues:         row.MailboxIssues,
		})
	}
	return details
}

func sessionAgentsText(details []sessionAgentInfo) string {
	parts := make([]string, 0, len(details))
	for _, agent := range details {
		part := agent.Handle
		if agent.RegistrationStatus != registrationDeclared {
			part += " [" + string(agent.RegistrationStatus) + "]"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}
