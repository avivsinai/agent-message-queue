package main

import (
	"bytes"
	"context"
	"errors"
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

func TestPrivateDiagnosticLogsEscapeControlAndBidiRunes(t *testing.T) {
	for _, test := range []struct {
		name     string
		logError func(error)
	}{
		{name: "command", logError: func(err error) { logPrivateCommandError([]string{"amq"}, err) }},
		{name: "history", logError: func(err error) { (&serveSnapshot{}).reportHistoryProblem(func(string, ...any) {}, err) }},
		{name: "probe", logError: func(err error) { logSnapshotProbe(func(string, ...any) {}, err) }},
		{name: "evidence", logError: func(err error) { logSnapshotEvidence(func(string, ...any) {}, err) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous, flags := log.Writer(), log.Flags()
			log.SetOutput(&logs)
			log.SetFlags(0)
			t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
			test.logError(errors.New("private\x1b[31m\u202e"))
			if strings.ContainsAny(logs.String(), "\x1b\u202e") {
				t.Fatalf("private log contains an unescaped control or bidi rune: %q", logs.String())
			}
			for _, escaped := range []string{`\x1b`, `\u202e`} {
				if !strings.Contains(logs.String(), escaped) {
					t.Errorf("private log %q does not contain escaped %q", logs.String(), escaped)
				}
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
