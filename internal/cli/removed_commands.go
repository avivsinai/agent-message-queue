package cli

import "strings"

// removedCommandEntry defines one retired CLI command path that stays out of
// help output and refuses with exit 2 naming its replacement.
type removedCommandEntry struct {
	path    []string
	message string
}

const removedDoctorMigrateHomeMessage = `amq doctor --migrate-home was removed. No move is needed: an existing launch trust or keepalive directory in the old location stays in use. The CLI exits with code 2.`

var removedCommands = []removedCommandEntry{
	{
		path:    []string{"integration", "symphony"},
		message: `amq integration symphony was removed. There is no replacement command: remove the "AMQ MANAGED" block from WORKFLOW.md and emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
	},
	{
		path:    []string{"integration", "kanban"},
		message: `amq integration kanban was removed. There is no replacement command: emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
	},
	{
		path:    []string{"integration"},
		message: `amq integration was removed. There is no replacement command: emit ordinary AMQ messages with "amq send". The CLI exits with code 2.`,
	},
	{
		path:    []string{"zap"},
		message: `amq zap was removed. Run "amq-zap" directly instead. The CLI exits with code 2.`,
	},
	{
		path:    []string{"watch"},
		message: `amq watch was removed. Run "amq monitor --peek" instead. The CLI exits with code 2.`,
	},
	{
		path:    []string{"session", "resume"},
		message: `amq session resume was removed. Run "amq launch --session <name> --resume-only" instead. The CLI exits with code 2.`,
	},
	{
		path:    []string{"peer", "pair"},
		message: `amq peer pair was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
	},
	{
		path:    []string{"peer"},
		message: `amq peer was removed. Run "amq-bridge peer add --root <dir> --from-line <line> ..." for a pairing line, or "amq-bridge peer pair --root <dir> --dial <host> ..." to dial a host. The CLI exits with code 2.`,
	},
}

// matchRemovedCommand checks whether args starts with a retired command path,
// matching the longest prefix first. Matching commands refuse with exit 2 even
// for --help or unknown trailing arguments.
func matchRemovedCommand(args []string) (error, bool) {
	if len(args) == 0 {
		return nil, false
	}
	var best *removedCommandEntry
	for i := range removedCommands {
		entry := &removedCommands[i]
		if len(args) < len(entry.path) {
			continue
		}
		matched := true
		for j, segment := range entry.path {
			if args[j] != segment {
				matched = false
				break
			}
		}
		if matched && (best == nil || len(entry.path) > len(best.path)) {
			best = entry
		}
	}
	if best == nil {
		return nil, false
	}
	return UsageError("%s", best.message), true
}

func hasRemovedDoctorMigrateHomeFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--migrate-home" || arg == "-migrate-home" ||
			strings.HasPrefix(arg, "--migrate-home=") || strings.HasPrefix(arg, "-migrate-home=") {
			return true
		}
	}
	return false
}
