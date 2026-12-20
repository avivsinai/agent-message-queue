package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// StartupSignalFileError is a typed refusal for unreadable or unsafe signal files.
type StartupSignalFileError struct {
	Code string
	Path string
}

func (e *StartupSignalFileError) Error() string { return e.Code + ": " + e.Path }

func startupSignalFilePresent(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, &StartupSignalFileError{Code: "startup_signal_file_unavailable", Path: path}
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !startupSignalFileOwnedByCurrentUser(info) {
		return false, &StartupSignalFileError{Code: "startup_signal_file_unsafe", Path: path}
	}
	return true, nil
}

// RemoveStartupSignalFiles removes only the signal slots declared by this
// ticket. Missing files are already clean; other errors preserve the residue
// for an explicit retry.
func RemoveStartupSignalFiles(ticket ExecutionTicket) error {
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind != DynamicArgClaudeStartupSettings && dynamic.Kind != DynamicArgPiStartupExtension {
			continue
		}
		path, err := StartupSignalPath(ticket, dynamic.Kind)
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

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
