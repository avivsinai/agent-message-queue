package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type codexGoalsRunner func(context.Context, []string) ([]byte, error)

func (r codexGoalsRunner) Run(ctx context.Context, _ string, argv []string) ([]byte, error) {
	return r(ctx, argv)
}

func (r codexGoalsRunner) RunLimited(ctx context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return r(ctx, argv)
}

// Slice 5b: one scrubbed store protects state mapping and project payload
// eligibility. The foreign-project row is the design's finding 6 regression;
// unknown file versions must not be interpreted as the supported schema.
func TestCodexGoalsReadVersionedStore(t *testing.T) {
	db, err := os.ReadFile("testdata/codex-goals_1.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"project goals", "foreign project", "unknown version", "busy database"} {
		t.Run(name, func(t *testing.T) {
			home, project := t.TempDir(), t.TempDir()
			t.Setenv("CODEX_HOME", home)
			file := "goals_1.sqlite"
			if name == "unknown version" {
				file = "goals_2.sqlite"
			}
			if err := os.WriteFile(filepath.Join(home, file), db, 0o600); err != nil {
				t.Fatal(err)
			}
			cwd := project
			if name == "foreign project" {
				cwd = t.TempDir()
			}
			meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": "019f0000-0000-7000-8000-000000000001", "cwd": cwd}})
			if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "sessions", "rollout-test-019f0000-0000-7000-8000-000000000001.jsonl"), append(meta, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			if err = os.Chtimes(filepath.Join(home, "sessions", "rollout-test-019f0000-0000-7000-8000-000000000001.jsonl"), old, old); err != nil {
				t.Fatal(err)
			}
			var conversations []map[string]string
			if name == "project goals" || name == "busy database" {
				for i := 2; i <= 6; i++ {
					conversations = append(conversations, map[string]string{"handle": "codex", "provider": "codex", "id": fmt.Sprintf("019f0000-0000-7000-8000-%012d", i), "state": "ready"})
				}
			}
			listing, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "s1", "conversations": conversations}}})
			queries := 0
			runner := codexGoalsRunner(func(_ context.Context, argv []string) ([]byte, error) {
				switch argv[0] {
				case "amq":
					if argv[1] == "session" {
						return listing, nil
					}
					return []byte(`[{"name":"s1","agents":[{"handle":"codex","active":true}]}]`), nil
				case "git":
					return []byte("worktree " + project + "\x00\x00"), nil
				case "sqlite3":
					queries++
					if name == "busy database" {
						return nil, fmt.Errorf("database is locked")
					}
					if name != "project goals" {
						t.Fatal("ineligible goal payload selected")
					}
					joined := strings.Join(argv, " ")
					if !strings.Contains(joined, "-readonly") || !strings.Contains(joined, "mode=ro") || strings.Contains(joined, "immutable") {
						t.Fatal("query must use a live read-only connection")
					}
					query := argv[len(argv)-1]
					if !strings.Contains(query, "SELECT thread_id, goal_id, objective, status, updated_at_ms FROM thread_goals WHERE thread_id IN (") {
						t.Fatal("query must project named fields for eligible threads")
					}
					sqlite, err := exec.LookPath("sqlite3")
					if err != nil {
						if errors.Is(err, exec.ErrNotFound) {
							t.Skip("sqlite3 not found")
						}
						t.Fatal(err)
					}
					// PR #1202 review: the happy path must execute the actual query,
					// so a wrong table or column fails against the fixture schema.
					// The fixture child runs under the test's deadline, not the
					// production 2 s read deadline: a loaded macOS runner killed
					// it at 2.01 s (CI run 40174175830).
					childCtx := context.Background()
					if deadline, ok := t.Deadline(); ok {
						var cancel context.CancelFunc
						childCtx, cancel = context.WithDeadline(childCtx, deadline)
						defer cancel()
					}
					output, err := exec.CommandContext(childCtx, sqlite, argv[1:]...).CombinedOutput()
					if err != nil {
						return nil, fmt.Errorf("sqlite3 fixture query: %w: %s", err, output)
					}
					return output, nil
				}
				return nil, fmt.Errorf("unexpected command %v", argv)
			})
			env := board.Env{Dir: project, Now: func() time.Time { return time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC) }, Run: runner}
			got := (CodexGoals{}).Read(context.Background(), env)
			if name == "unknown version" {
				want := "format goals_2.sqlite not supported"
				if got.Status != board.StatusDegraded || got.Detail != want || queries != 0 {
					t.Fatalf("unknown version result: %+v, want detail %q", got, want)
				}
				return
			}
			if name == "busy database" {
				if got.Status != board.StatusDegraded || !strings.Contains(got.Detail, "could not be read") || len(got.Items) != 0 {
					t.Fatalf("busy database result: %+v", got)
				}
				return
			}
			if got.Status != board.StatusOK {
				t.Fatalf("read: %+v", got)
			}
			if name == "foreign project" {
				if len(got.Items) != 0 || queries != 0 {
					t.Fatal("foreign project contributed payload")
				}
				return
			}
			want := []board.State{board.StateActive, board.StateBlocked, board.StatePlanned, board.StateBlocked, board.StateBlocked, board.StateDone}
			if queries != 1 || len(got.Items) != len(want) {
				t.Fatalf("queries=%d items=%+v", queries, got.Items)
			}
			for i, it := range got.Items {
				if it.State != want[i] || (i > 0 && (it.Owner.Handle != "codex" || it.Owner.Session != "s1")) || (i == 0 && it.Owner.Kind != board.OwnerUnmapped) || it.Structural != (i > 0) || it.Ref.String() != fmt.Sprintf("codex-goal:119f0000-0000-4000-8000-%012d", i+1) || it.Container != fmt.Sprintf("019f0000-0000-7000-8000-%012d", i+1) {
					t.Errorf("item %d: %+v", i, it)
				}
			}
		})
	}
}

