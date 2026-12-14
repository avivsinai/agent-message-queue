package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// amq-board showed "Claude task producer version unsupported" and no tasks
// for the installed Claude Code 2.1.312 (2026-10-29): a version list gated a
// payload whose shape was unchanged. This unit fixture exercises schema and
// project/list bindings, not live native task acceptance.
func TestClaudeNativeTasksUseHomeListAndTaskIdentity(t *testing.T) {
	version := "2.1.312"
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := "019f0000-0000-7000-8000-000000000001"
	for _, dir := range []string{filepath.Join(home, "tasks", session), filepath.Join(home, "tasks", "custom-team"), filepath.Join(home, "projects", "project")} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	payload := []byte(`{"id":"1","subject":"Deliver native outcome","description":"Native task description","activeForm":"Delivering outcome","owner":"native-worker","status":"in_progress","blocks":[],"blockedBy":[],"metadata":{"origin":"native"}}`)
	for _, list := range []string{session, "custom-team"} {
		if err = os.WriteFile(filepath.Join(home, "tasks", list, "1.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	header, _ := json.Marshal(map[string]string{"sessionId": session, "cwd": project, "version": version})
	if err = os.WriteFile(filepath.Join(home, "projects", "project", session+".jsonl"), append(header, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := captureRunner{"claude --version": []byte(version + " (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + project + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[{"name":"s1","conversations":[{"provider":"claude","state":"ready","id":"` + session + `","handle":"host-agent"}]}]}`)}
	env := board.Env{LabelKey: testLabelKey, Dir: project, Now: time.Now, Run: runner}
	result := (ClaudeTasks{Home: home}).Read(context.Background(), env)
	if len(result.Items) != 1 || result.Items[0].Namespace != board.ClaudeListKey(home, session) || result.Items[0].Ref.ID != "1" || result.Items[0].NativeOwner != "native-worker" || result.Items[0].Owner.Kind != board.OwnerUnmapped || result.Items[0].HostAttribution == nil || result.Items[0].HostAttribution.Handle != "host-agent" {
		t.Fatalf("default native binding: %+v", result.Items)
	}
	if result.Version != "Claude Code "+version+" filesystem" {
		t.Fatalf("producer version: %q", result.Version)
	}
	key := board.ClaudeListKey(home, "custom-team")
	binding := board.ClaudeListBinding{Home: home, List: "custom-team", Revision: "owner-grant"}
	result = (ClaudeTasks{Home: home, Bindings: map[string]board.ClaudeListBinding{key: binding}}).Read(context.Background(), env)
	if len(result.Items) != 2 || !result.NativeScopes[key].Complete || result.Coverage.Scope != claudeTasksScope {
		t.Fatalf("custom binding or backend scope: %+v", result)
	}
	for _, item := range result.Items {
		if item.Namespace == key && (item.BindingRevision != "owner-grant" || item.HostAttribution != nil) {
			t.Fatal("custom native list borrowed a session attribution")
		}
	}
	checkClaudeAggregateBudget(t, env)
}

func TestClaudeBoundCoverageKeepsOnlyOpaqueListReferences(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const (
		broken          = "9e1b6c2a-ZQX-bound-broken"
		missing         = "9e1b6c2a-ZQX-bound-missing"
		unreadableList  = "9e1b6c2a-ZQX-bound-list-locked"
		unreadableTask  = "9e1b6c2a-ZQX-bound-task-locked"
		oversized       = "9e1b6c2a-ZQX-bound-oversized"
		budgetExhausted = "zz-budget-exhausted"
	)
	for _, list := range []string{broken, unreadableList, unreadableTask, oversized} {
		if err = os.MkdirAll(filepath.Join(home, "tasks", list), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(home, "tasks", broken, "1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	const injectedGap = "unbound native task list container:000000000000 in container:000000000000"
	privateFiles := []string{"51111111-2222-4333-8444-555555555555.json", "x; " + injectedGap + ".json", "y\x1b]0;owned\x07.json"}
	for _, name := range privateFiles {
		if err = os.WriteFile(filepath.Join(home, "tasks", broken, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lockedTask := filepath.Join(home, "tasks", unreadableTask, privateFiles[0])
	if err = os.WriteFile(lockedTask, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "tasks", oversized, "1.json"), make([]byte, (1<<20)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	bindings := map[string]board.ClaudeListBinding{}
	rawLists := []string{broken, missing, unreadableList, unreadableTask, oversized, budgetExhausted}
	bind := func(home, list string) {
		bindings[board.ClaudeListKey(home, list)] = board.ClaudeListBinding{Home: home, List: list, Revision: "owner-grant"}
	}
	for _, list := range []string{broken, missing, unreadableList, unreadableTask, oversized} {
		bind(home, list)
	}
	for i := 0; i < 16; i++ {
		list := fmt.Sprintf("budget-%02d", i)
		rawLists = append(rawLists, list)
		if err = os.MkdirAll(filepath.Join(home, "tasks", list), 0o700); err != nil {
			t.Fatal(err)
		}
		size := 1 << 20
		if i == 15 {
			size -= 2 + len(privateFiles)
		}
		if err = os.WriteFile(filepath.Join(home, "tasks", list, "1.json"), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		bind(home, list)
	}
	if err = os.MkdirAll(filepath.Join(home, "tasks", budgetExhausted), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "tasks", budgetExhausted, "1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	bind(home, budgetExhausted)
	for _, path := range []string{filepath.Join(home, "tasks", unreadableList), lockedTask} {
		if err = os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}
		path := path
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	runner := captureRunner{"claude --version": []byte("2.1.312 (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + home + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}
	result := (ClaudeTasks{Home: home, Bindings: bindings}).Read(context.Background(), board.Env{LabelKey: testLabelKey, Dir: home, Now: time.Now, Run: runner})
	public := result.Detail + "; " + result.Coverage.Detail
	for _, want := range []string{
		"native task schema unsupported " + board.ClaudeListGapRef(testLabelKey, home, broken),
		board.BoundClaudeListMissingGap + board.ClaudeListGapRef(testLabelKey, home, missing),
		"native list unreadable " + board.ClaudeListGapRef(testLabelKey, home, unreadableList),
		"native task unreadable " + board.ClaudeListGapRef(testLabelKey, home, unreadableTask),
		"native task unreadable " + board.ClaudeListGapRef(testLabelKey, home, oversized),
		"native task incomplete " + board.ClaudeListGapRef(testLabelKey, home, budgetExhausted),
	} {
		if !strings.Contains(public, want) {
			t.Errorf("coverage lacks %q: %q", want, public)
		}
	}
	privateValues := append([]string{home}, rawLists...)
	privateValues = append(privateValues, "51111111-2222-4333-8444-555555555555", injectedGap, "\x1b")
	for _, raw := range privateValues {
		if strings.Contains(public, raw) {
			t.Errorf("coverage exposes %q: %q", raw, public)
		}
	}
}

func TestClaudeReadErrorsOmitMachinePaths(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command, failure, want string
	}{
		{name: "worktrees", command: "git worktree list --porcelain -z", failure: "gitfile does not point to a valid repository: ", want: "project worktrees unknown"},
		{name: "host attribution", command: "amq session list --json", failure: "base root not found at ", want: "host attribution unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Join(home, "tasks"), 0o700); err != nil {
				t.Fatal(err)
			}
			runner := claudePermRunner(func(argv []string) ([]byte, error) {
				switch strings.Join(argv, " ") {
				case "claude --version":
					return []byte("2.1.312 (Claude Code)\n"), nil
				case "git worktree list --porcelain -z":
					if tc.command == "git worktree list --porcelain -z" {
						return nil, errors.New(tc.failure + home)
					}
					return []byte("worktree " + home + "\x00\x00"), nil
				case tc.command:
					return nil, errors.New(tc.failure + home)
				default:
					return nil, errors.New("unexpected command")
				}
			})
			result := (ClaudeTasks{Home: home}).Read(context.Background(), board.Env{LabelKey: testLabelKey, Dir: home, Now: time.Now, Run: runner})
			public := result.Detail + "; " + result.Coverage.Detail
			if !strings.Contains(public, tc.want) || strings.Contains(public, home) {
				t.Fatalf("read error exposes a machine path: %q", public)
			}
		})
	}
}

func TestClaudeHomeCoverageKeepsOnlyOpaqueReferences(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	absentHome := filepath.Join(home, "absent-home")
	lockedHome := filepath.Join(home, "locked-home")
	if err = os.MkdirAll(filepath.Join(lockedHome, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	unavailableParent := filepath.Join(home, "unavailable-parent")
	unavailableHome := filepath.Join(unavailableParent, "home")
	if err = os.MkdirAll(unavailableHome, 0o700); err != nil {
		t.Fatal(err)
	}
	bindings := map[string]board.ClaudeListBinding{}
	for _, item := range []struct{ home, list string }{{absentHome, "absent-list"}, {lockedHome, "locked-list"}, {unavailableHome, "unavailable-list"}} {
		bindings[board.ClaudeListKey(item.home, item.list)] = board.ClaudeListBinding{Home: item.home, List: item.list, Revision: "owner-grant"}
	}
	for _, path := range []string{filepath.Join(lockedHome, "tasks"), unavailableParent} {
		if err = os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}
		path := path
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	runner := captureRunner{"claude --version": []byte("2.1.312 (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + home + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}
	result := (ClaudeTasks{Home: home, Bindings: bindings}).Read(context.Background(), board.Env{LabelKey: testLabelKey, Dir: home, Now: time.Now, Run: runner})
	public := result.Detail + "; " + result.Coverage.Detail
	for _, want := range []string{
		"Claude home " + board.ClaudeHomeGapRef(testLabelKey, absentHome) + " is absent",
		"Claude task lists unreadable in " + board.ClaudeHomeGapRef(testLabelKey, lockedHome),
		"Claude home " + board.ClaudeHomeGapRef(testLabelKey, unavailableHome) + " unavailable",
	} {
		if !strings.Contains(public, want) {
			t.Errorf("coverage lacks %q: %q", want, public)
		}
	}
	for _, raw := range []string{home, absentHome, lockedHome, unavailableHome, "absent-list", "locked-list", "unavailable-list"} {
		if strings.Contains(public, raw) {
			t.Errorf("coverage exposes %q: %q", raw, public)
		}
	}
}

func TestClaudeUnboundListKeepsOnlyPrivateNativeIdentity(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const list = "7d8a830d-73af-48ed-9ff0-27ee71ea9826"
	if err = os.MkdirAll(filepath.Join(home, "tasks", list), 0o700); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"id":"1","subject":"A task","description":"Body","status":"in_progress","blocks":[],"blockedBy":[]}`)
	if err = os.WriteFile(filepath.Join(home, "tasks", list, "1.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	runner := captureRunner{"claude --version": []byte("2.1.312 (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + home + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}
	result := (ClaudeTasks{Home: home}).Read(context.Background(), board.Env{LabelKey: testLabelKey, Dir: home, Now: time.Now, Run: runner})
	if strings.Contains(result.Coverage.Detail, list) || !strings.Contains(result.Coverage.Detail, "container:") {
		t.Fatalf("unbound gap exposes the native list or lacks its ref: %q", result.Coverage.Detail)
	}
	scope, ok := result.NativeScopes[board.ClaudeListKey(home, list)]
	if !ok || scope.Complete {
		t.Fatalf("private scope does not retain the unbound list for resolution: %+v", result.NativeScopes)
	}
	if len(result.UnboundClaudeLists) != 1 || result.UnboundClaudeLists[0].Home != home || result.UnboundClaudeLists[0].List != list {
		t.Fatalf("fresh reader did not produce structured unbound evidence: %+v", result.UnboundClaudeLists)
	}
}

func TestClaudeSecondaryHomeKeepsUnboundBindingEvidence(t *testing.T) {
	primary, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secondary, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const bound, unbound = "bound-list", "secondary-unbound-list"
	for _, list := range []string{bound, unbound} {
		if err := os.MkdirAll(filepath.Join(secondary, "tasks", list), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	payload := []byte(`{"id":"1","subject":"A task","description":"Body","status":"in_progress","blocks":[],"blockedBy":[]}`)
	if err := os.WriteFile(filepath.Join(secondary, "tasks", unbound, "1.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	binding := board.ClaudeListBinding{Home: secondary, List: bound, Revision: "owner-grant"}
	bindings := map[string]board.ClaudeListBinding{board.ClaudeListKey(secondary, bound): binding}
	runner := captureRunner{"claude --version": []byte("2.1.312 (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + primary + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}
	result := (ClaudeTasks{Home: primary, Bindings: bindings}).Read(context.Background(), board.Env{LabelKey: testLabelKey, Dir: primary, Now: time.Now, Run: runner})
	if len(result.UnboundClaudeLists) != 1 || result.UnboundClaudeLists[0] != (board.ClaudeUnboundList{Home: secondary, List: unbound}) {
		t.Fatalf("secondary home lost its Bind evidence: %+v", result.UnboundClaudeLists)
	}
}

// amq-board showed claude-tasks degraded on the owner's Mac (2026-10-29):
// 106 native task lists under ~/.claude/tasks held no task file, and each
// was reported as an unbound list. An empty list hides no task.
func TestClaudeNativeTasksSkipAnEmptyUnboundList(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(home, "tasks", "session-00d9ec66"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := captureRunner{"claude --version": []byte("2.1.312 (Claude Code)\n"), "git worktree list --porcelain -z": []byte("worktree " + home + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}
	env := board.Env{LabelKey: testLabelKey, Dir: home, Now: time.Now, Run: runner}
	result := (ClaudeTasks{Home: home}).Read(context.Background(), env)
	if strings.Contains(result.Coverage.Detail, "unbound native task list") {
		t.Fatalf("coverage = %q; an empty list is not a gap", result.Coverage.Detail)
	}
	// The board still showed "claude-tasks degraded" with an empty reason
	// (2026-11-09): the storageV5 scope note degraded every read and was
	// written where no degraded line reads. Empty lists are no tasks.
	if result.Status != board.StatusOK || result.Coverage.Partial() {
		t.Fatalf("empty lists: status %s, coverage %+v; want ok and complete", result.Status, result.Coverage)
	}
}

// A worktree directory deleted without `git worktree remove` stays listed as
// prunable; it must not fail the project scope (audit 2026-11-10).
func TestProjectWorktreesSkipRemovedWorktree(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(project, "removed")
	listing := "worktree " + project + "\x00\x00worktree " + gone + "\x00prunable gitdir file points to non-existent location\x00\x00"
	env := board.Env{LabelKey: testLabelKey, Dir: project, Run: captureRunner{"git worktree list --porcelain -z": []byte(listing)}}
	got, err := projectWorktrees(context.Background(), env)
	if err != nil || len(got) != 1 || !got[project] {
		t.Fatalf("worktrees = %v, %v; want only %s", got, err, project)
	}
}

// Outside Git, git's filesystem-boundary message scopes the board to the
// project directory as the plain not-a-repository message does (audit 2026-11-10).
func TestProjectWorktreesOutsideGitAtFilesystemBoundary(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lastLine := "git: Stopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set)."
	env := board.Env{LabelKey: testLabelKey, Dir: project, Run: claudePermRunner(func([]string) ([]byte, error) {
		return nil, errors.New(lastLine)
	})}
	got, err := projectWorktrees(context.Background(), env)
	if err != nil || len(got) != 1 || !got[project] {
		t.Fatalf("worktrees = %v, %v; want only %s", got, err, project)
	}
}

// Native review observed the per-file cap still allowed 10 GiB per home.
// Two real private file scopes must share one aggregate acquisition budget.
func checkClaudeAggregateBudget(t *testing.T, env board.Env) {
	t.Helper()
	var homes []string
	bindings := map[string]board.ClaudeListBinding{}
	for h := 0; h < 2; h++ {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		homes = append(homes, home)
		list := "budget-list"
		dir := filepath.Join(home, "tasks", list)
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		key := board.ClaudeListKey(home, list)
		bindings[key] = board.ClaudeListBinding{Home: home, List: list, Revision: fmt.Sprintf("grant-%d", h)}
		for i := 1; i <= 9; i++ {
			payload, _ := json.Marshal(map[string]any{"id": fmt.Sprint(i), "subject": "Native outcome", "description": strings.Repeat("x", (1<<20)-1024), "status": "pending", "blocks": []string{}, "blockedBy": []string{}})
			if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i)), payload, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	result := (ClaudeTasks{Home: homes[0], Bindings: bindings}).Read(context.Background(), env)
	if len(result.Items) >= 18 || !result.Coverage.Partial() || !strings.Contains(result.Coverage.Detail, "aggregate native acquisition byte budget reached") {
		t.Fatal("native homes did not share aggregate byte budget")
	}
	if !result.NativeScopes[board.ClaudeListKey(homes[0], "budget-list")].Complete || result.NativeScopes[board.ClaudeListKey(homes[1], "budget-list")].Complete {
		t.Fatal("acquisition bound did not preserve per-scope completeness")
	}
}

type claudePermRunner func([]string) ([]byte, error)

func (r claudePermRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return r(argv)
}

func (r claudePermRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return r(argv)
}

func TestClaudeUnreadableTaskDirectoryHasPublicReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions")
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(home, "tasks"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(home, "tasks"), 0o700) })
	project := t.TempDir()
	env := board.Env{LabelKey: testLabelKey, Dir: project, Now: time.Now, Run: captureRunner{"git worktree list --porcelain -z": []byte("worktree " + project + "\x00\x00")}}
	result := (ClaudeTasks{Home: home}).Read(context.Background(), env)
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	want := "Claude task lists unreadable in " + board.ClaudeHomeGapRef(testLabelKey, real)
	if result.Detail != want || !result.ReadFailed || strings.Contains(result.Detail, home) {
		t.Fatalf("unreadable task directory exposed its path or lost its fixed reason: %+v", result)
	}
}

// A machine with no Claude home at all is a source that is not present, not
// a failed read: check must not report `source_failed` for it. A permission
// error on an existing home stays a failed read.
func TestClaudeAbsentHomeIsUnavailableNotFailed(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := board.Env{LabelKey: testLabelKey, Dir: project, Now: time.Now, Run: captureRunner{"git worktree list --porcelain -z": []byte("worktree " + project + "\x00\x00"), "amq session list --json": []byte(`{"sessions":[]}`)}}
	result := (ClaudeTasks{Home: filepath.Join(project, "no-such-claude-home")}).Read(context.Background(), env)
	if result.Status != board.StatusUnavailable || result.ReadFailed || !result.HomeAbsent {
		t.Fatalf("absent home: status=%s readFailed=%v homeAbsent=%v detail=%q", result.Status, result.ReadFailed, result.HomeAbsent, result.Detail)
	}
	locked, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	result = (ClaudeTasks{Home: locked}).Read(context.Background(), env)
	if result.Status == board.StatusUnavailable || !result.ReadFailed || result.HomeAbsent || strings.Contains(result.Detail, locked) {
		t.Fatalf("unreadable home: status=%s readFailed=%v homeAbsent=%v detail=%q", result.Status, result.ReadFailed, result.HomeAbsent, result.Detail)
	}
}

var testLabelKey = []byte("0123456789abcdef0123456789abcdef")
