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
  amq team new [PATH | --repo NAME|PATH] [--lead [harness:]model] [--coders N]
               [--harness HARNESS] [--coder-model MODEL]
               [--coder harness:model ...]
               [--consultant harness:model] [--launcher LAUNCHER]
               [--name NAME] [--mission TEXT] [--dry-run|--plan|--request]
  amq team new --yes --trust sha256:TRUST_TOKEN [options]
  amq team new --withdraw A-...
  amq team new --action-id A-... [--choice ITEM=OPTION] [--mission TEXT]

Preview a schema-2 team for a Git worktree, then press Enter once to create
it. Run it in the hub folder and give the path of the repository, for example:
  amq team new ~/src/repo-a
The path can come before or after the flags, or as --repo. A path that no
team.roots entry names needs no setup step: the preview says so, and Enter
approves the path. It must be the top folder of a Git worktree, and its name
is the folder name.
Flags come first, then saved team defaults. Without both, the lead runs the
lead model of the first harness of the repository (claude-opus-5-5 on
claude, or else the first model in sorted alias order), and there is one
coder: the first default coder of the team.roots entry, or else a coder like
the lead. A path that no entry names uses claude. The team uses the managed
launchers of the team.roots entry in their order, and the first available
one starts it; a path that no entry names uses the order in
.amq/launch.local.json of the hub folder.
In the owner's run, team new brings the board up to date before the preview.
When the queue has no board, it asks once on a terminal; Enter makes the
board and prints "Board: created for <queue>", and end of input or any other
answer makes nothing. Without a terminal on stdin and stdout, it asks nothing
and makes no board. If the queue had a board, stop and restore
<queue>/extensions/board instead. amq-board sync --init also makes a board,
and so does the owner's amq setup --coordinator for a new hub queue.
A board folder on a computer with no board host identity stops every run:
use the board on the computer that made it, or restore board-host-id in the
AMQ home.
Without --name, the repository name is lowercased, characters
outside [a-z0-9-] become dashes, repeated dashes collapse, edge dashes are
trimmed, and the result is limited to 40 bytes. The preview shows the derived
Team name. An explicit --name is never rewritten.
--harness and --coder-model require at least one coder seat: pass --coders
greater than 0 when saved defaults are lead-only, or when --coders 0 would
remove every coder.
Repeat --coder harness:model to give each coder its own harness and model,
in flag order, for example:
  amq team new ~/src/repo-a --coder codex:gpt-5.5 --coder claude:claude-sonnet-5
--coder replaces saved coder rows and cannot be combined with --coders,
--harness or --coder-model. When saved coders are mixed, --coders N accepts
them only for their own count, or 0 for no coders; for another count, pass
--harness and --coder-model, or one --coder per coder. Zero coders keeps the
saved consultants, and --coders 0 --consultant none gives the lead alone.
--dry-run and --plan stop after the preview, and --plan prints it as JSON.
They change no team, board or project. A board that is missing or stale
stops them, and a missing board also stops --yes.
An agent session may run a plain preview, for example:
  amq team new --dry-run ~/src/repo-a
Its preview has no trust token. The text names the folder and the command the
owner runs there, and the JSON has "preview_context": "agent_session" and no
trust_token. To ask for creation instead, use --request. It saves the exact
plan and requester for an owner passkey decision in the board Inbox, creates
no team, and reuses the same unexpired open request. It brings a board that
exists up to date first and never makes one; without a board on the computer,
the refusal names the command for the owner. Its lifetime is the
board's ordinary owner-question lifetime. --withdraw A-... lets the same
coordinator withdraw its own open request. A value or a folder name with a
control character other than newline and tab is refused. Any other call from
an agent session is refused as before.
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
  amq team defaults --lead [harness:]model (--coders N:harness:model | --coder harness:model ...) [--consultant harness:model] --launcher LAUNCHER
  amq team defaults --reset

Save or remove owner defaults in ~/.amq/team-defaults.json. Repeat --consultant
for multiple saved consultant rows. Repeat --coder, in place of --coders, to
save coders with different harnesses or models; team new uses them in that
order.`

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
	// An agent session may run a team new preview; amq-board decides again.
	if err := guardOwnerProofWrite(os.Getenv(envRoot), reservedHumanHandle); err != nil && (command != "new" || !teamNewAsksPreview(args)) {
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

// teamNewAsksPreview reports whether a preview, request, or withdrawal flag
// is among args. amq-board parses them and runs the owner check again.
func teamNewAsksPreview(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		return slices.Contains([]string{"--dry-run", "-dry-run", "--plan", "-plan", "--request", "-request", "--withdraw", "-withdraw"}, arg) ||
			strings.HasPrefix(arg, "--withdraw=") || strings.HasPrefix(arg, "-withdraw=")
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
