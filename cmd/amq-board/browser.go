package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type boardScriptRunner func(ctx context.Context, argv []string, script string) error

func openBoardURL(ctx context.Context, target string, run boardScriptRunner) error {
	chrome := fmt.Sprintf(`tell application "Google Chrome" to open location %q`, target)
	if err := runBoardBrowserScript(ctx, run, chrome); err != nil {
		if fallbackErr := openBoardDefaultURL(ctx, target, run); fallbackErr != nil {
			return errors.Join(fmt.Errorf("open board in Chrome: %w", err), fmt.Errorf("open board in default browser: %w", fallbackErr))
		}
	}
	return nil
}

func openBoardDefaultURL(ctx context.Context, target string, run boardScriptRunner) error {
	return runBoardBrowserScript(ctx, run, fmt.Sprintf(`open location %q`, target))
}

func runBoardBrowserScript(ctx context.Context, run boardScriptRunner, script string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return run(ctx, []string{"/usr/bin/osascript", "-"}, script)
}

// runBoardScript keeps the URL-bearing script out of argv and drops any output that could echo it.
func runBoardScript(ctx context.Context, argv []string, script string) error {
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Stdin = strings.NewReader(script)
	return command.Run()
}
