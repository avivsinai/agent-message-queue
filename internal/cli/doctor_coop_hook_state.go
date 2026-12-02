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
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	claude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func coopHookVerb(command string) string {
	const start = " --no-update-check coop hook "
	before, after, found := strings.Cut(command, start)
	if !found || before == "" {
		return ""
	}
	if len(after) == 0 {
		return ""
	}
	return strings.Fields(after)[0]
}

// coopHookState compares commands with the exact Spec that the installer
// supplies to Replace. No group selection or ownership rule is copied here.
func coopHookState(path string, want []hookfile.CommandHook) (missing, differs []string, owned int, err error) {
	for _, expected := range want {
		got, err := hookfile.InstalledCommands(path, hookfile.Spec{Event: expected.Event, Marker: expected.Marker, Match: expected.Owns})
		if err != nil {
			return nil, nil, owned, err
		}
		owned += len(got)
		verb := coopHookVerb(expected.Command)
		if len(got) == 0 {
			missing = append(missing, "missing "+expected.Event+" ("+verb+")")
		} else if !slices.Contains(got, expected.Command) {
			differs = append(differs, expected.Event+" ("+verb+") is not the entry this amq installs")
		}
	}
	return missing, differs, owned, nil
}

func doctorCoopHookCheck(path string, want []hookfile.CommandHook, name, handle, identity string) (doctorCheck, bool) {
	check := doctorCheck{Name: name + " co-op hooks"}
	missing, differs, owned, err := coopHookState(path, want)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		check.Status = "warn"
		check.Message = "cannot read " + path + ": " + err.Error() + "; the state of the co-op hooks is unknown"
		return check, true
	}
	if owned == 0 {
		if identity == "" {
			return doctorCheck{}, false
		}
		check.Status = "warn"
		check.Message = handle + " is recorded as a " + identity + " seat; " + path + " holds no co-op hook entry; install: " + coopHookInstallRemedy(name)
		return check, true
	}
	problems := make([]string, 0, len(missing)+len(differs))
	for k := 0; k < len(missing) || k < len(differs); k++ {
		if k < len(missing) {
			problems = append(problems, missing[k])
		}
		if k < len(differs) {
			problems = append(problems, differs[k])
		}
	}
	if len(problems) != 0 {
		check.Status = "warn"
		check.Message = strings.Join(problems, "; ") + "; remedy: " + coopHookInstallRemedy(name)
		return check, true
	}
	check.Status = "ok"
	check.Message = fmt.Sprintf("the co-op hook commands at %s are the ones this amq installs", path)
	return check, true
}

func coopHookInstallRemedy(name string) string {
	if name == harness.Codex {
		return "amq coop install-hooks --harness codex, approve the entries in Codex, then start a new chat"
	}
	return "amq coop install-hooks"
}

// doctorCoopHooksChecks reads only the verified ambient participant's record.
// It never names another mailbox or treats a handle alone as a harness.
func doctorCoopHooksChecks(root string, rootExplicit bool) []doctorCheck {
	home, homeErr := os.UserHomeDir()
	bin, binErr := os.Executable()
	me, identity := "", ""
	if !rootExplicit && root != "" {
		pinned := strings.TrimSpace(os.Getenv(envRoot))
		if pinned != "" && absPath(resolveRoot(pinned)) == absPath(resolveRoot(root)) {
			me = strings.TrimSpace(os.Getenv(envMe))
			if me != "" {
				if mismatch, err := sessionPinMismatch(root); err == nil && mismatch == nil {
					if record, err := agentidentity.Read(root, me); err == nil && (record.Harness == harness.Claude || record.Harness == harness.Codex) {
						identity = record.Harness
					}
				}
			}
		}
	}
	checks := make([]doctorCheck, 0, 2)
	for _, name := range []string{harness.Claude, harness.Codex} {
		label := "Claude"
		if name == harness.Codex {
			label = "Codex"
		}
		check := doctorCheck{Name: label + " co-op hooks"}
		var path string
		var want []hookfile.CommandHook
		if homeErr != nil || binErr != nil {
			check.Status = "warn"
			check.Message = "cannot build the co-op hook command: " + errors.Join(homeErr, binErr).Error() + "; the state of the co-op hooks is unknown"
			checks = append(checks, check)
			continue
		}
		if name == harness.Claude {
			path = claude.SettingsPath(home)
			want = coopHooks(bin, claudeidentity.SessionsDir(home))
		} else {
			var err error
			path, err = codexCoopHooksPath()
			if err != nil {
				check.Status = "warn"
				check.Message = "cannot resolve the Codex hooks path: " + err.Error() + "; the state of the co-op hooks is unknown"
				checks = append(checks, check)
				continue
			}
			want = codexCoopHooks(bin, codexidentity.ThreadsDir(home))
		}
		if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
			continue
		}
		seatIdentity := ""
		if identity == name {
			seatIdentity = name
		}
		if check, ok := doctorCoopHookCheck(path, want, label, me, seatIdentity); ok {
			checks = append(checks, check)
		}
	}
	return checks
}
