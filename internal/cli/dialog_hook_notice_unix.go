//go:build darwin || linux

package cli

import (
	"errors"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
)

func dialogHookStatus(harness string) (string, bool, error) {
	dir, err := dialogHarnessHomeDir(harness)
	if err != nil {
		return "", false, err
	}
	name := "hooks.json"
	if harness == "claude" {
		name = "settings.json"
	}
	settings := filepath.Join(dir, name)
	switch state := describeMissingDir(dir); state {
	case "":
	case "absent":
		return settings, true, nil
	default:
		return settings, false, errors.New(state)
	}
	checks := map[string]func() (doctorCheck, bool){
		"claude": func() (doctorCheck, bool) { return claudeDialogHookCheck(dialogguard.ClaudeVersion{}, false) },
		"codex":  checkCodexDialogHook,
		"cursor": checkCursorDialogHook,
	}
	check, present := checks[harness]()
	if present && check.dialogHookReadErr != nil {
		return settings, false, check.dialogHookReadErr
	}
	return settings, present && check.dialogHookNeedsInstall, nil
}

func dialogHookErrorCause(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}
