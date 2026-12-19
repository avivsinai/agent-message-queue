package launch

import (
	"fmt"
	"strings"
)

// AuthorityLines describes only authorities granted by this plan. Provider is
// adapter identity, not an executable basename, so renamed providers retain
// their provider-specific meaning. These display lines never enter a plan or
// trust digest.
func AuthorityLines(plan Plan) []string {
	var lines []string
	for _, agent := range plan.Agents {
		start := 0
		if agent.Wrapper != nil {
			start = len(agent.Wrapper.Args) + 1
			command := strings.Join(agent.Wrapper.Args, " ")
			if command != "" {
				command = " " + command
			}
			lines = append(lines, fmt.Sprintf("%s: wrapper %s%s runs before the provider and its arguments", agent.Handle, agent.Wrapper.Executable, command))
		}
		if start >= len(agent.Argv) {
			continue
		}
		for _, arg := range providerBypassArguments(agent.Provider, agent.Argv[start+1:]) {
			lines = append(lines, fmt.Sprintf("%s: %s grants %s", agent.Handle, arg, providerBypassMeaning(agent.Provider, arg)))
		}
	}
	return lines
}

func providerBypassArguments(provider string, args []string) []string {
	var allowed map[string]struct{}
	switch provider {
	case ClaudeProvider:
		allowed = claudeBypassArgs()
	case CodexProvider:
		allowed = codexBypassArgs()
	case AgyProvider:
		allowed = agyBypassArgs()
	case CursorProvider:
		allowed = cursorBypassArgs()
	case PiProvider:
		allowed = piBypassArgs()
	default:
		return nil
	}
	var found []string
	for i := 0; i < len(args); i++ {
		if count := staticBypassArgCount(args, i, allowed); count > 0 {
			found = append(found, strings.Join(args[i:i+count], " "))
			i += count - 1
		}
	}
	return found
}

func providerBypassMeaning(provider, arg string) string {
	switch provider {
	case ClaudeProvider:
		return "Claude Code permission-prompt bypass"
	case CodexProvider:
		return "Codex approval and sandbox bypass"
	case AgyProvider:
		return "Google CLI permission-prompt bypass"
	case CursorProvider:
		if arg == "--force" {
			return "Cursor force mode (allows command execution without per-command prompts)"
		}
		return "Cursor yolo mode (allows commands and file changes without prompts)"
	case PiProvider:
		return "Pi project-code approval denial (does not grant project approval)"
	default:
		return "provider bypass"
	}
}
