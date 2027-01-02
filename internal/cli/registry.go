package cli

import "fmt"

func permissionChildren() []CommandInfo {
	children := []CommandInfo{
		{Name: "status", Summary: "Report whether AMQ owns learning questions"},
		{Name: "list", Summary: "List permission-learning records"},
		{Name: "show", Summary: "Show one permission-learning record"},
		{Name: "decide", Summary: "Record an owner-terminal block decision"},
		{Name: "forget", Summary: "Remove an AMQ-added auto-mode allow rule"},
	}
	return append(children, CommandInfo{Name: "reset", Summary: "Preserve and reset permission-learning state"})
}

// CommandHandler is the function signature for command handlers in the registry.
type CommandHandler func([]string) error

// CommandInfo describes a top-level command or subcommand for help generation
// and future routing/completion work.
type CommandInfo struct {
	Name            string
	Summary         string
	Description     string
	LongDescription []string
	Examples        []string
	Footer          string
	// Handler is set on top-level commands only; a parent dispatches its
	// children.
	Handler  CommandHandler
	Children []CommandInfo
}

// commands is the canonical command registry. Populated in init() to avoid
// initialization cycles (group handlers reference findCommand which reads commands).
var commands []CommandInfo

func init() {
	commands = []CommandInfo{
		{Name: "init", Summary: "Initialize the queue root and agent mailboxes", Handler: runInit},
		{Name: "setup", Summary: "Configure project launch and session defaults", Handler: runSetup},
		{
			Name: "launch", Summary: "Launch or resume a configured AMQ session", Handler: runLaunch,
			Children: []CommandInfo{
				{Name: "close", Summary: "Close a vacant managed layout and release its binding."},
				{Name: "resume", Summary: "Reopen eligible layouts after a reboot."},
				{
					Name: "seat", Summary: "Replace or remove one exited tmux seat of a managed launch.", Handler: runLaunchSeat,
					Children: []CommandInfo{
						{Name: "add", Summary: "Declare and join one managed seat to a running tmux, Rex, or Ghostty layout."},
						{Name: "replace", Summary: "Replace one exited seat (tmux, rex, ghostty, or cmux) with a fresh conversation."},
						{Name: "remove", Summary: "Remove one exited, undeclared seat (tmux, rex, ghostty, or cmux) from the running layout."},
					},
				},
			},
		},
		{
			Name: "team", Summary: "Record existing and managed teams", Handler: runTeam,
			LongDescription: []string{
				"Teams in several repositories can share one coordinator: run amq team new <path> from one hub folder.",
				"Guide: https://github.com/avivsinai/agent-message-queue/blob/main/docs/coordinator-home.md",
			},
			Children: []CommandInfo{
				{Name: "new", Summary: "Preview and create a team with per-seat harnesses"},
				{Name: "defaults", Summary: "Save or reset owner team defaults"},
				{Name: "declare", Summary: "Declare an existing fleet's seats and models"},
				{Name: "list", Summary: "List valid and skipped team records"},
				{Name: "close", Summary: "Close a declared team record without touching agents"},
				{Name: "open", Summary: "Open a declared team record without touching agents"},
			},
		},
		{Name: "send", Summary: "Send a message", Handler: runSend},
		{Name: "list", Summary: "List inbox messages", Handler: runList},
		{Name: "read", Summary: "Read a message by id", Handler: runRead},
		{
			Name: "instruction", Summary: "Read owner instructions and terminal evidence",
			Description: "Project exact owner words and channel provenance without granting execution permission",
			Examples:    []string{"amq instruction show <message-id> --json --verify-owner"},
			Handler:     runInstruction,
			Children: []CommandInfo{
				{Name: "list", Summary: "List all owner records and their lifecycle as JSON"},
				{Name: "show", Summary: "Show one immutable owner record and its lifecycle as JSON"},
				{Name: "configure", Summary: "Configure capture on an exact owner terminal"},
				{Name: "start-numbering", Summary: "Start display aliases on an empty base root"},
				{Name: "backfill", Summary: "Number existing native owner records on a base root"},
				{Name: "answer", Summary: "Verify an original owner answer delivered to this seat"},
				{Name: "promote", Summary: "Classify captured owner evidence and record its assignee"},
				{Name: "resolve", Summary: "Record an assignee or owner done/deviated/withdrawn resolution"},
				{Name: "accept", Summary: "Accept the exact current deviation through the unpinned owner terminal"},
				{Name: "supersede", Summary: "Link an instruction successor through the unpinned owner terminal"},
				{Name: "promise", Summary: "List promises and record doer due-time changes"},
				{Name: "import", Summary: "Validate or import inert owner history from the unpinned owner terminal"},
			},
		},
		{
			Name:    "thread",
			Summary: "View a thread",
			Handler: runThread,
			Children: []CommandInfo{
				{Name: "open", Summary: "List open review requests, questions, and todos"},
				{Name: "list", Summary: "List retained thread IDs and message IDs"},
				{Name: "settle", Summary: "Settle open requests older than a duration or resolved on the board"},
			},
		},
		{
			Name:    "owner",
			Summary: "List, watch, answer and follow what waits on the owner",
			Handler: runOwner,
			Children: []CommandInfo{
				{Name: "list", Summary: "List open requests owed by the owner in every session"},
				{Name: "watch", Summary: "Print the owner's open requests, then a line for each change"},
				{Name: "follow", Summary: "List follows or follow a request or agent promise"},
				{Name: "unfollow", Summary: "End a follow with its result, or stop it"},
				{Name: "answer", Summary: "Answer a question or review request by option number, label or text"},
			},
		},
		{Name: "trace", Summary: "Join current evidence for a message", Handler: runTrace},
		{
			Name:            "gate",
			Summary:         "Classify one-way tool calls",
			LongDescription: []string{"Reference: docs/one-way-actions.md."},
			Handler:         runGate,
			Children:        gateChildren(),
		},
		{
			Name:            "permissions",
			Summary:         "Inspect and decide permission-learning patterns",
			LongDescription: []string{"Reference: docs/permission-learning.md."},
			Handler:         runPermissions,
			Children:        permissionChildren(),
		},
		{
			Name:        "presence",
			Summary:     "Set or list presence",
			Description: "Agent presence metadata",
			LongDescription: []string{
				"Set or inspect agent availability, status, and optional notes.",
			},
			Examples: []string{
				"amq presence set --me claude --status busy --note \"reviewing PR\"",
				"amq presence list --json",
			},
			Handler: runPresence,
			Children: []CommandInfo{
				{Name: "set", Summary: "Update presence status"},
				{Name: "list", Summary: "List presence data"},
			},
		},
		{Name: "cleanup", Summary: "Remove selected tmp, wake quarantine, launch recovery, or empty mailbox artifacts", Handler: runCleanup},
		{Name: "drain", Summary: "Drain new messages (read, move to cur, emit receipts)", Handler: runDrain},
		{Name: "monitor", Summary: "Combined watch+drain for co-op mode", Handler: runMonitor},
		{Name: "reply", Summary: "Reply to a message (auto thread/refs)", Handler: runReply},
		{
			Name: "dispatch", Summary: "Plan, assign, move, park, land, or finish local work items",
			Description: "Manage assignments in one local queue. The current project supplies Beads and GitHub evidence.",
			Handler:     runDispatch,
			Children: []CommandInfo{
				{Name: "plan", Summary: "Show what limits the project and what each free seat does next"},
				{Name: "next", Summary: "Claim the next ready fleet item when admission allows"},
				{Name: "assign", Summary: "Send a brief and assign its optional tracker card"},
				{Name: "move", Summary: "Replace an assignment and notify the former seat"},
				{Name: "park", Summary: "Record or resume a named wait on active work"},
				{Name: "land", Summary: "Squash-merge the reviewed head and finish even if checkout sync fails"},
				{Name: "finish", Summary: "Close a work item on verified merge or explicit disposition"},
			},
		},
		{Name: "handoff", Summary: "Hand a candidate commit to a reviewer and tell the requester", Handler: runHandoff},
		{
			Name:        "dlq",
			Summary:     "Dead letter queue management",
			Description: "Dead letter queue management",
			Handler:     runDLQ,
			Children: []CommandInfo{
				{Name: "list", Summary: "List dead-lettered messages"},
				{Name: "read", Summary: "Read a DLQ message with failure info"},
				{Name: "retry", Summary: "Retry a DLQ message (move back to inbox)"},
				{Name: "purge", Summary: "Permanently remove DLQ messages"},
			},
		},
		{
			Name:    "wake",
			Summary: "Seats wake delivery and recovery",
			Handler: runWake,
			Children: []CommandInfo{
				{Name: "check", Summary: "Inspect wake start and restart capability without mutation"},
				{Name: "config", Summary: "Show or change the live settings of a running wake"},
				{Name: "repair", Summary: "Restart a proven-stale wake from a saved inject-via target"},
				{Name: "restart", Summary: "Ask a live owner-bound wake to replace itself"},
				{Name: "recover-owner", Summary: "Recover an exact owner-bound wake claim"},
				{Name: "retire", Summary: "Retire an exact managed wake and its matching retained state"},
				{Name: "dialog", Summary: "Claude Code hook receiver: mark a dialog open or closed"},
				{Name: "install-dialog-hook", Summary: "Hold the doorbell while a Claude Code, Codex or Cursor dialog is open"},
				{Name: "uninstall-dialog-hook", Summary: "Remove the dialog guard hooks"},
			},
		},
		{Name: "upgrade", Summary: "Upgrade amq to the latest release", Handler: runUpgradeRegistry},
		{Name: "env", Summary: "Output shell commands to set environment variables", Handler: runEnv},
		{
			Name:            "coop",
			Summary:         "Co-op mode setup (init, exec, join, hooks)",
			Description:     "Messages and Seats in one co-op session",
			LongDescription: []string{"Guide: COOP.md. Wake operations: docs/wake-operations.md."},
			Examples: []string{
				"amq coop exec claude",
				"amq coop exec codex -- --dangerously-bypass-approvals-and-sandbox",
				"amq coop exec --session feature-x claude",
			},
			Handler: runCoop,
			Children: []CommandInfo{
				{Name: "init", Summary: "Initialize project for co-op mode"},
				{Name: "exec", Summary: "Set up co-op mode and exec into an agent"},
				{Name: "join", Summary: "Bind this Claude Code session to an agent handle"},
				{Name: "leave", Summary: "Release this Claude Code session's agent handle"},
				{Name: "install-hooks", Summary: "Install the co-op Claude Code hooks for participating sessions"},
				{Name: "uninstall-hooks", Summary: "Remove the co-op Claude Code hooks"},
				{Name: "hook", Summary: "Claude Code hook receiver: print the co-op preamble"},
				{Name: "parent-start", Summary: "Print the direct parent process start token"},
			},
		},
		{
			Name:        "swarm",
			Summary:     "Claude Code Agent Teams integration (join, tasks, bridge)",
			Description: "Claude Code Agent Teams integration",
			LongDescription: []string{
				"Register external agents and interact with the shared task list.",
			},
			Examples: []string{
				"amq swarm list",
				"amq swarm join --team my-team --me codex",
				"amq swarm bridge --team my-team --me codex",
			},
			Handler: runSwarm,
			Children: []CommandInfo{
				{Name: "list", Summary: "List discovered Agent Teams"},
				{Name: "join", Summary: "Register an external agent in a team"},
				{Name: "leave", Summary: "Deregister an agent from a team"},
				{Name: "tasks", Summary: "List tasks from the shared task list"},
				{Name: "claim", Summary: "Claim a task"},
				{Name: "complete", Summary: "Mark a task as completed"},
				{Name: "fail", Summary: "Mark a task as failed"},
				{Name: "block", Summary: "Mark a task as blocked"},
				{Name: "bridge", Summary: "Run bridge process (sync tasks -> AMQ notifications)"},
			},
		},
		{
			Name:        "receipts",
			Summary:     "Message delivery receipts",
			Description: "Query and wait for message lifecycle receipts",
			Examples: []string{
				"amq receipts list --me claude --msg-id msg_001",
				"amq receipts wait --me claude --msg-id msg_001 --stage drained --timeout 60s",
			},
			Handler: runReceipts,
			Children: []CommandInfo{
				{Name: "list", Summary: "List receipts (optionally filtered)"},
				{Name: "wait", Summary: "Wait for a receipt to appear"},
			},
		},
		{
			Name:        "session",
			Summary:     "Create, list, remove, and restore named AMQ sessions",
			Description: "Named session lifecycle",
			LongDescription: []string{
				"session create provisions a canonical named session and its roster mailboxes.",
				"session list reports canonical sessions and safe legacy roots.",
				"session remove archives a finished session after every seat has exited: it withdraws local requests, moves the queue to the archive, and closes its team record.",
				"session restore moves an archived session back and opens its team record again. It starts no seat.",
			},
			Examples: []string{
				"amq session create feature-x",
				"amq session list --json",
			},
			Handler: runSession,
			Children: []CommandInfo{
				{Name: "create", Summary: "Create a named session and its roster mailboxes"},
				{Name: "list", Summary: "List sessions under the base root"},
				{Name: "remove", Summary: "Archive a finished session after every seat has exited"},
				{Name: "restore", Summary: "Bring an archived session back"},
			},
		},
		{Name: "who", Summary: "Show sessions and agents in current project", Handler: runWho},
		{
			Name:        "route",
			Summary:     "Explain canonical routing",
			Description: "Explain AMQ route resolution and peer reachability without sending a message",
			Examples: []string{
				"amq route explain --to codex --json",
				"amq route explain --to qa --project project-b --session qa --json",
				"amq route peers --depth 2",
			},
			Handler: runRoute,
			Children: []CommandInfo{
				{Name: "explain", Summary: "Explain a send route as canonical JSON"},
				{Name: "peers", Summary: "List peers and whether replies come back"},
			},
		},
		{Name: "doctor", Summary: "Verify installation and configuration", Handler: runDoctor},
		{Name: "shell-setup", Summary: "Output shell aliases (amc/amx/amg/amy)", Handler: runShellSetup},
		// Handler is nil to avoid an init cycle (runCompletion references commands).
		// Dispatch is handled by commandHandlers in cli.go.
		{Name: "completion", Summary: "Generate shell completions (bash, zsh, fish)"},
	}
}

