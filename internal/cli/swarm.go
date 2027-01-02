package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/swarm"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// validateTeamName checks that a team name is safe and well-formed.
// Team names follow the same rules as agent handles: lowercase alphanumeric
// plus hyphens and underscores, no path traversal.
func validateTeamName(name string) error {
	if name == "" {
		return UsageError("--team is required")
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return UsageError("invalid team name (path traversal not allowed): %s", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return UsageError("invalid team name (allowed: a-z, 0-9, -, _): %s", name)
	}
	return nil
}

func runSwarm(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("swarm"))
	}

	switch args[0] {
	case "list":
		return runSwarmList(args[1:])
	case "join":
		return runSwarmJoin(args[1:])
	case "leave":
		return swarmError(runSwarmLeave(args[1:]))
	case "tasks":
		return runSwarmTasks(args[1:])
	case "claim":
		return swarmError(runSwarmClaim(args[1:]))
	case "complete":
		return swarmError(runSwarmComplete(args[1:]))
	case "fail":
		return swarmError(runSwarmFail(args[1:]))
	case "block":
		return swarmError(runSwarmBlock(args[1:]))
	case "bridge":
		return runSwarmBridge(args[1:])
	default:
		return formatUnknownSubcommand("swarm", args[0])
	}
}

func swarmError(err error) error {
	if errors.Is(err, swarm.ErrNotFound) {
		return WithExitCode(ExitNotFound, err)
	}
	return err
}

// --- list ---

func runSwarmList(args []string) error {
	fs := flag.NewFlagSet("swarm list", flag.ContinueOnError)
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm list [options]",
		"List all discovered Claude Code Agent Teams.",
		"",
		"Scans ~/.claude/teams/ for team configurations.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	teams, err := swarm.DiscoverTeams()
	if err != nil {
		return err
	}

	if *jsonFlag {
		return writeJSON(os.Stdout, teams)
	}

	if len(teams) == 0 {
		return writeStdoutLine("No Agent Teams found in ~/.claude/teams/")
	}

	if err := writeStdoutLine("Agent Teams:"); err != nil {
		return err
	}
	for _, t := range teams {
		if err := writeStdout("  %s  (%d members)  %s\n", t.Name, t.MemberCount, t.ConfigPath); err != nil {
			return err
		}
	}
	return nil
}

// --- join ---

type swarmJoinOutput struct {
	Team    string `json:"team"`
	Name    string `json:"name"`
	AgentID string `json:"agent_id"`
	Type    string `json:"agent_type"`
	Joined  bool   `json:"joined"`
}

