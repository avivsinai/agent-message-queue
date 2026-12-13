package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Keep front-door discovery testable without adding a production override.
var (
	zapExecutable = os.Executable
	zapLookPath   = exec.LookPath
)

const zapHelp = `Usage:
  amq zap ARGS...

Run the amq-zap companion with ARGS unchanged. The companion is resolved next
to the running amq executable first, then on PATH.

Use "amq-zap --help" for companion commands and options.`

// runZap is only the companion front door. Zap policy and queue operations
// belong to amq-zap.
func runZap(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return writeStdoutLine(zapHelp)
	}
	path, err := findZapCompanion()
	if err != nil {
		return err
	}
	return execZapCompanion(path, args)
}

func findZapCompanion() (string, error) {
	if executable, err := zapExecutable(); err == nil {
		name := "amq-zap"
		if strings.EqualFold(filepath.Ext(executable), ".exe") {
			name += ".exe"
		}
		candidate := filepath.Join(filepath.Dir(executable), name)
		if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
			return candidate, nil
		} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("inspect amq-zap next to amq: %w", statErr)
		}
	}
	if path, err := zapLookPath("amq-zap"); err == nil {
		return path, nil
	}
	return "", ActionRequiredError("COMPANION_MISSING: amq-zap not found next to amq or on PATH; install it with amq (see INSTALL.md)")
}