var usageGlobalOptions = []string{
	"  --no-update-check  Disable update check",
}

var usageEnvironment = []string{
	"  AM_ROOT             Queue root directory (from flags, env, config, or coop exec session setup)",
	"  AM_ROOT_ID          Opaque physical identity token for AM_ROOT when available",
	"  AM_ME               Default agent handle",
	"  AM_BASE_ROOT        Authorized session base, or exact root for a sessionless pin",
	"  AM_BASE_ROOT_ID     Opaque physical identity token for AM_BASE_ROOT when available",
	"  AM_SESSION          Pinned session identity (empty means exact-root context)",
	"  AMQ_GLOBAL_ROOT     Global root fallback (for agents spawned by external orchestrators)",
	"  AMQ_NO_UPDATE_CHECK  Disable update check (1/true/yes/on)",
	"  AMQ_NO_SELF_UPGRADE  Disable automatic self-upgrade (1/true/yes/on; legacy wake alias: AMQ_WAKE_NO_SELF_UPGRADE)",
}

var usageExitCodes = []string{
	"  0  Success",
	"  1  General error",
	"  2  Usage error",
	"  3  Not found",
	"  4  Timeout",
	"  5  Context mismatch (pinned root or AM_ME)",
	"  6  Action required",
}

func runUpgradeRegistry(args []string) error {
	return runUpgrade(args, "dev")
}