func runSwarmJoin(args []string) error {
	fs := flag.NewFlagSet("swarm join", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	meFlag := fs.String("me", defaultMe(), "Agent handle (e.g., codex)")
	typeFlag := fs.String("type", swarm.AgentTypeExternal, "Agent type (external, codex, claude-code)")
	agentIDFlag := fs.String("agent-id", "", "Agent ID (auto-generated if empty)")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm join --team <name> --me <agent> [options]",
		"Register an agent in a Claude Code Agent Team.",
		"",
		"The agent is added to the team's config.json with the specified type.",
		"This makes the agent discoverable by the team lead and other teammates.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	switch *typeFlag {
	case swarm.AgentTypeExternal, swarm.AgentTypeCodex, swarm.AgentTypeClaudeCode:
		// valid
	default:
		return UsageError("invalid --type %q: must be external, codex, or claude-code", *typeFlag)
	}
	if err := requireMe(*meFlag); err != nil {
		return err
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	agentID := *agentIDFlag
	if agentID == "" {
		agentID = swarm.NewExternalAgentID(me)
	}

	member := swarm.Member{
		Name:      me,
		AgentID:   agentID,
		AgentType: *typeFlag,
	}

	if err := swarm.RegisterMember(*teamFlag, member); err != nil {
		return err
	}

	if *jsonFlag {
		return writeJSON(os.Stdout, swarmJoinOutput{
			Team:    *teamFlag,
			Name:    me,
			AgentID: agentID,
			Type:    *typeFlag,
			Joined:  true,
		})
	}

	if err := writeStdout("Joined team %q as %s (id=%s, type=%s)\n", *teamFlag, me, agentID, *typeFlag); err != nil {
		return err
	}
	return nil
}

// --- leave ---

func runSwarmLeave(args []string) error {
	fs := flag.NewFlagSet("swarm leave", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	agentIDFlag := fs.String("agent-id", "", "Agent ID to remove (required)")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm leave --team <name> --agent-id <id>",
		"Deregister an agent from a Claude Code Agent Team.",
		"",
		"Returns the agent's in-progress tasks to pending and unassigned first.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if *agentIDFlag == "" {
		return UsageError("--agent-id is required")
	}

	cfg, err := swarm.LoadTeam(*teamFlag)
	if err != nil {
		return err
	}
	member := cfg.FindMemberByAgentID(*agentIDFlag)
	if member == nil {
		return fmt.Errorf("member with agent ID %q %w in team %q", *agentIDFlag, swarm.ErrNotFound, *teamFlag)
	}
	released, err := swarm.ReleaseTasks(*teamFlag, member.Name, *agentIDFlag)
	if err != nil {
		return err
	}
	if err := swarm.UnregisterMember(*teamFlag, *agentIDFlag); err != nil {
		return err
	}

	if *jsonFlag {
		releasedIDs := make([]string, 0, len(released))
		for _, task := range released {
			releasedIDs = append(releasedIDs, task.ID)
		}
		return writeJSON(os.Stdout, map[string]any{
			"team":           *teamFlag,
			"agent_id":       *agentIDFlag,
			"removed":        true,
			"released_tasks": releasedIDs,
		})
	}

	for _, task := range released {
		title := task.Title
		if title == "" {
			title = task.Subject
		}
		if title != "" {
			if err := writeStdout("Released task %q: %q\n", task.ID, title); err != nil {
				return err
			}
		} else if err := writeStdout("Released task %q\n", task.ID); err != nil {
			return err
		}
	}
	return writeStdout("Left team %q (agent_id=%s)\n", *teamFlag, *agentIDFlag)
}

// --- tasks ---

func runSwarmTasks(args []string) error {
	fs := flag.NewFlagSet("swarm tasks", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	statusFlag := fs.String("status", "", "Filter by status: pending, in_progress, completed, failed, blocked")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm tasks --team <name> [options]",
		"List tasks from the shared Agent Teams task list.",
		"",
		"Tasks are stored at ~/.claude/tasks/{team-name}/.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}

	tasks, err := swarm.ListTasks(*teamFlag)
	if err != nil {
		return err
	}

	// Filter by status if specified
	statusFilter := strings.TrimSpace(*statusFlag)
	if statusFilter != "" {
		switch statusFilter {
		case swarm.TaskStatusPending, swarm.TaskStatusInProgress, swarm.TaskStatusCompleted, swarm.TaskStatusFailed, swarm.TaskStatusBlocked:
			// valid
		default:
			return UsageError("invalid --status %q: must be pending, in_progress, completed, failed, or blocked", statusFilter)
		}
		filtered := make([]swarm.Task, 0, len(tasks))
		for _, t := range tasks {
			if t.Status == statusFilter {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}

	if *jsonFlag {
		return writeJSON(os.Stdout, tasks)
	}

	if len(tasks) == 0 {
		return writeStdoutLine("No tasks found.")
	}

	if err := writeStdout("Tasks for team %q:\n\n", *teamFlag); err != nil {
		return err
	}
	for _, t := range tasks {
		assigned := t.AssignedTo
		if assigned == "" {
			assigned = "(unassigned)"
		}
		if err := writeStdout("  [%s] %s  %s  assigned=%s\n", t.Status, t.ID, t.Title, assigned); err != nil {
			return err
		}
	}
	return nil
}

// --- claim ---

func runSwarmClaim(args []string) error {
	fs := flag.NewFlagSet("swarm claim", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	taskFlag := fs.String("task", "", "Task ID to claim (required)")
	meFlag := fs.String("me", defaultMe(), "Agent handle")
	agentIDFlag := fs.String("agent-id", "", "Agent ID to use as assigned_to (auto-detect from team config)")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm claim --team <name> --task <id> --me <agent>",
		"Claim a task from the shared task list.",
		"",
		"Sets the task status to in_progress and assigns it to the agent.",
		"Uses agent_id from the team config as assigned_to for CC interop.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if *taskFlag == "" {
		return UsageError("--task is required")
	}
	if err := requireMe(*meFlag); err != nil {
		return err
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	assignee := resolveAgentID(*agentIDFlag, *teamFlag, me)

	if err := swarm.ClaimTask(*teamFlag, *taskFlag, assignee); err != nil {
		return err
	}

	if *jsonFlag {
		return writeJSON(os.Stdout, map[string]any{
			"team":        *teamFlag,
			"task":        *taskFlag,
			"assigned_to": assignee,
			"status":      swarm.TaskStatusInProgress,
			"claimed":     true,
		})
	}

	return writeStdout("Claimed task %q in team %q (assigned to %s)\n", *taskFlag, *teamFlag, assignee)
}

// --- complete ---

func runSwarmComplete(args []string) error {
	fs := flag.NewFlagSet("swarm complete", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	taskFlag := fs.String("task", "", "Task ID to complete (required)")
	meFlag := fs.String("me", defaultMe(), "Agent handle")
	agentIDFlag := fs.String("agent-id", "", "Agent ID (auto-detect from team config)")
	evidenceFlag := fs.String("evidence", "", "Evidence JSON object or @file.json")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm complete --team <name> --task <id> --me <agent>",
		"Mark a task as completed in the shared task list.",
		"",
		"Optionally attach structured proof-of-work via --evidence.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if *taskFlag == "" {
		return UsageError("--task is required")
	}
	if err := requireMe(*meFlag); err != nil {
		return err
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	assignee := resolveAgentID(*agentIDFlag, *teamFlag, me)
	evidence, err := parseContext(*evidenceFlag)
	if err != nil {
		return fmt.Errorf("--evidence: %w", err)
	}

	if err := swarm.CompleteTask(*teamFlag, *taskFlag, me, assignee, evidence); err != nil {
		return err
	}

	if *jsonFlag {
		out := map[string]any{
			"team":   *teamFlag,
			"task":   *taskFlag,
			"status": swarm.TaskStatusCompleted,
		}
		if evidence != nil {
			out["evidence"] = evidence
		}
		return writeJSON(os.Stdout, out)
	}

	return writeStdout("Completed task %q in team %q\n", *taskFlag, *teamFlag)
}

func runSwarmFail(args []string) error {
	fs := flag.NewFlagSet("swarm fail", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	taskFlag := fs.String("task", "", "Task ID to fail (required)")
	meFlag := fs.String("me", defaultMe(), "Agent handle")
	agentIDFlag := fs.String("agent-id", "", "Agent ID (auto-detect from team config)")
	reasonFlag := fs.String("reason", "", "Failure reason")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm fail --team <name> --task <id> --me <agent> [options]",
		"Mark a task as failed in the shared task list.",
		"",
		"The current assignee, or any member while the task has no assignee, can fail an in-progress task.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if *taskFlag == "" {
		return UsageError("--task is required")
	}
	if err := requireMe(*meFlag); err != nil {
		return err
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	assignee := resolveAgentID(*agentIDFlag, *teamFlag, me)

	if err := swarm.FailTask(*teamFlag, *taskFlag, me, assignee, *reasonFlag); err != nil {
		return err
	}

	if *jsonFlag {
		out := map[string]any{
			"team":   *teamFlag,
			"task":   *taskFlag,
			"status": swarm.TaskStatusFailed,
		}
		if reason := strings.TrimSpace(*reasonFlag); reason != "" {
			out["reason"] = reason
		}
		return writeJSON(os.Stdout, out)
	}

	return writeStdout("Failed task %q in team %q\n", *taskFlag, *teamFlag)
}

func runSwarmBlock(args []string) error {
	fs := flag.NewFlagSet("swarm block", flag.ContinueOnError)
	teamFlag := fs.String("team", "", "Team name (required)")
	taskFlag := fs.String("task", "", "Task ID to block (required)")
	meFlag := fs.String("me", defaultMe(), "Agent handle")
	agentIDFlag := fs.String("agent-id", "", "Agent ID (auto-detect from team config)")
	reasonFlag := fs.String("reason", "", "Blocking reason")
	jsonFlag := fs.Bool("json", false, "Emit JSON output")

	usage := usageWithFlags(fs, "amq swarm block --team <name> --task <id> --me <agent> [options]",
		"Mark a task as blocked in the shared task list.",
		"",
		"The current assignee, or any member while the task has no assignee, can block an in-progress task.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if *taskFlag == "" {
		return UsageError("--task is required")
	}
	if err := requireMe(*meFlag); err != nil {
		return err
	}
	me, err := normalizeHandle(*meFlag)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	assignee := resolveAgentID(*agentIDFlag, *teamFlag, me)

	if err := swarm.BlockTask(*teamFlag, *taskFlag, me, assignee, *reasonFlag); err != nil {
		return err
	}

	if *jsonFlag {
		out := map[string]any{
			"team":   *teamFlag,
			"task":   *taskFlag,
			"status": swarm.TaskStatusBlocked,
		}
		if reason := strings.TrimSpace(*reasonFlag); reason != "" {
			out["reason"] = reason
		}
		return writeJSON(os.Stdout, out)
	}

	return writeStdout("Blocked task %q in team %q\n", *taskFlag, *teamFlag)
}

// resolveAgentID returns the explicit agent ID if provided, or looks up
// the agent's ID from the team config by name. Falls back to the handle
// if the team config isn't available or the agent isn't registered.
func resolveAgentID(explicit, teamName, handle string) string {
	if explicit != "" {
		return explicit
	}
	cfg, err := swarm.LoadTeam(teamName)
	if err != nil {
		_ = writeStderr("warning: could not load team config for %q: %v; falling back to handle %q\n", teamName, err, handle)
		return handle
	}
	member := cfg.FindMemberByName(handle)
	if member == nil {
		_ = writeStderr("warning: agent %q not found in team %q config; falling back to handle\n", handle, teamName)
		return handle
	}
	return member.AgentID
}

// --- bridge ---

var (
	runPreparedSwarmBridge    = executeSwarmBridge
	runSwarmFromStore         = selfupgrade.RunFromStore
	writeSwarmBridgeStartJSON = writeSwarmBridgeStart
)

func runSwarmBridge(args []string) error {
	fs := flag.NewFlagSet("swarm bridge", flag.ContinueOnError)
	common := addCommonFlags(fs)
	teamFlag := fs.String("team", "", "Team name (required)")
	agentIDFlag := fs.String("agent-id", "", "Agent Teams agent_id (auto-detect from team config)")
	pollFlag := fs.Bool("poll", false, "Use polling instead of fsnotify")
	pollIntervalFlag := fs.Duration("poll-interval", 3*time.Second, "Poll interval for task changes (polling mode)")
	noSelfUpgradeFlag := fs.Bool("no-self-upgrade", false, "keep the current binary when a newer release is installed")

	usage := usageWithFlags(fs, "amq swarm bridge --team <name> --me <agent> [options]",
		"Run the swarm bridge process.",
		"",
		"Watches the Agent Teams task list for changes relevant to the",
		"specified agent and delivers notifications via AMQ.",
		"",
		"The bridge translates between Claude Code Agent Teams' shared task",
		"list and AMQ's Maildir-based messaging, enabling Codex agents to",
		"participate in the swarm.",
		"",
		"Run this alongside the Codex agent session. Press Ctrl+C to stop.")

	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	// Validate interval early to avoid panics in polling fallback paths.
	pollInterval := *pollIntervalFlag
	if pollInterval < 0 {
		return UsageError("--poll-interval must be >= 0")
	}
	// Treat 0 as "use default" for consistency with swarm.RunBridge.
	if pollInterval == 0 {
		pollInterval = 3 * time.Second
	}

	if err := validateTeamName(*teamFlag); err != nil {
		return err
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}

	root := resolveRoot(common.Root)
	if root == "" || !dirExists(root) {
		return fmt.Errorf("AMQ root %q does not exist (run 'amq init' first)", root)
	}
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}
	// Writer lease: hold LOCK_SH on zap-writers.lock for the process lifetime.
	lease, lerr := zapgate.AcquireWriterLease(root)
	if lerr != nil {
		return lerr
	}
	defer lease.Release()

	// Auto-detect agent_id from team config
	agentID := *agentIDFlag
	if agentID == "" {
		cfg, err := swarm.LoadTeam(*teamFlag)
		if err != nil {
			return fmt.Errorf("load team config: %w (is the agent registered? try: amq swarm join --team %s --me %s)", err, *teamFlag, me)
		}
		member := cfg.FindMemberByName(me)
		if member == nil {
			return fmt.Errorf("agent %q not found in team %q (try: amq swarm join --team %s --me %s)", me, *teamFlag, *teamFlag, me)
		}
		agentID = member.AgentID
	}

	cfg := swarm.BridgeConfig{
		TeamName:      *teamFlag,
		AgentHandle:   me,
		AgentID:       agentID,
		AMQRoot:       root,
		PollInterval:  pollInterval,
		UsePoll:       *pollFlag,
		StateDir:      baseRootOf(root),
		Version:       cliVersion,
		NoSelfUpgrade: *noSelfUpgradeFlag,
	}

	return runPreparedSwarmBridge(context.Background(), cfg, common.JSON)
}

func executeSwarmBridge(ctx context.Context, cfg swarm.BridgeConfig, jsonOutput bool) error {
	if err := runSwarmFromStore(cliVersion); err != nil {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: keeps running from the installed image: %v\n", err)
	}
	if err := writeSwarmBridgeStartJSON(cfg, jsonOutput); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Handle Ctrl+C gracefully
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = writeStderr("\nBridge shutting down...\n")
		cancel()
	}()

	err := swarm.RunBridge(ctx, cfg)
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// writeSwarmBridgeStart writes the bridge startup facts at the existing
// stdout boundary; in JSON mode those facts are one event object.
func writeSwarmBridgeStart(cfg swarm.BridgeConfig, asJSON bool) error {
	mode := swarm.BridgeMode(cfg)
	if asJSON {
		line := map[string]any{
			"event": "started", "team": cfg.TeamName,
			"agent": cfg.AgentHandle, "agent_id": cfg.AgentID,
			"root": cfg.AMQRoot, "mode": mode,
		}
		if mode == "polling" {
			line["poll_interval"] = cfg.PollInterval.String()
		}
		data, err := json.Marshal(line)
		if err != nil {
			return err
		}
		return writeStdout("%s\n", data)
	}
	if err := writeStdout("Starting swarm bridge for team %q (agent=%s, id=%s)\n", cfg.TeamName, cfg.AgentHandle, cfg.AgentID); err != nil {
		return err
	}
	if err := writeStdout("AMQ root: %s\n", cfg.AMQRoot); err != nil {
		return err
	}
	if err := writeStdout("Mode: %s\n", mode); err != nil {
		return err
	}
	if cfg.UsePoll {
		if err := writeStdout("Poll interval: %s\n", cfg.PollInterval); err != nil {
			return err
		}
	}
	return writeStdoutLine("Press Ctrl+C to stop.")
}
