package board

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestFloorListsOnlyMergedCleanWorktrees(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	origin := filepath.Join(tmp, "origin.git")
	repo := filepath.Join(tmp, "repo")
	wtMergedClean := filepath.Join(tmp, "wt-merged-clean")
	wtMergedDirty := filepath.Join(tmp, "wt-merged-dirty")
	wtUnmerged := filepath.Join(tmp, "wt-unmerged")

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
		}
	}

	runGit(tmp, "init", "--bare", "-b", "main", origin)
	runGit(tmp, "clone", origin, repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "initial")
	runGit(repo, "push", "-u", "origin", "main")
	runGit(repo, "remote", "set-head", "origin", "main")

	runGit(repo, "worktree", "add", "--detach", wtMergedClean, "origin/main")
	runGit(repo, "worktree", "add", "--detach", wtMergedDirty, "origin/main")
	if err := os.WriteFile(filepath.Join(wtMergedDirty, "untracked.txt"), []byte("wip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "worktree", "add", "-b", "feature/unmerged", wtUnmerged, "origin/main")
	if err := os.WriteFile(filepath.Join(wtUnmerged, "change.txt"), []byte("ahead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(wtUnmerged, "add", "change.txt")
	runGit(wtUnmerged, "commit", "-m", "unmerged work")

	audit, err := workspace.AuditWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("AuditWorktrees: %v", err)
	}
	byPath := map[string]workspace.WorktreeAuditEntry{}
	for _, entry := range audit.Worktrees {
		byPath[entry.Path] = entry
	}
	if got := byPath[wtMergedClean]; !got.Merged || got.Dirty || !got.Removable() {
		t.Fatalf("merged clean worktree = %+v, want merged+clean+removable", got)
	}
	if got := byPath[wtMergedDirty]; !got.Merged || !got.Dirty || got.Removable() {
		t.Fatalf("merged dirty worktree = %+v, want merged+dirty+not-removable", got)
	}
	if got := byPath[wtUnmerged]; got.Merged || got.Dirty || got.Removable() {
		t.Fatalf("unmerged worktree = %+v, want unmerged+clean+not-removable", got)
	}
	if got := byPath[repo]; !got.Primary || got.Removable() {
		t.Fatalf("primary repo = %+v, want primary+not-removable", got)
	}

	baseRoot := filepath.Join(tmp, "amq-root")
	journalDir := filepath.Join(baseRoot, "meta", "launch")
	if err := os.MkdirAll(journalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	journalData, err := json.Marshal(map[string]any{
		"plan": map[string]any{
			"agents": []map[string]any{
				{"handle": "agy", "cwd": wtMergedClean, "worktree": map[string]any{"path": wtMergedClean, "action": "create"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(journalDir, "journal.json")
	if err := os.WriteFile(journalPath, journalData, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	state := Snapshot{BaseRoot: baseRoot}
	model := Model{
		Dir:         repo,
		GeneratedAt: now,
		Stations:    []Station{},
		Dormant:     []DormantMailboxes{},
	}
	spec, err := SelectView(ctx, "floor", state, &model, false)
	if err != nil {
		t.Fatalf("SelectView(floor): %v", err)
	}
	relativeTarget, err := filepath.Rel(repo, wtMergedClean)
	if err != nil {
		t.Fatal(err)
	}
	wantCmd := Quote([]string{"git", "worktree", "remove", "--", "./" + relativeTarget})
	if len(model.RemovableWorktrees) != 1 {
		t.Fatalf("RemovableWorktrees = %+v, want 1 entry", model.RemovableWorktrees)
	}
	got := model.RemovableWorktrees[0]
	if got.Path != wtMergedClean || got.Seat != "agy" || got.SeatSource != "launch_journal" || got.RemoveCommand != wantCmd {
		t.Fatalf("removable worktree = %+v, want path=%s seat=agy cmd=%s", got, wtMergedClean, wantCmd)
	}

	var textBuf bytes.Buffer
	if err := spec.WriteText(&textBuf, model); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	text := textBuf.String()
	wantLine := "    " + got.Label + " · added by agy · " + wantCmd
	if !strings.Contains(text, wantLine) {
		t.Fatalf("floor text missing expected line %q:\n%s", wantLine, text)
	}
	if strings.Contains(text, wtMergedDirty) || strings.Contains(text, wtUnmerged) {
		t.Fatalf("floor text listed non-removable worktree:\n%s", text)
	}

	fields := spec.JSONFields(model)
	listed, ok := fields["removable_worktrees"].([]RemovableWorktree)
	if !ok || len(listed) != 1 || listed[0].Path != wtMergedClean {
		t.Fatalf("floor JSON removable_worktrees = %#v", fields["removable_worktrees"])
	}

	var htmlBuf bytes.Buffer
	if err := WriteHTML(&htmlBuf, model, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	html := htmlBuf.String()
	if !strings.Contains(html, got.Label) || !strings.Contains(html, "added by agy") || !strings.Contains(html, wantCmd) {
		t.Fatalf("floor HTML missing removable worktree details")
	}
	if strings.Contains(html, wtMergedDirty) || strings.Contains(html, wtUnmerged) {
		t.Fatalf("floor HTML listed non-removable worktree")
	}

	// Review finding (PR #2070): a launch reuse entry (not creation) leaves seat unknown.
	reuseData, err := json.Marshal(map[string]any{
		"plan": map[string]any{
			"agents": []map[string]any{
				{"handle": "agy", "cwd": wtMergedClean, "worktree": map[string]any{"path": wtMergedClean, "action": "reuse"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, reuseData, 0o600); err != nil {
		t.Fatal(err)
	}
	reuseModel := Model{Dir: repo, GeneratedAt: now, Stations: []Station{}, Dormant: []DormantMailboxes{}}
	if _, err := SelectView(ctx, "floor", state, &reuseModel, false); err != nil {
		t.Fatalf("SelectView(floor, reuse): %v", err)
	}
	if len(reuseModel.RemovableWorktrees) != 1 || reuseModel.RemovableWorktrees[0].Seat != "" {
		t.Fatalf("reuse attribution = %+v, want unknown seat", reuseModel.RemovableWorktrees)
	}

	// Review finding (PR #2070 round 2): a path mention in a dispatch brief
	// (including a prohibition) does not prove who created the worktree.
	if err := os.Remove(journalPath); err != nil {
		t.Fatal(err)
	}
	mentionOnlyState := Snapshot{
		BaseRoot: baseRoot,
		Messages: map[string]Message{
			"open": {
				Key:     "open",
				Thread:  "work/dmay",
				Kind:    "todo",
				From:    "claude",
				To:      []string{"codex"},
				Body:    "Another seat created this worktree. Do not touch " + wtMergedClean,
				Created: "2026-12-09T17:50:00Z",
			},
		},
	}
	mentionOnlyModel := Model{Dir: repo, GeneratedAt: now, Stations: []Station{}, Dormant: []DormantMailboxes{}}
	if _, err := SelectView(ctx, "floor", mentionOnlyState, &mentionOnlyModel, false); err != nil {
		t.Fatalf("SelectView(floor, mention only): %v", err)
	}
	if len(mentionOnlyModel.RemovableWorktrees) != 1 || mentionOnlyModel.RemovableWorktrees[0].Seat != "" {
		t.Fatalf("mention-only dispatch attribution = %+v, want unknown seat", mentionOnlyModel.RemovableWorktrees)
	}

	// Affirmative creation evidence from the creating seat on the dispatch thread
	// attributes the worktree, and a later reassignment does not relabel it.
	dispatchState := Snapshot{
		BaseRoot: baseRoot,
		Messages: map[string]Message{
			"open": {
				Key:     "open",
				Thread:  "work/dmay",
				Kind:    "todo",
				From:    "claude",
				To:      []string{"codex"},
				Body:    "Build dmay",
				Created: "2026-12-09T17:50:00Z",
			},
			"created": {
				Key:     "created",
				Thread:  "work/dmay",
				Kind:    "status",
				From:    "codex",
				To:      []string{"claude"},
				Context: map[string]any{"worktree_created": wtMergedClean},
				Body:    "worktree=" + wtMergedClean + "\n",
				Created: "2026-12-09T17:52:00Z",
			},
			"move": {
				Key:     "move",
				Thread:  "work/dmay",
				Kind:    "todo",
				From:    "claude",
				To:      []string{"beta"},
				Body:    "Continue in " + filepath.Join(tmp, "wt-other"),
				Created: "2026-12-09T17:55:00Z",
			},
		},
	}
	dispatchModel := Model{Dir: repo, GeneratedAt: now, Stations: []Station{}, Dormant: []DormantMailboxes{}}
	if _, err := SelectView(ctx, "floor", dispatchState, &dispatchModel, false); err != nil {
		t.Fatalf("SelectView(floor, dispatch): %v", err)
	}
	if len(dispatchModel.RemovableWorktrees) != 1 || dispatchModel.RemovableWorktrees[0].Seat != "codex" || dispatchModel.RemovableWorktrees[0].SeatSource != "dispatch_thread" {
		t.Fatalf("dispatch attribution = %+v, want seat=codex from dispatch_thread", dispatchModel.RemovableWorktrees)
	}

	// Review finding (PR #2070): missing refs/remotes/origin/HEAD must not guess
	// origin/main or origin/master.
	runGit(repo, "remote", "set-head", "origin", "-d")
	noDefaultModel := Model{Dir: repo, GeneratedAt: now, Stations: []Station{}, Dormant: []DormantMailboxes{}}
	if _, err := SelectView(ctx, "floor", dispatchState, &noDefaultModel, false); err != nil {
		t.Fatalf("SelectView(floor, no origin/HEAD): %v", err)
	}
	if len(noDefaultModel.RemovableWorktrees) != 0 {
		t.Fatalf("missing origin/HEAD listed worktrees = %+v, want none", noDefaultModel.RemovableWorktrees)
	}
	runGit(repo, "remote", "set-head", "origin", "main")

	// Review finding (PR #2070): a dirty initialized submodule marks the worktree dirty.
	subOrigin := filepath.Join(tmp, "sub.git")
	subWork := filepath.Join(tmp, "sub-work")
	runGit(tmp, "init", "--bare", "-b", "main", subOrigin)
	runGit(tmp, "clone", subOrigin, subWork)
	if err := os.WriteFile(filepath.Join(subWork, "file.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(subWork, "add", "file.txt")
	runGit(subWork, "commit", "-m", "sub init")
	runGit(subWork, "push", "-u", "origin", "main")
	runGit(repo, "-c", "protocol.file.allow=always", "submodule", "add", subOrigin, "deps/sub")
	runGit(repo, "commit", "-m", "add submodule")
	runGit(repo, "push", "origin", "main")

	wtDirtySub := filepath.Join(tmp, "wt-dirty-sub")
	runGit(repo, "worktree", "add", "--detach", wtDirtySub, "origin/main")
	runGit(wtDirtySub, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	if err := os.WriteFile(filepath.Join(wtDirtySub, "deps", "sub", "file.txt"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subAudit, err := workspace.AuditWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("AuditWorktrees(submodule): %v", err)
	}
	foundDirtySub := false
	for _, entry := range subAudit.Worktrees {
		if entry.Path == wtDirtySub {
			foundDirtySub = true
			if !entry.Merged || !entry.Dirty || entry.Removable() {
				t.Fatalf("dirty submodule worktree = %+v, want merged+dirty+not-removable", entry)
			}
		}
	}
	if !foundDirtySub {
		t.Fatalf("audit omitted submodule worktree %s", wtDirtySub)
	}

	// Read-only guarantee: every worktree remains untouched on disk.
	for _, dir := range []string{wtMergedClean, wtMergedDirty, wtUnmerged, wtDirtySub} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("audit removed or damaged worktree %s: %v", dir, err)
		}
	}

	// Two removable worktrees can have the same folder name. Their public
	// labels must remain distinct after the raw paths are reduced to labels.
	otherParent := filepath.Join(tmp, "other-parent")
	if err := os.MkdirAll(otherParent, 0o700); err != nil {
		t.Fatal(err)
	}
	sameName := filepath.Join(otherParent, filepath.Base(wtMergedClean))
	runGit(repo, "worktree", "add", "--detach", sameName, "origin/main")
	sameModel := Model{Dir: repo, GeneratedAt: now}
	_, err = SelectView(ctx, "floor", state, &sameModel, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sameModel.RemovableWorktrees) != 2 {
		t.Fatalf("same-named worktrees = %+v", sameModel.RemovableWorktrees)
	}
	publicByPath := make(map[string]RemovableWorktree, 2)
	for _, worktree := range sameModel.RemovableWorktrees {
		publicByPath[worktree.Path] = worktree
	}
	first, second := publicByPath[wtMergedClean], publicByPath[sameName]
	if first.Label != got.Label || second.Label != "other-parent/"+filepath.Base(sameName) || first.Label == second.Label {
		t.Fatalf("same-named labels = %q and %q", first.Label, second.Label)
	}
	secondTarget, err := filepath.Rel(repo, sameName)
	if err != nil {
		t.Fatal(err)
	}
	secondCommand := Quote([]string{"git", "worktree", "remove", "--", "./" + secondTarget})
	if first.RemoveCommand != wantCmd || second.RemoveCommand != secondCommand {
		t.Fatalf("same-named remove commands = %q and %q", first.RemoveCommand, second.RemoveCommand)
	}
	if strings.Contains(first.RemoveCommand, repo) || strings.Contains(second.RemoveCommand, repo) {
		t.Fatalf("remove command exposed the project path: %q and %q", first.RemoveCommand, second.RemoveCommand)
	}
	var sameHTML bytes.Buffer
	if err := WriteHTML(&sameHTML, sameModel, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sameHTML.String(), first.Label) || !strings.Contains(sameHTML.String(), second.Label) {
		t.Fatalf("same-named labels missing from floor HTML:\n%s", sameHTML.String())
	}
	remove := exec.Command("/bin/sh", "-c", second.RemoveCommand)
	remove.Dir = repo
	if out, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("printed remove command: %v\n%s", err, out)
	}
	if _, err := os.Stat(sameName); !os.IsNotExist(err) {
		t.Fatalf("printed command did not remove its named worktree: %v", err)
	}
	if info, err := os.Stat(wtMergedClean); err != nil || !info.IsDir() {
		t.Fatalf("printed command removed the wrong worktree: %v", err)
	}

	// Review of t-leak-argv-root: git -C changes the base for a relative
	// worktree path, and git also accepts a bare path by its suffix. Run from
	// the project subfolder with ./ so only the row's exact worktree matches.
	project := filepath.Join(repo, "app")
	wrong := filepath.Join(repo, "wts", "one")
	right := filepath.Join(project, "wts", "one")
	if err := os.MkdirAll(filepath.Dir(right), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(wrong), 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "worktree", "add", "--detach", wrong, "origin/main")
	runGit(repo, "worktree", "add", "--detach", right, "origin/main")
	subfolderModel := Model{Dir: project, GeneratedAt: now}
	if _, err := SelectView(ctx, "floor", state, &subfolderModel, false); err != nil {
		t.Fatal(err)
	}
	var rightCommand string
	for _, worktree := range subfolderModel.RemovableWorktrees {
		if worktree.Path == right {
			rightCommand = worktree.RemoveCommand
		}
	}
	if rightCommand != "git worktree remove -- ./wts/one" {
		t.Fatalf("subfolder remove command = %q", rightCommand)
	}
	remove = exec.Command("/bin/sh", "-c", rightCommand)
	remove.Dir = project
	if out, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("subfolder remove command: %v\n%s", err, out)
	}
	if _, err := os.Stat(right); !os.IsNotExist(err) {
		t.Fatalf("subfolder command did not remove its exact worktree: %v", err)
	}
	if info, err := os.Stat(wrong); err != nil || !info.IsDir() {
		t.Fatalf("subfolder command removed the suffix-matching worktree: %v", err)
	}
}

func TestRemovableWorktreeLabelsDisambiguateSameParentNames(t *testing.T) {
	worktrees := []RemovableWorktree{{Path: "/one/parent/wt"}, {Path: "/two/parent/wt"}}
	labelRemovableWorktrees(worktrees)
	if worktrees[0].Label == worktrees[1].Label || !strings.Contains(worktrees[0].Label, "parent/wt · ") || !strings.Contains(worktrees[1].Label, "parent/wt · ") {
		t.Fatalf("colliding labels = %q and %q", worktrees[0].Label, worktrees[1].Label)
	}
}
