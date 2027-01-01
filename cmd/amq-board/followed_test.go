package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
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
	onSend func()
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
	if r.onSend != nil {
		r.onSend()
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
	step := &followedStep{run: run, observer: "watch", recipients: []string{"lead"}, logf: func(format string, args ...any) { fmt.Fprintf(log, format, args...) }}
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
	if len(runner.sent) != 1 || len(runner.calls) != 3 {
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

func TestFollowedStepWaitsAfterAFailedReadToo(t *testing.T) {
	step, runner, cfg, now, log := followedStepFixture(t)
	step.pass(t.Context(), cfg)
	*now = now.Add(9 * time.Minute)
	step.pass(t.Context(), cfg)
	if len(runner.calls) != 2 || !strings.Contains(log.String(), "read failed") {
		t.Fatalf("calls = %v, log = %q; want one failed read and no second one within ten minutes", runner.calls, log)
	}
	*now = now.Add(time.Minute)
	step.pass(t.Context(), cfg)
	if len(runner.calls) != 4 {
		t.Fatalf("calls = %v; want the next read after ten minutes", runner.calls)
	}
}

// Review finding: a state that could not be saved made every pass read GitHub and send the same message again.
func TestFollowedStepDoesNotRepeatWhenItsStateIsNotSaved(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a read-only directory does not refuse writes on Windows or for root")
	}
	step, runner, cfg, now, log := followedStepFixture(t)
	dir := step.run.store.Dir
	mode := func(perm os.FileMode) {
		if err := os.Chmod(dir, perm); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { mode(0o700) })
	pass := func() {
		for range 3 {
			step.pass(t.Context(), cfg)
			*now = now.Add(11 * time.Minute)
		}
	}
	runner.answer = followedStepAnswer("")
	mode(0o500)
	pass()
	if len(runner.calls) != 0 || strings.Count(log.String(), "\n") != 1 {
		t.Fatalf("calls = %v, log = %q; want no request, no message and one line", runner.calls, log)
	}
	mode(0o700)
	runner.onSend = func() { mode(0o500) }
	pass()
	if len(runner.sent) != 1 || strings.Count(log.String(), "\n") != 1 {
		t.Fatalf("sent = %d, log = %q; want one message and no line for the unchanged reason", len(runner.sent), log)
	}
	mode(0o700)
	pass()
	if len(runner.sent) != 1 || !strings.HasSuffix(log.String(), "work again\n") {
		t.Fatalf("sent = %d, log = %q; want recovery without a repeat", len(runner.sent), log)
	}
}

func TestAttachFollowedShowsItemsAndReportsCorruptStateAsNotRead(t *testing.T) {
	step, runner, cfg, _, _ := followedStepFixture(t)
	runner.answer = followedStepAnswer("")
	step.pass(t.Context(), cfg)

	var m board.Model
	attachFollowed(&m, step.run.store, board.DefaultFileConfig(), step.run.dir)
	if m.Followed != nil {
		t.Fatalf("off by default should attach nil, got %+v", m.Followed)
	}
	attachFollowed(&m, step.run.store, cfg, step.run.dir)
	if m.Followed == nil || len(m.Followed.Items) != 1 || m.Followed.Items[0].Repo != "o/r" {
		t.Fatalf("attached followed = %+v", m.Followed)
	}
	if err := os.WriteFile(filepath.Join(step.run.store.Dir, "followed.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	var broken board.Model
	attachFollowed(&broken, step.run.store, cfg, step.run.dir)
	if broken.Followed == nil || !strings.Contains(broken.Followed.ReadError, "not read") {
		t.Fatalf("corrupt state = %+v; want 'not read'", broken.Followed)
	}
}

// Regression test for serveSnapshot.load caching stale model.Followed when
// followed.json or follow_own_items_private changes inside the same clock bucket.
func TestServeSnapshotReloadsFollowedOnFileAndConfigChange(t *testing.T) {
	step, runner, cfg, now, _ := followedStepFixture(t)
	privAnswer := `{"data":{"viewer":{"id":"U_me","login":"me"},"closed":{"nodes":[]},"open":{"nodes":[{"__typename":"Issue","id":"I_priv","number":2,"title":"Private item","state":"OPEN","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T12:05:00Z","repository":{"nameWithOwner":"org/secret","visibility":"PRIVATE"},"comments":{"nodes":[]}}]}}}`
	cfg.FollowOwnItemsPrivate = true
	runner.answer = privAnswer
	step.pass(t.Context(), cfg)

	cache := &serveSnapshot{
		store:     &step.run.store,
		now:       func() time.Time { return *now },
		retroDir:  step.run.dir,
		skipRetro: true,
	}
	noopLog := func(string, ...any) {}
	m1 := cache.load(t.Context(), cfg, noopLog, func() {})
	if m1.Followed == nil || len(m1.Followed.Items) != 1 || !m1.Followed.Items[0].Private {
		t.Fatalf("m1.Followed = %+v; want 1 private item", m1.Followed)
	}
	// Turning follow_own_items_private off in the same clock bucket removes private rows immediately.
	cfgOff := cfg
	cfgOff.FollowOwnItemsPrivate = false
	m2 := cache.load(t.Context(), cfgOff, noopLog, func() {})
	if m2.Followed == nil || len(m2.Followed.Items) != 0 {
		t.Fatalf("m2.Followed after private opt-out = %+v; want 0 items immediately", m2.Followed)
	}
	// Updating followed.json in the same clock bucket invalidates the cache.
	if err := os.WriteFile(filepath.Join(step.run.store.Dir, "followed.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	m3 := cache.load(t.Context(), cfgOff, noopLog, func() {})
	if m3.Followed == nil || !strings.Contains(m3.Followed.ReadError, "not read") {
		t.Fatalf("m3.Followed after followed.json change = %+v; want 'not read'", m3.Followed)
	}
}

// Regression test for review finding (P1): when ReadView fails on reload,
// serveSnapshot.load falls back to c.model and must still re-run attachFollowed
// so turning off follow_own_items_private or follow_own_items_in drops cached
// private rows immediately instead of leaking them from c.model.
func TestServeSnapshotReadViewErrorEnforcesFollowedOptOut(t *testing.T) {
	step, runner, cfg, now, _ := followedStepFixture(t)
	privAnswer := `{"data":{"viewer":{"id":"U_me","login":"me"},"closed":{"nodes":[]},"open":{"nodes":[{"__typename":"Issue","id":"I_priv","number":2,"title":"Private secret","state":"OPEN","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T12:05:00Z","repository":{"nameWithOwner":"org/secret","visibility":"PRIVATE"},"comments":{"nodes":[]}}]}}}`
	cfg.FollowOwnItemsPrivate = true
	runner.answer = privAnswer
	step.pass(t.Context(), cfg)

	cache := &serveSnapshot{
		store:     &step.run.store,
		now:       func() time.Time { return *now },
		retroDir:  step.run.dir,
		skipRetro: true,
	}
	noopLog := func(string, ...any) {}
	m1 := cache.load(t.Context(), cfg, noopLog, func() {})
	if m1.Followed == nil || len(m1.Followed.Items) != 1 || !m1.Followed.Items[0].Private {
		t.Fatalf("m1.Followed = %+v; want 1 private item", m1.Followed)
	}

	// Corrupt published state files so store.ReadView fails and takes the fallback path.
	entries, err := os.ReadDir(step.run.store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "followed.json" {
			continue
		}
		if err := os.WriteFile(filepath.Join(step.run.store.Dir, e.Name()), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Turning follow_own_items_private off during a degraded ReadView must drop private items.
	cfgNoPrivate := cfg
	cfgNoPrivate.FollowOwnItemsPrivate = false
	m2 := cache.load(t.Context(), cfgNoPrivate, noopLog, func() {})
	degraded := false
	for _, src := range m2.Sources {
		if src.Name == "board-state" && src.Status == board.StatusDegraded {
			degraded = true
			break
		}
	}
	if !degraded {
		t.Fatalf("expected ReadView error fallback (board-state degraded), got sources = %+v", m2.Sources)
	}
	if m2.Followed == nil || len(m2.Followed.Items) != 0 {
		t.Fatalf("m2.Followed on ReadView error after private opt-out = %+v; want 0 items", m2.Followed)
	}

	// Turning follow_own_items_in off during a degraded ReadView must clear Followed completely.
	cfgOff := board.DefaultFileConfig()
	m3 := cache.load(t.Context(), cfgOff, noopLog, func() {})
	if m3.Followed != nil {
		t.Fatalf("m3.Followed on ReadView error after follow_own_items_in off = %+v; want nil", m3.Followed)
	}
}
