package launch

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// HookAMQExecutable returns the installed path a later hook process can run.
// resolveLaunchAMQExecutable remains the identity resolver: its symlink-resolved
// Homebrew Cellar path is right for identity, but can disappear on upgrade.
func HookAMQExecutable(value, projectRoot string) (stable, warning string, err error) {
	if strings.TrimSpace(value) == "" || selfupgrade.InStore(filepath.Clean(value)) {
		installed, err := selfupgrade.InstalledImage()
		if err != nil {
			return "", "", err
		}
		value = installed
	}
	path, err := exec.LookPath(value)
	if err != nil {
		return "", "", err
	}
	stable, warning, err = loginservice.StableBinary(path, "amq")
	if err != nil {
		return "", "", err
	}
	if projectRoot != "" {
		resolved, err := filepath.EvalSymlinks(stable)
		if err != nil {
			return "", "", fmt.Errorf("resolve hook amq executable identity: %w", err)
		}
		if err := rejectProjectContained(projectRoot, stable, resolved, AMQProjectContainedCode); err != nil {
			return "", "", err
		}
	}
	return stable, warning, nil
}
