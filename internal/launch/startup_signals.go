package launch

import (
	"fmt"
	"path/filepath"
)

// StartupSignalPath resolves a persisted signal slot to its per-user,
// launch-local path. It does not create the file or change provider settings.
func StartupSignalPath(ticket ExecutionTicket, kind DynamicArgKind) (string, error) {
	stateDir, err := DefaultLaunchStateDir()
	if err != nil {
		return "", err
	}
	var suffix string
	switch kind {
	case DynamicArgClaudeStartupSettings:
		if ticket.Provider != ClaudeProvider {
			return "", fmt.Errorf("claude startup settings on %s seat", ticket.Provider)
		}
		suffix = ".json"
	case DynamicArgPiStartupExtension:
		if ticket.Provider != PiProvider {
			return "", fmt.Errorf("pi startup extension on %s seat", ticket.Provider)
		}
		suffix = ".ts"
	default:
		return "", fmt.Errorf("unsupported startup signal kind %q", kind)
	}
	name := ticket.LaunchNonce + "-" + ticket.Handle + "-" + string(kind) + suffix
	return filepath.Join(stateDir, "startup-signals", name), nil
}