// amq-board showed codex-goals degraded on the owner's Mac (2026-11-09):
// goals_1.sqlite is in WAL mode and Codex had checkpointed and removed its
// -wal. That state is consistent; the read must open the main file
// immutable and create no sidecar.
func TestCodexGoalsReadCheckpointedWALDatabase(t *testing.T) {
	db, err := os.ReadFile("testdata/codex-goals_1.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	db[18], db[19] = 2, 2
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "goals_1.sqlite"), db, 0o600); err != nil {
		t.Fatal(err)
	}
	thread := "019f0000-0000-7000-8000-000000000002"
	listing, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "s1", "conversations": []any{map[string]string{"handle": "codex", "provider": "codex", "id": thread, "state": "ready"}}}}})
	runner := codexGoalsRunner(func(_ context.Context, argv []string) ([]byte, error) {
		switch argv[0] {
		case "amq":
			if argv[1] == "session" {
				return listing, nil
			}
			return []byte(`[{"name":"s1","agents":[{"handle":"codex","active":true}]}]`), nil
		case "git":
			return []byte("worktree " + project + "\x00\x00"), nil
		case "sqlite3":
			if !strings.Contains(strings.Join(argv, " "), "mode=ro&immutable=1") {
				t.Fatalf("checkpointed WAL read must be immutable: %v", argv)
			}
			return []byte(`[{"thread_id":"` + thread + `","goal_id":"119f0000-0000-4000-8000-000000000002","objective":"Ship it","status":"active","updated_at_ms":1}]`), nil
		}
		return nil, fmt.Errorf("unexpected command %v", argv)
	})
	env := board.Env{Dir: project, Now: time.Now, Run: runner}
	got := (CodexGoals{}).Read(context.Background(), env)
	if got.Status != board.StatusOK || len(got.Items) != 1 {
		t.Fatalf("checkpointed WAL read: %+v", got)
	}
	if sidecars, _ := filepath.Glob(filepath.Join(home, "goals_1.sqlite-*")); len(sidecars) != 0 {
		t.Fatalf("read created %v", sidecars)
	}
}

