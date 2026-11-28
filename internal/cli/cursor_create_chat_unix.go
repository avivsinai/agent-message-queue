//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const cursorCreateChatTimeout = 5 * time.Second

// cursorCreateChatWaitDelay bounds how long a descendant that outlived the
// child may hold the output pipe after the child was reaped.
var cursorCreateChatWaitDelay = 500 * time.Millisecond

// cursorArgsSelectChat reports whether the user's own arguments select a
// chat or a non-interactive mode, so coop exec must not create a chat for
// them.
func cursorArgsSelectChat(args []string) bool {
	subcommands := map[string]bool{
		"resume": true, "ls": true, "persist": true, "login": true,
		"logout": true, "mcp": true, "plugin": true, "worker": true,
		"status": true, "whoami": true, "models": true, "team": true,
		"bedrock": true, "about": true, "update": true, "create-chat": true,
		"generate-rule": true, "rule": true, "help": true,
		"install-shell-integration": true, "uninstall-shell-integration": true,
		"agent": true,
	}
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "-") {
			switch arg {
			case "--resume", "--continue", "-p", "--print", "--list-models",
				"-v", "--version", "-h", "--help":
				return true
			}
			if strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "--continue=") {
				return true
			}
			continue
		}
		if subcommands[arg] {
			return true
		}
	}
	return false
}

var cursorChatIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var cursorCreateChatRun = func(binaryPath string, env []string, dir string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, "create-chat")
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdin = nil
	// The bound is real: the child runs in its own process group and a
	// grandchild that holds stdout cannot stretch it. Cancellation kills the
	// group, and WaitDelay closes the pipes after the child is reaped.
	cursorOwnProcessGroup(cmd)
	cmd.WaitDelay = cursorCreateChatWaitDelay
	out, err := cmd.Output()
	if err != nil {
		reason := errString(err)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			reason = fmt.Sprintf("exit status %d", exitErr.ExitCode())
		}
		if ctx.Err() == context.DeadlineExceeded {
			reason = "timed out"
		}
		return "", errors.New(reason)
	}
	return string(out), nil
}

// cursorCreateChat asks the Cursor CLI for a fresh chat id. Only one strict
// UUID in the output counts; anything else is a failure.
func cursorCreateChat(binaryPath string, env []string, dir string) (string, error) {
	out, err := cursorCreateChatRun(binaryPath, env, dir, cursorCreateChatTimeout)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if !cursorChatIDRe.MatchString(id) {
		return "", fmt.Errorf("output is not one chat id")
	}
	return id, nil
}

// cursorCreateChatForNaming prepares a created-chat launch for the Cursor
// CLI: a chat id the CLI will open with --resume. It reports created=false
// and an empty reason when the launch must run unchanged with no message:
// not a Cursor launch, or the caller's own arguments select a chat or a
// mode so no chat was attempted. A non-empty reason is a failed attempt
// the person is told about.
func cursorCreateChatForNaming(binaryPath string, env []string, dir string, agentArgs []string) (string, bool, string) {
	if launch.ProviderForExecutable(binaryPath) != launch.CursorProvider {
		return "", false, ""
	}
	if cursorArgsSelectChat(agentArgs) {
		return "", false, ""
	}
	id, err := cursorCreateChat(binaryPath, env, dir)
	if err != nil {
		return "", false, err.Error()
	}
	return id, true, ""
}

func cursorCreatedChatFallbackLine(reason string) string {
	return fmt.Sprintf("cursor chat was not created for naming (%s); naming falls back to the chat store scan", reason)
}

// cursorCreatedChatIDForNaming decides chat creation for one coop exec of the
// Cursor CLI: it returns the created chat id, or a fallback reason when the
// launch must run unchanged. The caller's arguments stay untouched: naming
// decides on them before the created id is prepended, so the launch's own
// --resume never reads as a chat selection the caller made.
func cursorCreatedChatIDForNaming(binaryPath string, env []string, dir string, agentArgs []string) (string, string) {
	id, created, reason := cursorCreateChatForNaming(binaryPath, env, dir, agentArgs)
	if created {
		return id, ""
	}
	return "", reason
}

// cursorPrependCreatedChatID places the created chat's --resume before the
// caller's arguments. It is applied after the naming decision.
func cursorPrependCreatedChatID(agentArgs []string, createdChatID string) []string {
	if createdChatID == "" {
		return agentArgs
	}
	return append([]string{"--resume", createdChatID}, agentArgs...)
}

func cursorCreatedChatNotFoundWarning(id string) string {
	return fmt.Sprintf("Cursor did not open chat %s (is a workspace trust prompt open?)", id)
}

func cursorCreatedChatAmbiguousWarning(id string) string {
	return fmt.Sprintf("two Cursor chat records carry id %s", id)
}
