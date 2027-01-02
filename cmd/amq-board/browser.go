package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type boardScriptRunner func(ctx context.Context, argv []string, script string) error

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
