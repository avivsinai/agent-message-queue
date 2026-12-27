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
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

var ErrUnavailable = errors.New("link unavailable")

const commandPrefix = "github.com/avivsinai/agent-message-queue/cmd/"

// CheckInstalled reads the embedded version from the installed Go image.
// Looking up agents must never execute a program found on PATH. The peer
// credentials and protocol version are checked on each real IPC open.
func CheckInstalled(version string) error {
	_, err := installed("amq-link", version, false)
	return err
}

// SetupProgram resolves one of the two short, local setup commands. Unlike
// ordinary version checks, this path will be executed. Do not run a program
// from another account or return a symlink that might be retargeted.
func SetupProgram(name, version string) (string, error) {
	if name != "amq-link" && name != "amq" {
		return "", errors.New("unknown link setup program")
	}
	return installed(name, version, true)
}

func installed(name, version string, execute bool) (string, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", fmt.Errorf("%w: amq-link requires macOS or Linux; use the configured bridge dial transport", ErrUnavailable)
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: install the matching %s on PATH", ErrUnavailable, name)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() {
		return "", fmt.Errorf("%w: install %s as an executable file", ErrUnavailable, name)
	}
	if execute {
		uid, ok := ownedfile.FileOwnerUID(before)
		me, known := ownedfile.CurrentUID()
		if !ok || !known || uid != 0 && uid != me || before.Mode().Perm()&0022 != 0 {
			return "", fmt.Errorf("%w: %s must belong to you or root and be writable only by its owner", ErrUnavailable, name)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read %s: %w", ErrUnavailable, name, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return "", fmt.Errorf("%w: %s changed while checking its version; try again", ErrUnavailable, name)
	}
	meta, err := buildinfo.Read(f)
	if err != nil || meta.Path != commandPrefix+name {
		return "", fmt.Errorf("%w: incompatible %s image; install %s for this release", ErrUnavailable, name, name)
	}
	if version != "dev" {
		installed, err := selfupgrade.ReadEmbeddedVersionFromOpenFile(f)
		if cmp, ok := semver.Compare(installed, version); err != nil || !ok || cmp < 0 {
			return "", fmt.Errorf("%w: incompatible %s version; install %s %s", ErrUnavailable, name, name, version)
		}
	}
	return path, nil
}

func CheckListener() error {
	if err := linkipc.CheckCompanion(); err != nil {
		return fmt.Errorf("%w: run amq-link up under this account: %w", ErrUnavailable, err)
	}
	return nil
}
