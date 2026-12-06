package selfupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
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

type killSwitch struct {
	baseHome string
	disabled bool
	logger   *log.Logger
	valid    bool
	reason   string
	refusal  string
}

func newKillSwitch(disabled bool, logger *log.Logger) *killSwitch {
	return newKillSwitchAt("", disabled, logger)
}

// newKillSwitchAt returns a disabled-state reader. The configured source
// exposes enabled-state; its adapter in NewController preserves last-good.
func newKillSwitchAt(baseHome string, disabled bool, logger *log.Logger) *killSwitch {
	if logger == nil {
		logger = log.New(os.Stderr, "self-upgrade: ", 0)
	}
	return &killSwitch{baseHome: baseHome, disabled: disabled || envDisabled(os.Getenv(EnvNoSelfUpgrade)), logger: logger}
}

func envDisabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func (k *killSwitch) switchReason() string {
	if k.disabled {
		if envDisabled(os.Getenv(EnvNoSelfUpgrade)) {
			return EnvNoSelfUpgrade
		}
		return "--no-self-upgrade"
	}
	if k.valid {
		return k.reason
	}
	return ""
}

// read applies one live settings observation. Missing settings leave the
// switch at its default; invalid input keeps the last valid observation.
func (k *killSwitch) read() (bool, string) {
	if k.disabled {
		return true, k.switchReason()
	}
	path, err := amqhome.Dir()
	if k.baseHome != "" {
		path = amqhome.Under(k.baseHome)
	}
	if err == nil {
		path = filepath.Join(path, "self-upgrade.json")
	}
	var enabled bool
	var reason string
	if err == nil {
		enabled, reason, err = readSelfUpgradeSetting(path)
	}
	if err != nil {
		k.loggerOnce("self-upgrade setting refused; retaining last good value: " + err.Error())
		return k.valid, k.reason
	}
	k.valid = true
	k.reason = reason
	k.refusal = ""
	return enabled, k.reason
}

func (k *killSwitch) loggerOnce(reason string) {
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
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 ||
		info.Size() < 0 || info.Size() > killSwitchLimit {
		return false, "", fmt.Errorf("%s is not a private regular file no larger than 64 KiB", path)
	}
	if err := ownedfile.ValidatePathOwnership("self-upgrade setting", path, info); err != nil {
		return false, "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, "", err
	}
	var settings selfUpgradeSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return false, "", fmt.Errorf("decode self-upgrade setting: %w", err)
	}
	if settings.Schema != 1 || settings.Settings.SelfUpgrade == nil {
		return false, "", errors.New("self-upgrade setting requires schema 1 and an explicit self_upgrade boolean")
	}
	if !*settings.Settings.SelfUpgrade {
		return false, "disabled by ~/.amq/self-upgrade.json", nil
	}
	return true, "", nil
}
