package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestHistoryViewReloadLogOmitsRawError(t *testing.T) {
	const private = "/private/usage/history"
	cache := &serveSnapshot{}
	var logs bytes.Buffer
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format+"\n", args...) }
	cache.reportHistoryProblem(logf, fmt.Errorf("open %s: permission denied", private))
	if logs.String() != "history view not reloaded\n" || strings.Contains(logs.String(), private) {
		t.Fatalf("history log = %q", logs.String())
	}
}

type failingTokenRunner struct{ err error }

func (r failingTokenRunner) Run(context.Context, string, []string) ([]byte, error) {
	return nil, r.err
}
func (r failingTokenRunner) RunLimited(context.Context, string, []string, int) ([]byte, error) {
	return nil, r.err
}

func TestGitHubTokenErrorLogOmitsRawError(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	const private = "/private/github/token"
	env := board.Env{
		Run:      failingTokenRunner{err: fmt.Errorf("gh: root=%s", private)},
		LookPath: func(string) (string, error) { return "/gh", nil },
	}
	var logs bytes.Buffer
	token := &ghToken{}
	_, _ = token.get(context.Background(), env, func(format string, args ...any) {
		_, _ = fmt.Fprintf(&logs, format+"\n", args...)
	})
	if logs.String() != "GitHub token not read; each gh call reads it: token read failed\n" || strings.Contains(logs.String(), private) {
		t.Fatalf("token log = %q", logs.String())
	}
}
