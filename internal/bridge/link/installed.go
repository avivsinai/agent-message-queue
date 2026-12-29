package link

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

var ErrUnavailable = errors.New("link unavailable")

const commandPrefix = "github.com/avivsinai/agent-message-queue/cmd/"

// Between tags make build embeds the preceding release, the distance
// from it and the abbreviated commit ID. A release tag alone never matches.
var sourceBuild = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[1-9][0-9]*-g[0-9a-f]{4,64}(-dirty)?$`)

const installCompanion = `with Homebrew run brew upgrade avivsinai/tap/amq and then amq-link up; otherwise from the verified amq-link release for this platform run mkdir -p "$HOME/.local/bin" && install -m 755 ./amq-link "$HOME/.local/bin/amq-link", put that directory first on PATH and run amq-link up. Restart amq-bridge up if its PATH does not have that directory`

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
	minimum := version
	repair := fmt.Sprintf("install %s %s on PATH", name, version)
	if name == "amq-link" {
		minimum, repair = linkipc.MinimumCompanionVersion, installCompanion
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: %s missing from PATH (need %s or newer); %s", ErrUnavailable, name, minimum, repair)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not an executable file; %s", ErrUnavailable, name, repair)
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
		return "", fmt.Errorf("%w: incompatible %s image (need %s or newer); %s", ErrUnavailable, name, minimum, repair)
	}
	if minimum == "dev" {
		return path, nil
	}
	installed, err := selfupgrade.ReadEmbeddedVersionFromOpenFile(f)
	if err != nil {
		// A locally built pair may have no release metadata.
		if version == "dev" {
			return path, nil
		}
		installed = "unknown"
	}
	if name == "amq-link" && installed == version && sourceBuild.MatchString(version) {
		return path, nil
	}
	if cmp, ok := semver.Compare(installed, minimum); !ok || cmp < 0 {
		return "", fmt.Errorf("%w: incompatible %s version %s (need %s or newer); %s", ErrUnavailable, name, installed, minimum, repair)
	}
	return path, nil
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
