package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestHistoryViewReloadLogOmitsRawError(t *testing.T) {
	const private = "/private/usage/history"
	cache := &serveSnapshot{}
	var logs bytes.Buffer
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format+"\n", args...) }
	var privateLogs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&privateLogs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	cache.reportHistoryProblem(logf, fmt.Errorf("open %s: permission denied", private))
	if !strings.Contains(privateLogs.String(), private) {
		t.Fatalf("private history reload log lost the raw cause: %q", privateLogs.String())
	}
	if logs.String() != "history view not reloaded\n" || strings.Contains(logs.String(), private) {
		t.Fatalf("history log = %q", logs.String())
	}
}

func TestServeProbeAndEvidenceLogsKeepRawCausePrivate(t *testing.T) {
	for _, test := range []struct {
		name, public string
		logError     func(func(string, ...any), error)
	}{
		{name: "probe", public: "snapshot generation not probed", logError: logSnapshotProbe},
		{name: "evidence", public: "snapshot evidence not revalidated", logError: logSnapshotEvidence},
	} {
		t.Run(test.name, func(t *testing.T) {
			const private = "/private/store/snapshot"
			var logs, privateLogs bytes.Buffer
			previous, flags := log.Writer(), log.Flags()
			log.SetOutput(&privateLogs)
			log.SetFlags(0)
			t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
			logf := func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format+"\n", args...) }
			test.logError(logf, fmt.Errorf("open %s: permission denied", private))
			if logs.String() != test.public+"\n" || strings.Contains(logs.String(), private) {
				t.Fatalf("public log = %q", logs.String())
			}
			if !strings.Contains(privateLogs.String(), private) {
				t.Fatalf("private log lost the raw cause: %q", privateLogs.String())
			}
		})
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
