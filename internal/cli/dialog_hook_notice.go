package cli

import (
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type dialogHookNotice = dialogguard.HookNotice

type dialogHookHomeError struct{ err error }

func (e *dialogHookHomeError) Error() string { return e.err.Error() }
func (e *dialogHookHomeError) Unwrap() error { return e.err }

type dialogHookConfigError struct{ err error }

func (e *dialogHookConfigError) Error() string { return e.err.Error() }
func (e *dialogHookConfigError) Unwrap() error { return e.err }

func dialogHookNoticeFor(harness, settings string, err error) dialogHookNotice {
	message := fmt.Sprintf("%s dialog hook is missing or stale, so a wake doorbell can answer an open approval dialog. Install: amq wake install-dialog-hook --harness %s", harness, harness)
	if err != nil {
		if settings == "" {
			message = fmt.Sprintf("%s dialog hook could not be checked: home folder is not set. Set HOME, then run amq setup again.", harness)
			return dialogHookNotice{Harness: harness, Settings: settings, Message: message}
		}
		var homeErr *dialogHookHomeError
		if errors.As(err, &homeErr) {
			message = fmt.Sprintf("%s dialog hook could not be checked: %v. Fix the permissions or type of %s, then run amq setup again.", harness, err, settings)
			return dialogHookNotice{Harness: harness, Settings: settings, Message: message}
		}
		var configErr *dialogHookConfigError
		if errors.As(err, &configErr) {
			message = fmt.Sprintf("%s dialog hook could not be checked: %v. Fix %s, then run amq setup again.", harness, err, settings)
			return dialogHookNotice{Harness: harness, Settings: settings, Message: message}
		}
		message = fmt.Sprintf("%s dialog hook could not be checked: %v. Fix %s, then run amq setup again.", harness, err, settings)
	}
	return dialogHookNotice{Harness: harness, Settings: settings, Message: message}
}

func printDialogHookNotices(notices []dialogHookNotice) error {
	for _, notice := range notices {
		if err := writeStdoutLine(notice.Message); err != nil {
			return err
		}
	}
	return nil
}

func dialogHookNotices(agents []launch.ProjectAgentConfig) []dialogHookNotice {
	var notices []dialogHookNotice
	for _, harness := range usedDialogHookHarnesses(agents) {
		settings, needsInstall, err := dialogHookStatus(harness)
		if err != nil || needsInstall {
			notices = append(notices, dialogHookNoticeFor(harness, settings, err))
		}
	}
	return notices
}

func usedDialogHookHarnesses(agents []launch.ProjectAgentConfig) []string {
	used := map[string]bool{}
	for _, agent := range agents {
		provider, err := launch.ManagedProvider(agent.Adapter)
		if err == nil {
			used[launch.HarnessForProvider(provider)] = true
		}
	}
	var out []string
	for _, harness := range []string{"claude", "codex", "cursor"} {
		if used[harness] {
			out = append(out, harness)
		}
	}
	return out
}
