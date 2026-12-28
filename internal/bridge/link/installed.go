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

const installCompanion = `from the verified amq-link release for this platform run mkdir -p "$HOME/.local/bin" && install -m 755 ./amq-link "$HOME/.local/bin/amq-link", put that directory first on PATH and run amq-link up. Restart amq-bridge up if its PATH does not have that directory`

// CheckInstalled reads the embedded version from the installed Go image.
// Looking up agents must never execute a program found on PATH. The peer
// credentials and protocol version are checked on each real IPC open.
func CheckInstalled(version string) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return fmt.Errorf("%w: amq-link requires macOS or Linux; use the configured bridge dial transport", ErrUnavailable)
	}
	path, err := exec.LookPath("amq-link")
	if err != nil || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: amq-link missing from PATH (need %s or newer); %s", ErrUnavailable, linkipc.MinimumCompanionVersion, installCompanion)
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() {
		return fmt.Errorf("%w: amq-link is not an executable file; %s", ErrUnavailable, installCompanion)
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
		return fmt.Errorf("%w: incompatible amq-link image (need %s or newer); %s", ErrUnavailable, linkipc.MinimumCompanionVersion, installCompanion)
	}
	installed, err := selfupgrade.ReadEmbeddedVersionFromOpenFile(f)
	if err != nil {
		// A locally built pair may have no release metadata.
		if version == "dev" {
			return nil
		}
		installed = "unknown"
	}
	if cmp, ok := semver.Compare(installed, linkipc.MinimumCompanionVersion); !ok || cmp < 0 {
		return fmt.Errorf("%w: incompatible amq-link version %s (need %s or newer); %s", ErrUnavailable, installed, linkipc.MinimumCompanionVersion, installCompanion)
	}
	return nil
}

// CheckReady checks the installed image and the local listener without
// executing a program or opening a stream.
func CheckReady(version string) error {
	if err := CheckInstalled(version); err != nil {
		return err
	}
	if err := linkipc.CheckCompanion(); err != nil {
		return fmt.Errorf("%w: run amq-link up under this account: %w", ErrUnavailable, err)
	}
	return nil
}
