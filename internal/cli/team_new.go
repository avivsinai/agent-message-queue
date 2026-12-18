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
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/update"
)

const teamNewHelp = `Usage:
  amq team new --dry-run [--repo NAME|PATH] [--lead [harness:]model] [--coders N]
               [--harness HARNESS] [--coder-model MODEL] [--launcher LAUNCHER]
               [--name NAME] [--mission TEXT] [--plan]

Preview a schema-2 team from a configured Git worktree. No team action is
reserved and no project files are changed. Use --plan for JSON.
Not supported on Windows.`

const teamDefaultsHelp = `Usage:
  amq team defaults --lead [harness:]model --coders N:harness:model --launcher LAUNCHER
  amq team defaults --reset

Save or remove owner defaults in ~/.amq/team-defaults.json.`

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
	if err := guardOwnerProofWrite(os.Getenv(envRoot), reservedHumanHandle); err != nil {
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
	if update.NormalizeVersion(strings.TrimSpace(string(output))) != update.NormalizeVersion(cliVersion) {
		return ActionRequiredError("amq and amq-board versions differ; reinstall the matching release")
	}
	return nil
}