func findCommand(name string) *CommandInfo {
	return findChild(commands, name)
}

func findChild(entries []CommandInfo, name string) *CommandInfo {
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i]
		}
	}
	return nil
}

// topLevelUsageLines returns the top-level usage lines from the command registry.
func topLevelUsageLines() []string {
	lines := []string{
		"amq - agent message queue",
		"",
		"Parts:",
		"  Messages   Crash-safe mail, threads, and receipts.",
		"  Seats      Opt-in wake, launch, remote control, and action policy.",
		"  Team work  Optional work items, board, and teams.",
		"  Several computers  Optional multi-host routing and remote seats.",
		"",
		"Docs: README.md, INSTALL.md, COOP.md, docs/architecture.md",
		"",
		"Usage:",
		"  amq <command> [options]",
		"",
		"Commands:",
	}
	lines = append(lines, commandTableLines(commands)...)
	lines = append(lines,
		"",
		"Agent rules (the amq-cli skill has the full text):",
		"  "+agentRuleCLIOnly,
	)
	lines = append(lines, agentRuleLines(agentRules...)...)
	lines = append(lines,
		"",
		"Global options:",
	)
	lines = append(lines, usageGlobalOptions...)
	lines = append(lines,
		"",
		"Environment:",
	)
	lines = append(lines, usageEnvironment...)
	lines = append(lines,
		"",
		"Exit codes:",
	)
	lines = append(lines, usageExitCodes...)
	lines = append(lines,
		"",
		`Use "amq <command> --help" for more information about a command.`,
		`Use "amq-zap slot add --root R --control C" to register a queue family.`,
		`Use "amq-zap pause|status|resume --root R" to control writes to that family.`,
		`Use "amq-zap root export|import --root B FILE" to save or stage a paused family offline.`,
		`Use "amq-zap root discard --root B --digest HASH" to discard only the staged copy.`,
	)
	return lines
}

