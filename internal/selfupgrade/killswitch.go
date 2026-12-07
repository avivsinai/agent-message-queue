package selfupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	EnvNoSelfUpgrade = "AMQ_NO_SELF_UPGRADE"
	killSwitchLimit  = 64 * 1024
)

// KillSwitch reports whether self-refresh is turned off. Invocations from
// one goroutine are safe; concurrent callers must serialize Off.
type KillSwitch struct {
	flagOff bool
	logger  *log.Logger
	off     bool
	source  string
	refusal string
}

// NewKillSwitch captures only restart-scoped inputs. AMQ_NO_SELF_UPGRADE is
// consulted once here; the live file is read again on every Off.
func NewKillSwitch(flagOff bool, logger *log.Logger) *KillSwitch {
	if logger == nil {
		logger = log.New(os.Stderr, "self-upgrade: ", 0)
	}
	off, source := flagOff, ""
	if flagOff {
		source = "--no-self-upgrade"
	}
	if envDisabled(os.Getenv(EnvNoSelfUpgrade)) {
		off, source = true, EnvNoSelfUpgrade
	}
	return &KillSwitch{flagOff: off, off: off, source: source, logger: logger}
}

func envDisabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Off observes the shared private file now. A refused edit keeps the last
// good off/source pair; startup disable flags always take precedence.
func (k *KillSwitch) Off() (off bool, source string) {
	if k.flagOff {
		return true, k.source
	}
	dir, err := amqhome.Dir()
	path := ""
	if err == nil {
		path = filepath.Join(dir, "self-upgrade.json")
	}
	var enabled bool
	var reason string
	if err == nil {
		enabled, reason, err = readSelfUpgradeSetting(path)
	}
	if err != nil {
		k.logRefusal("self-upgrade setting refused; retaining last good value: " + err.Error())
		return k.off, k.source
	}
	k.off = !enabled
	if k.off {
		k.source = reason
	} else {
		k.source = ""
	}
	k.refusal = ""
	return k.off, k.source
}

func (k *KillSwitch) logRefusal(reason string) {
	if k.refusal == reason {
		return
	}
	k.refusal = reason
	k.logger.Print(reason)
}

type selfUpgradeSettings struct {
	Schema   int `json:"schema"`
	Settings struct {
		SelfUpgrade *bool `json:"self_upgrade"`
	} `json:"settings"`
}

func readSelfUpgradeSetting(path string) (bool, string, error) {
	file, err := openControllerStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if file == nil {
		return false, "", fmt.Errorf("%s is unavailable", path)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return false, "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() < 0 || info.Size() > killSwitchLimit {
		return false, "", fmt.Errorf("%s is not a private regular file no larger than 64 KiB", path)
	}
	if err := ownedfile.ValidatePathOwnership("self-upgrade setting", path, info); err != nil {
		return false, "", err
	}
	var settings selfUpgradeSettings
	decoder := json.NewDecoder(io.LimitReader(file, killSwitchLimit+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return false, "", fmt.Errorf("decode self-upgrade setting: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return false, "", errors.New("decode self-upgrade setting: trailing data")
	}
	if settings.Schema != 1 || settings.Settings.SelfUpgrade == nil {
		return false, "", errors.New("self-upgrade setting requires schema 1 and an explicit self_upgrade boolean")
	}
	if !*settings.Settings.SelfUpgrade {
		return false, "~/.amq/self-upgrade.json", nil
	}
	return true, "", nil
}