// amq-board floor notice "codex goals database is unreadable" (2026-12-14):
// Codex left an empty -wal and no -shm beside a WAL-mode database. An empty
// WAL holds no frames, so the main file is the whole database.
func TestCodexGoalsReadableEmptyWALWithoutSHM(t *testing.T) {
	db, err := os.ReadFile("testdata/codex-goals_1.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	db[18], db[19] = 2, 2
	path := filepath.Join(t.TempDir(), "goals_1.sqlite")
	if err := os.WriteFile(path, db, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stamp, err := codexGoalsReadable(path); err != nil || stamp == nil {
		t.Fatalf("empty WAL without shm: stamp=%v err=%v", stamp, err)
	}
}

// One unreadable rollout is skipped and named; the readable sessions still
// resolve (audit 2026-11-10).
func TestCodexGoalSessionsSkipUnreadableRollout(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	good, bad := "019f0000-0000-7000-8000-000000000001", "019f0000-0000-7000-8000-000000000002"
	meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": good, "cwd": project}})
	if err := os.WriteFile(filepath.Join(home, "sessions", "rollout-a-"+good+".jsonl"), append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(home, "sessions", "rollout-a-"+bad+".jsonl")
	if err := os.WriteFile(badPath, []byte("{}\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	runner := codexGoalsRunner(func(_ context.Context, argv []string) ([]byte, error) {
		return []byte("worktree " + project + "\x00\x00"), nil
	})
	env := board.Env{Dir: project, Now: time.Now, Run: runner}
	eligible, coverage, err := codexGoalSessions(context.Background(), env, home, nil, nil)
	if err != nil || len(eligible) != 1 || coverage.Unresolved != 1 || !strings.Contains(coverage.Detail, "-"+bad+".jsonl") {
		t.Fatalf("eligible %v, coverage %+v, err %v", eligible, coverage, err)
	}
}

func TestCodexUnreadableGoalsDatabaseHasPublicReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions")
	}
	home := t.TempDir()
	db := filepath.Join(home, "goals_1.sqlite")
	if err := os.WriteFile(db, []byte("goals"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(db, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(db, 0o600) })
	result := (CodexGoals{Home: home}).Read(context.Background(), board.Env{Dir: t.TempDir(), Now: time.Now})
	if result.Detail != "codex goals database is unreadable" || !result.ReadFailed || strings.Contains(result.Detail, home) {
		t.Fatalf("unreadable database exposed its path or lost its fixed reason: %+v", result)
	}
}

// A machine with no Codex home at all is a source that is not present, not
// a failed read: check must not report `source_failed` for it. A permission
// error on an existing home stays a failed read.
func TestCodexAbsentHomeIsUnavailableNotFailed(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	env := board.Env{Dir: t.TempDir(), Now: func() time.Time { return now }, LookPath: func(string) (string, error) { return "", nil }}
	missing := filepath.Join(t.TempDir(), "no-such-codex-home")
	result := (CodexGoals{Home: missing}).Read(context.Background(), env)
	if result.Status != board.StatusUnavailable || result.ReadFailed || !result.HomeAbsent {
		t.Fatalf("absent home: status=%s readFailed=%v homeAbsent=%v detail=%q", result.Status, result.ReadFailed, result.HomeAbsent, result.Detail)
	}
	// The absence names only the configured home's public label.
	if result.Detail != "codex home is absent" || strings.Contains(result.Detail, missing) {
		t.Fatalf("absence detail %q does not name the configured path %q", result.Detail, missing)
	}
	// A review found that a Codex home with no goals store read as a source
	// that the board could not read: nothing failed, it is not set up.
	if result = (CodexGoals{Home: t.TempDir()}).Read(context.Background(), env); result.Status != board.StatusUnavailable || result.ReadFailed || !result.HomeAbsent {
		t.Fatalf("home with no goals store: status=%s readFailed=%v homeAbsent=%v detail=%q", result.Status, result.ReadFailed, result.HomeAbsent, result.Detail)
	}
	// A review found that a computer without sqlite3 reported a failed source
	// also when it had no Codex home. A home that exists still needs sqlite3.
	// The next review found that a home that is a broken link was called absent.
	dangling := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(missing, dangling); err != nil {
		t.Fatal(err)
	}
	if result = (CodexGoals{Home: dangling}).Read(context.Background(), env); !result.ReadFailed || result.HomeAbsent {
		t.Fatalf("broken home link: readFailed=%v homeAbsent=%v detail=%q", result.ReadFailed, result.HomeAbsent, result.Detail)
	}
	env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	for home, absent := range map[string]bool{missing: true, dangling: false, t.TempDir(): false} {
		if ok, result := (CodexGoals{Home: home}).Discover(env); ok || result.HomeAbsent != absent {
			t.Fatalf("no sqlite3, home absent %v: ok=%v homeAbsent=%v detail=%q", absent, ok, result.HomeAbsent, result.Detail)
		}
	}
	locked, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	result = (CodexGoals{Home: locked}).Read(context.Background(), env)
	if result.Status == board.StatusUnavailable || !result.ReadFailed || result.HomeAbsent || strings.Contains(result.Detail, locked) {
		t.Fatalf("unreadable home: status=%s readFailed=%v homeAbsent=%v detail=%q", result.Status, result.ReadFailed, result.HomeAbsent, result.Detail)
	}
}
