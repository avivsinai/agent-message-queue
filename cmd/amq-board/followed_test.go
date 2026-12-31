package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type followedFakeRunner struct {
	answer string
	fail   bool
	calls  []string
	sent   []string
	body   string
}

func (r *followedFakeRunner) WithInput(in io.Reader) board.Runner {
	raw, _ := io.ReadAll(in)
	r.body = string(raw)
	return r
}

func (r *followedFakeRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.calls = append(r.calls, argv[0])
	switch argv[0] {
	case "git":
		return nil, exitcode.WithExitCode(2, errors.New("no origin"))
	case "gh":
		return []byte(r.answer), nil
	}
	if r.fail {
		return nil, errors.New("not delivered")
	}
	r.sent = append(r.sent, strings.Join(argv, " ")+"\n"+r.body)
	return nil, nil
}

func (r *followedFakeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func followedStepFixture(t *testing.T) (*followedStep, *followedFakeRunner, board.FileConfig, *time.Time, *strings.Builder) {
	t.Helper()
	run, _ := watchFixture(t)
	runner := &followedFakeRunner{}
	now, log := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), &strings.Builder{}
	run.env = board.Env{Dir: run.dir, Run: runner, Now: func() time.Time { return now }, LookPath: func(string) (string, error) { return "gh", nil }}
	cfg := board.DefaultFileConfig()
	cfg.FollowOwnItemsIn = run.dir
	step := &followedStep{run: run, observer: "watch", recipients: []string{"lead"}, logf: func(format string, args ...any) { log.WriteString(format); _ = args }}
	return step, runner, cfg, &now, log
}

func followedStepAnswer(comments string) string {
	return `{"data":{"viewer":{"id":"U_me","login":"me"},"closed":{"nodes":[]},"open":{"nodes":[{"__typename":"Issue","id":"I_1","number":1,"state":"OPEN","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T12:05:00Z","repository":{"nameWithOwner":"o/r","visibility":"PUBLIC"},"comments":{"nodes":[` + comments + `]}}]}}}`
}

func TestFollowedStepIsOffUnlessThisProjectIsNamed(t *testing.T) {
	step, runner, cfg, _, log := followedStepFixture(t)
	other, noGitHub := cfg, cfg
	other.FollowOwnItemsIn = t.TempDir()
	noGitHub.SourceGitHub = false
	for name, cfg := range map[string]board.FileConfig{"default": board.DefaultFileConfig(), "another project": other, "GitHub source off": noGitHub} {
		step.pass(t.Context(), cfg)
		if _, err := os.Stat(filepath.Join(step.run.store.Dir, "followed.json")); len(runner.calls) != 0 || log.Len() != 0 || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: calls = %v, log = %q, state = %v; want nothing", name, runner.calls, log, err)
		}
	}
}

func TestFollowedStepSendsNewsInItsOwnLane(t *testing.T) {
	step, runner, cfg, now, _ := followedStepFixture(t)
	runner.answer = followedStepAnswer("")
	step.pass(t.Context(), cfg)
	step.pass(t.Context(), cfg)
	if len(runner.sent) != 1 || len(runner.calls) != 4 {
		t.Fatalf("sent = %v, calls = %v; want one first message and no second read within ten minutes", runner.sent, runner.calls)
	}
	runner.answer = followedStepAnswer(`{"id":"C_1","url":"https://github.com/o/r/issues/1#issuecomment-5","createdAt":"2026-01-02T12:05:00Z","author":{"__typename":"User","login":"ann"}}`)
	runner.fail = true
	*now = now.Add(10 * time.Minute)
	step.pass(t.Context(), cfg)
	runner.fail = false
	for range 2 {
		*now = now.Add(10 * time.Minute)
		step.pass(t.Context(), cfg)
	}
	if len(runner.sent) != 2 {
		t.Fatalf("sent = %q; want the unsent news once", runner.sent)
	}
	for _, want := range []string{"--me watch --to lead --kind status --labels followed --notify passive --subject Followed items: 1 update --body -", "Reply by ann, 2026-01-02 12:05 UTC: https://github.com/o/r/issues/1#issuecomment-5"} {
		if !strings.Contains(runner.sent[1], want) {
			t.Errorf("message = %q, want %q", runner.sent[1], want)
		}
	}
	step.pass(t.Context(), board.DefaultFileConfig())
	if _, err := os.Stat(filepath.Join(step.run.store.Dir, "followed.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state after switching off = %v, want removed", err)
	}
}
