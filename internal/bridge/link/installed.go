package link

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

var ErrUnavailable = errors.New("link unavailable")

const companionPackage = "github.com/avivsinai/agent-message-queue/cmd/amq-link"

// CheckInstalled reads the embedded version from the installed Go image.
// Looking up agents must never execute a program found on PATH. The peer
// credentials and protocol version are checked on each real IPC open.
func CheckInstalled(version string) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return fmt.Errorf("%w: amq-link requires macOS or Linux; use the configured bridge dial transport", ErrUnavailable)
	}
	path, err := exec.LookPath("amq-link")
	if err != nil || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: install the matching amq-link companion on PATH and run amq-link up", ErrUnavailable)
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() {
		return fmt.Errorf("%w: install amq-link as an executable file", ErrUnavailable)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: cannot read amq-link: %w", ErrUnavailable, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return fmt.Errorf("%w: amq-link changed while checking its version; try again", ErrUnavailable)
	}
	meta, err := buildinfo.Read(f)
	if err != nil || meta.Path != companionPackage {
		return fmt.Errorf("%w: incompatible amq-link image; install amq-link for this release", ErrUnavailable)
	}
	if version != "dev" {
		installed, err := selfupgrade.ReadEmbeddedVersionFromOpenFile(f)
		if cmp, ok := semver.Compare(installed, version); err != nil || !ok || cmp < 0 {
			return fmt.Errorf("%w: incompatible amq-link version; install amq-link %s and restart amq-link up", ErrUnavailable, version)
		}
	}
	return nil
}

func CheckListener() error {
	if err := linkipc.CheckCompanion(); err != nil {
		return fmt.Errorf("%w: run amq-link up under this account: %w", ErrUnavailable, err)
	}
	return nil
}
