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
// CLI: a chat id the CLI will open with --resume. It reports false when the
// launch must run unchanged and the sidecar takes the chat-store-scan path.
func cursorCreateChatForNaming(binaryPath string, env []string, dir string, agentArgs []string) (string, bool, string) {
	if launch.ProviderForExecutable(binaryPath) != launch.CursorProvider {
		return "", false, ""
	}
	if cursorArgsSelectChat(agentArgs) {
		return "", false, "your own arguments select a chat or a mode"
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

func cursorCreatedChatNotFoundWarning(id string) string {
	return fmt.Sprintf("Cursor did not open chat %s (is a workspace trust prompt open?)", id)
}
