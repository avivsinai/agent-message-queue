package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/semver"
)

const teamNewHelp = `Usage:
  amq team new [--repo NAME|PATH] [--lead [harness:]model] [--coders N]
               [--harness HARNESS] [--coder-model MODEL]
               [--consultant harness:model] [--launcher LAUNCHER]
               [--name NAME] [--mission TEXT] [--dry-run|--plan]
  amq team new --yes --trust sha256:TRUST_TOKEN [options]
  amq team new --action-id A-... [--choice ITEM=OPTION] [--mission TEXT]

Preview a schema-2 team from a configured Git worktree, then press Enter once
to create it. Without --name, the repository name is lowercased, characters
outside [a-z0-9-] become dashes, repeated dashes collapse, edge dashes are
trimmed, and the result is limited to 40 bytes. The preview shows the derived
Team name. An explicit --name is never rewritten.
--harness and --coder-model require at least one coder seat: pass --coders
greater than 0 when there are no saved coder defaults, saved defaults are
lead-only, or --coders 0 would remove every coder.
--dry-run and --plan stop after the preview, and --plan prints it as JSON.
They change no team, board or project; like every board read, they can create
an empty writer.lock in the board folder, ~/.amq/board-label-key and
~/.amq/board-label-key.lock when these are missing.
An agent session may run a plain preview: --dry-run or --plan, with every value
in --NAME=VALUE form, for example:
  amq team new --dry-run --repo=alpha --name=beta
Its preview has no trust token. The text names the folder and the command the
owner runs there, with the resolved repository name, and the JSON has
"preview_context": "agent_session" and no trust_token. A value with a control
character other than newline and tab is refused. Any other call from an agent
session is refused as before.
One run lists every missing setup step that it finds before the preview, each
with its fix: a worktree that is not configured, no lead or coder model, or no
board for this project on a computer that has a board. An error that stops the
run, such as no queue root, follows the list.
--yes requires the exact preview Trust token, covering the plan and trust
facts. The token also covers the identity of the repository folder on disk.
If that folder is moved away and another folder takes its path, the token
changes. A restart can change it too. A folder that is deleted and created
again can keep the same identity.
Repeat --consultant to replace saved consultant rows in flag order;
--consultant none clears them. --mission - requires --yes --trust.
Windows is unsupported: https://github.com/avivsinai/agent-message-queue/issues/891.
For one coordinator over many repositories, see the guide in amq team --help.
Resume fills the default mission; a custom mission must be given again.
Resume refuses when the folder is missing, or was moved away and another
folder is at its path.`

const teamDefaultsHelp = `Usage:
  amq team defaults --lead [harness:]model --coders N:harness:model [--consultant harness:model] --launcher LAUNCHER
  amq team defaults --reset

Save or remove owner defaults in ~/.amq/team-defaults.json. Repeat --consultant
for multiple saved consultant rows.`

func runTeamNew(args []string) error {
	if len(args) == 1 && isHelp(args[0]) {
		return writeStdoutLine(teamNewHelp)
	}
	return runTeamBoardCompanion("new", args)
}

func runTeamDefaults(args []string) error {
	if len(args) == 1 && isHelp(args[0]) {
		return writeStdoutLine(teamDefaultsHelp)
	}
	return runTeamBoardCompanion("defaults", args)
}

func runTeamBoardCompanion(command string, args []string) error {
	if runtime.GOOS == "windows" {
		return ActionRequiredError("amq team new and team defaults are not supported on Windows")
	}
	// An agent session may run a plain team new preview; amq-board decides again.
	if err := guardOwnerProofWrite(os.Getenv(envRoot), reservedHumanHandle); err != nil && (command != "new" || !teamNewPlainPreview(args)) {
		if command == "new" && teamNewAsksPreview(args) {
			return ContextMismatchError("team %s: %v; an agent session may run a plain preview with every value as --NAME=VALUE", command, err)
		}
		return ContextMismatchError("team %s: %v", command, err)
	}
	path, err := findTeamBoardCompanion()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := validateTeamBoardCompanionVersion(ctx, path); err != nil {
		return err
	}
	return execTeamBoardCompanion(path, append([]string{"team", command}, args...))
}

// teamNewPlainPreview reports whether args are surely a plain preview, which
// an agent session may run. It has no flag table: each argument is a bare
// --dry-run or --plan, or one whole --NAME=VALUE that cannot confirm, resume or
// read stdin. amq-board parses the arguments again and refuses the rest.
func teamNewPlainPreview(args []string) bool {
	preview := false
	for _, arg := range args {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		switch {
		case !strings.HasPrefix(arg, "-") || name == "" || strings.HasPrefix(name, "-"):
			return false // a separate value, a positional, "-", "--" or "---x"
		case name == "dry-run" || name == "plan":
			if hasValue {
				return false
			}
			preview = true
		case !hasValue || value == "-" || slices.Contains([]string{"yes", "trust", "action-id", "choice", "help", "h"}, name):
			return false
		}
	}
	return preview
}

// teamNewAsksPreview reports whether args name --dry-run or --plan, in any
// form, so a refusal can say how a preview from an agent session works.
func teamNewAsksPreview(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		return strings.HasPrefix(arg, "-") && (name == "dry-run" || name == "plan")
	})
}

func findTeamBoardCompanion() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return teamBoardCompanionAt(executable)
}

func teamBoardCompanionAt(executable string) (string, error) {
	name := "amq-board"
	if strings.EqualFold(filepath.Ext(executable), ".exe") {
		name += ".exe"
	}
	path := filepath.Join(filepath.Dir(executable), name)
	info, err := os.Stat(path)
	if err == nil && info.Mode().IsRegular() {
		return path, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("inspect amq-board next to amq: %w", err)
	}
	return "", ActionRequiredError("amq-board must be installed next to amq for team new; PATH fallback is not accepted")
}

func validateTeamBoardCompanionVersion(ctx context.Context, path string) error {
	output, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return fmt.Errorf("read amq-board version: %w", err)
	}
	if semver.Normalize(strings.TrimSpace(string(output))) != semver.Normalize(cliVersion) {
		return ActionRequiredError("amq and amq-board versions differ; reinstall the matching release")
	}
	return nil
}
