package cli

import (
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// cli.go defines the top-level command dispatcher and usage text.

const (
	envRoot       = sessionpin.EnvRoot
	envRootID     = sessionpin.EnvRootID
	envMe         = sessionpin.EnvMe
	envBaseRoot   = sessionpin.EnvBaseRoot
	envBaseRootID = sessionpin.EnvBaseRootID
	envSession    = sessionpin.EnvSession
	envGlobalRoot = "AMQ_GLOBAL_ROOT"
)

var cliVersion = "dev"

func Run(args []string, version string) error {
	if version == "" {
		version = "dev"
	}
	cliVersion = version
	// Private PID-preserving wrapper for commands emitted by amq launch. It is
	// intentionally dispatched before help, registry, and update handling.
	if len(args) > 0 && args[0] == "__launch-exec" {
		return runLaunchExec(args[1:])
	}
	if len(args) > 0 && args[0] == "__instruction-capture" {
		return runNativeInstructionCapture(args[1:], os.Stdin)
	}
	if len(args) > 0 && args[0] == "__terminal-relay" {
		return runTerminalRelayHelper(args[1:])
	}
	if len(args) > 0 && args[0] == "__codex-notify" {
		return runCodexNotify(args[1:])
	}

	// Zap is a companion front door, not an amq subcommand tree. Dispatch at
	// the command boundary so its tail is never parsed or stripped by amq.
	// Leading amq globals remain amq's; everything after zap is opaque.
	for i, arg := range args {
		if arg != "--no-update-check" && !strings.HasPrefix(arg, "--no-update-check=") {
			if arg == "zap" {
				return runZap(args[i+1:])
			}
			break
		}
	}

	args, noUpdate := stripNoUpdateCheckArgs(args)
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		return printUsageRegistry()
	}
	if args[0] == "help" {
		return routeHelp(args[1:])
	}
	if isVersionArg(args[0]) {
		return printVersion(version)
	}

	startUpdateNotifier(args[0], version, noUpdate)

	// upgrade needs version, handle separately.
	if args[0] == "upgrade" {
		return runUpgrade(args[1:], version)
	}
	// completion has nil Handler in registry (init cycle), dispatch directly.
	if args[0] == "completion" {
		return runCompletion(args[1:])
	}
	// Removed commands (bead agent-message-queue-32u3.3) refuse before
	// registry dispatch: they stay out of help output entirely.
	if args[0] == "integration" {
		return runIntegration(args[1:])
	}

	cmd := findCommand(args[0])
	if cmd == nil {
		return UsageError("unknown command: %s. Run 'amq --help' for available commands", args[0])
	}
	observe := !managesSessionBinding(args) && !isCodexHookReceiver(args)
	if observe {
		if err := adoptCodexThreadIdentity(); err != nil {
			return err
		}
		if err := adoptClaudeSessionIdentity(); err != nil {
			return err
		}
	}
	err := cmd.Handler(args[1:])
	if err == nil && observe {
		observeAgyConversation(args)
	}
	return err
}

// routeHelp dispatches "amq help [path...]" to the appropriate command's --help.
func routeHelp(path []string) error {
	if len(path) == 0 {
		return printUsageRegistry()
	}

	// Special-case completion (nil Handler in registry due to init cycle).
	if path[0] == "completion" {
		if len(path) > 1 {
			return UsageError("command %q has no subcommands. Run 'amq completion --help' for details", path[0])
		}
		return runCompletion([]string{"--help"})
	}

	// Special-case upgrade (needs version, not in standard dispatch).
	if path[0] == "upgrade" {
		if len(path) > 1 {
			return UsageError("unknown upgrade subcommand: %s. Run 'amq upgrade --help' for details", path[1])
		}
		return runUpgrade([]string{"--help"}, "")
	}

	cmd := findCommand(path[0])
	if cmd == nil {
		return UsageError("unknown command: %s. Run 'amq --help' for available commands", path[0])
	}

	if len(path) == 1 {
		return cmd.Handler([]string{"--help"})
	}

	// Only subcommand groups accept a second path segment.
	if len(cmd.Children) == 0 {
		return UsageError("command %q has no subcommands. Run 'amq %s --help' for details", path[0], path[0])
	}

	if len(path) > 2 {
		return UsageError("too many arguments. Run 'amq %s %s --help' for details", path[0], path[1])
	}

	// Pass "subcommand --help" to the group handler.
	return cmd.Handler([]string{path[1], "--help"})
}

func isVersionArg(arg string) bool {
	switch arg {
	case "--version", "-v", "version":
		return true
	default:
		return false
	}
}

func printVersion(version string) error {
	return writeStdoutLine(version)
}

// formatUnknownSubcommand returns a consistent error for unknown subcommands.
func formatUnknownSubcommand(group, sub string) error {
	return UsageError("unknown %s subcommand: %s. Run 'amq %s --help' for available subcommands", group, sub, group)
}