// groupUsageLines returns registry-backed lines for a subcommand group.
func groupUsageLines(cmd *CommandInfo) ([]string, error) {
	if cmd == nil {
		return nil, fmt.Errorf("group command is required")
	}
	if len(cmd.Children) == 0 {
		return nil, fmt.Errorf("command %q has no subcommands", cmd.Name)
	}

	desc := cmd.Description
	if desc == "" {
		desc = cmd.Summary
	}

	lines := []string{
		fmt.Sprintf("amq %s - %s", cmd.Name, desc),
	}

	if len(cmd.LongDescription) > 0 {
		lines = append(lines, "")
		lines = append(lines, cmd.LongDescription...)
	}

	lines = append(lines,
		"",
		"Subcommands:",
	)
	lines = append(lines, commandTableLines(cmd.Children)...)

	if len(cmd.Examples) > 0 {
		lines = append(lines,
			"",
			"Examples:",
		)
		for _, example := range cmd.Examples {
			lines = append(lines, "  "+example)
		}
	}

	footer := cmd.Footer
	if footer == "" {
		footer = fmt.Sprintf(`Use "amq %s <subcommand> --help" for details.`, cmd.Name)
	}
	lines = append(lines,
		"",
		footer,
	)

	return lines, nil
}

// printUsageRegistry prints the top-level usage text generated from the command registry.
func printUsageRegistry() error {
	return writeLines(topLevelUsageLines())
}

// printGroupUsage renders help for a subcommand group using the registry.
func printGroupUsage(cmd *CommandInfo) error {
	lines, err := groupUsageLines(cmd)
	if err != nil {
		return err
	}
	return writeLines(lines)
}

func commandTableLines(entries []CommandInfo) []string {
	if len(entries) == 0 {
		return nil
	}
	width := 0
	for _, entry := range entries {
		if len(entry.Name) > width {
			width = len(entry.Name)
		}
	}

	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, fmt.Sprintf("  %-*s  %s", width, entry.Name, entry.Summary))
	}
	return lines
}

func writeLines(lines []string) error {
	for _, line := range lines {
		if err := writeStdoutLine(line); err != nil {
			return err
		}
	}
	return nil
}

func commandNames(entries []CommandInfo) []string {
	names := make([]string, 0, len(entries))
	for _, cmd := range entries {
		names = append(names, cmd.Name)
	}
	return names
}
