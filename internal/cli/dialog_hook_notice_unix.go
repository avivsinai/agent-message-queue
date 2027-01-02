//go:build darwin || linux

package cli

import (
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
	if describeMissingDir(dir) != "" {
		return settings, true, nil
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
