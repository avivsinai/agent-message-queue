//go:build darwin || linux

package cli

import (
	"errors"
	"os"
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
	info, statErr := os.Stat(dir)
	switch {
	case statErr == nil && info.IsDir():
	case os.IsNotExist(statErr):
		return settings, true, nil
	case statErr != nil:
		return dir, false, &dialogHookHomeError{dialogHookErrorCause(statErr)}
	default:
		return dir, false, &dialogHookHomeError{errors.New("not a directory")}
	}
	checks := map[string]func() (doctorCheck, bool){
		"claude": func() (doctorCheck, bool) { return claudeDialogHookCheck(dialogguard.ClaudeVersion{}, false) },
		"codex":  checkCodexDialogHook,
		"cursor": checkCursorDialogHook,
	}
	check, present := checks[harness]()
	if present && check.dialogHookReadErr != nil {
		if check.dialogHookReadPath != "" {
			settings = check.dialogHookReadPath
		}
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
