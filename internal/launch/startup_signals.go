package launch

import (
	"fmt"
	"path/filepath"
)

// StartupSignalPath returns the per-user, launch-local path for a Claude
// settings or Pi extension slot. The file contents are created only at the
// execution boundary; the path contains no provider settings or secrets.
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
