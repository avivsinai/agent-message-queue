package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/claudeidentity"
	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	claude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
)

func coopHookVerb(command string) string {
	_, after, found := strings.Cut(command, " --no-update-check coop hook ")
	fields := strings.Fields(after)
	if !found || len(fields) == 0 {
		return ""
	}
	return strings.TrimSuffix(fields[0], ";")
}

// Each expected command uses the same ownership rule as the installer.
func coopHookState(path string, want []hookfile.CommandHook) (problems []string, owned int, err error) {
	for i, expected := range want {
		// The command reader examines event groups. Check also rejects trailing JSON.
		if i == 0 {
			if err := hookfile.Check(path, expected.Event); err != nil {
				return nil, 0, err
			}
		}
		got, err := hookfile.InstalledCommands(path, hookfile.Spec{Event: expected.Event, Marker: expected.Marker, Match: expected.Owns})
		if err != nil {
			return nil, 0, err
		}
		owned += len(got)
		entry := expected.Event + " (" + coopHookVerb(expected.Command) + ")"
		switch {
		case len(got) == 0:
			problems = append(problems, "missing "+entry)
		case expected.Marker == coopSeatStatusHookMarker && slices.ContainsFunc(got, func(command string) bool {
			return !strings.Contains(command, "--host-pid")
		}):
			problems = append(problems, entry+" lacks --host-pid")
		case !slices.Contains(got, expected.Command):
			problems = append(problems, entry+" is not the entry this amq installs")
		}
	}
	return problems, owned, nil
}

// A seat's last published identity describes only the shell's own mailbox.
func doctorCoopSeat(root, ambientRoot string) agentidentity.Record {
	me := strings.TrimSpace(os.Getenv(envMe))
	if fsq.ValidateHandle(me) != nil || root == "" || ambientRoot == "" || absPath(resolveRoot(root)) != absPath(resolveRoot(ambientRoot)) {
		return agentidentity.Record{}
	}
	if mismatch, err := sessionPinMismatch(root); err != nil || mismatch != nil {
		return agentidentity.Record{}
	}
	record, err := agentidentity.Read(root, me)
	if err != nil {
		return agentidentity.Record{}
	}
	return record
}

func doctorCoopHooksChecks(root, ambientRoot string) []doctorCheck {
	seat := doctorCoopSeat(root, ambientRoot)
	home, homeErr := os.UserHomeDir()
	// Doctor compares installed command identity. PATH durability is a launch
	// and install warning, not a change to the installed command's identity.
	bin, _, binErr := launch.HookAMQExecutable("", "")
	var checks []doctorCheck
	for _, name := range []string{harness.Claude, harness.Codex} {
		label, remedy := "Claude co-op hooks", "amq coop install-hooks"
		var path string
		var want []hookfile.CommandHook
		var pathErr error
		if name == harness.Codex {
			label = "Codex co-op hooks"
			remedy = "amq coop install-hooks --harness codex, approve the entries in Codex, then start a new chat"
			path, pathErr = codexCoopHooksPath()
			want = codexCoopHooks(bin, codexidentity.ThreadsDir(home))
		} else {
			path = claude.SettingsPath(home)
			want = coopHooks(bin, claudeidentity.SessionsDir(home))
			installed, err := seatStatusHooksInstalled(home)
			if err != nil {
				pathErr = errors.Join(pathErr, err)
			} else if installed {
				version, known, probeErr := dialogguard.ProbeClaudeVersion()
				want = append(want, coopSeatStatusHooks(bin, version, known)...)
				if probeErr != nil {
					// A failed probe cannot establish that supported optional
					// entries are stale. Compare the exact installed settings and
					// report why their version support is unknown.
					current, readErr := os.ReadFile(path)
					if readErr != nil {
						pathErr = errors.Join(pathErr, readErr)
					} else if validateErr := seatstatus.ValidateClaudeSettingsJSON(string(current)); validateErr != nil {
						pathErr = errors.Join(pathErr, validateErr)
					} else {
						checks = append(checks, doctorCheck{Name: label, Status: "ok", Message: fmt.Sprintf("installed co-op hook commands match this amq; Claude version is unknown: %v", probeErr)})
						continue
					}
				}
			}
		}
		check := doctorCheck{Name: label, Status: "warn"}
		if err := errors.Join(homeErr, binErr, pathErr); err != nil {
			check.Message = "cannot resolve co-op hook settings or installer command: " + err.Error()
		} else {
			if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, os.ErrNotExist) && seat.Harness != name {
				continue
			}
			problems, owned, err := coopHookState(path, want)
			switch {
			case err != nil:
				check.Message = "cannot read " + path + ": " + err.Error() + "; the state of the co-op hooks is unknown"
			case owned == 0 && seat.Harness != name:
				continue
			case owned == 0:
				check.Message = fmt.Sprintf("%s is recorded as a %s seat; %s holds no co-op hook entry; install: %s", seat.Handle, name, path, remedy)
			case len(problems) > 0:
				check.Message = strings.Join(problems, "; ") + "; remedy: " + remedy
			default:
				check.Status = "ok"
				check.Message = fmt.Sprintf("the co-op hook commands at %s are the ones this amq installs", path)
			}
		}
		checks = append(checks, check)
	}
	return checks
}
