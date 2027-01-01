package board

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func TestRemoveWorktreeCommandPreservesExactPaths(t *testing.T) {
	for _, tc := range []struct {
		name         string
		projectSpace string
		segments     []string
	}{
		{name: "leading space in segment", segments: []string{" wt"}},
		{name: "trailing space in segment", segments: []string{"wt "}},
		{name: "space-only segment", segments: []string{"nested", " "}},
		{name: "non-breaking space", segments: []string{"wt\u00a0"}},
		{name: "trailing space in project", projectSpace: "project ", segments: []string{"wt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projectName := "project"
			if tc.projectSpace != "" {
				projectName = tc.projectSpace
			}
			project := filepath.Join(t.TempDir(), projectName)
			path := project
			for _, segment := range tc.segments {
				path = filepath.Join(path, segment)
			}
			for _, folder := range []string{project, path, filepath.Join(project, "wt")} {
				if err := os.MkdirAll(folder, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			command, ok := removeWorktreeCommand(project, path)
			want := Quote([]string{"git", "worktree", "remove", "--", "./" + filepath.ToSlash(filepath.Join(tc.segments...))})
			if !ok || command != want {
				t.Fatalf("command = %q, %v; want exact target %q", command, ok, want)
			}
		})
	}
}

func TestRemoveWorktreeCommandRefusesTrimmedOrControlPaths(t *testing.T) {
	project := t.TempDir()
	if got := canonicalWorktreePath(" " + project); got != "" {
		t.Fatalf("space-prefixed path was trimmed to %q", got)
	}
	for _, path := range []string{" " + project, filepath.Join(project, "bad\tpath")} {
		if command, ok := removeWorktreeCommand(project, path); ok || command != "" {
			t.Fatalf("unsafe path %q acquired command %q", path, command)
		}
	}
	if command, ok := removeWorktreeCommand(" "+project, filepath.Join(project, "wt")); ok || command != "" {
		t.Fatalf("space-prefixed project acquired command %q", command)
	}
}

func TestRemoveWorktreeCommandUsesHomeAndHidesNativeIDs(t *testing.T) {
	home := filepath.Join(t.TempDir(), "alice")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "own-wt"), 0o700); err != nil {
		t.Fatal(err)
	}
	command, ok := removeWorktreeCommand(t.TempDir(), filepath.Join(home, "own-wt"))
	if !ok || command != `git worktree remove -- "$HOME"/own-wt` || strings.Contains(command, "alice") {
		t.Fatalf("home worktree command = %q, %v", command, ok)
	}
	inside := filepath.Join(home, "proj", ".worktrees", "kit")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	command, ok = removeWorktreeCommand(filepath.Join(home, "proj"), inside)
	if !ok || command != "git worktree remove -- ./.worktrees/kit" {
		t.Fatalf("project-relative worktree command = %q, %v", command, ok)
	}
	nativeID := "aaaaaaaa-0000-4000-8000-000000000001"
	native := filepath.Join(home, ".claude", "worktrees", nativeID)
	if command, ok := removeWorktreeCommand(t.TempDir(), native); ok || command != "" {
		t.Fatalf("native-ID worktree acquired an executable public command %q", command)
	}
	ancestor := filepath.Join(home, ".claude", "sessions", nativeID, "worktree")
	if command, ok := removeWorktreeCommand(t.TempDir(), ancestor); ok || command != "" {
		t.Fatalf("native-ID ancestor acquired an executable public command %q", command)
	}
	for _, path := range []string{
		filepath.Join(home, "worktrees", "bad\npath"),
		filepath.Join(home, "proj", ".worktrees", "bad\npath"),
		filepath.Join(home, "worktrees", "bad\n"),
		filepath.Join(home, "worktrees", "bad\u0085"),
	} {
		if command, ok := removeWorktreeCommand(filepath.Join(home, "proj"), path); ok || command != "" || strings.ContainsAny(command, "\r\n") {
			t.Fatalf("control path acquired an executable public command %q", command)
		}
	}
	if command, ok := removeWorktreeCommand(t.TempDir(), filepath.Join(home, "worktrees", "prefix\\"+nativeID)); ok || command != "" {
		t.Fatalf("backslash-native worktree acquired an executable public command %q", command)
	}
	outside := filepath.Join(t.TempDir(), "ev\x1bil")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "linked-worktree")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if command, ok := removeWorktreeCommand(t.TempDir(), link); ok || command != "" || hasControl(command) {
		t.Fatalf("symlink control path acquired an executable public command %q", command)
	}
}

func TestRemoveWorktreeCommandKeepsDisplayOnlyCharacters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell command")
	}
	tmp := t.TempDir()
	origin := filepath.Join(tmp, "origin.git")
	project := filepath.Join(tmp, "project\u202e")
	worktree := filepath.Join(project, "wt")
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit(tmp, "init", "--bare", "-b", "main", origin)
	runGit(tmp, "clone", origin, project)
	runGit(project, "commit", "--allow-empty", "-m", "base")
	runGit(project, "worktree", "add", "--detach", worktree, "HEAD")
	if clean(project) == project || hasControl(project) {
		t.Fatalf("probe root does not separate display cleanup from exact validation: %q", project)
	}
	command, ok := removeWorktreeCommand(project, worktree)
	if !ok || command == "" {
		t.Fatal("display-only project root lost its removal command")
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = project
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("removal command %q failed: %v: %s", command, err, out)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Fatalf("removal command left the worktree in place: %v", err)
	}
}

func TestFloorListsOnlyMergedCleanWorktrees(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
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
	state := Snapshot{labelKey: testLabelKey, BaseRoot: baseRoot}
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

	model.Project = "configured-project"
	var textBuf bytes.Buffer
	if err := spec.WriteText(&textBuf, model); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	text := textBuf.String()
	wantPath := filepath.Base(wtMergedClean)
	wantLabel := got.Label
	wantLine := "    " + wantLabel + " · added by agy · " + wantCmd
	if !strings.Contains(text, wantLine) {
		t.Fatalf("floor text missing expected line %q:\n%s", wantLine, text)
	}
	if strings.Contains(text, wtMergedDirty) || strings.Contains(text, wtUnmerged) {
		t.Fatalf("floor text listed non-removable worktree:\n%s", text)
	}

	fields := spec.JSONFields(model)
	listed, ok := fields["removable_worktrees"].([]RemovableWorktree)
	if !ok || len(listed) != 1 || listed[0].Path != wantPath {
		t.Fatalf("floor JSON removable_worktrees = %#v", fields["removable_worktrees"])
	}

	var htmlBuf bytes.Buffer
	if err := WriteHTML(&htmlBuf, model, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	html := htmlBuf.String()
	// Health names the worktree once, by its own folder: no path (owner rule: no code on the page).
	health := viewHTML(t, html, `<section class="view view-status"`)
	if !strings.Contains(health, `<span class="worktree-name">`+wantPath+`</span>`) || strings.Count(html, `class="worktree-name"`) != 1 || strings.Contains(html, `>`+wantLabel+`<`) || !strings.Contains(health, "added by agy") || !strings.Contains(health, "This worktree is merged and clean, so ask agy to remove it.") || strings.Contains(html, wantCmd) {
		t.Fatalf("floor HTML missing removable worktree details")
	}
	if strings.Contains(html, wtMergedDirty) || strings.Contains(html, wtUnmerged) {
		t.Fatalf("floor HTML listed non-removable worktree")
	}
	if strings.Contains(html, "worktree-cmd") || strings.Contains(html, "Copy command") || strings.Contains(html, "Copy list command") {
		t.Fatalf("floor HTML offers a worktree command to copy")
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
	sameModel := Model{labelKey: testLabelKey, Dir: repo, GeneratedAt: now}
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
	// The page names each by its folder and, as both share it, its parent folder in words.
	base := filepath.Base(wtMergedClean)
	for _, label := range []string{first.Label, second.Label} {
		want := `<span class="worktree-name">` + base + " in " + path.Base(path.Dir(label)) + `</span>`
		if !strings.Contains(sameHTML.String(), want) {
			t.Fatalf("same-named worktree %q lacks %q in the floor HTML:\n%s", label, want, sameHTML.String())
		}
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

	nativeID := "aaaaaaaa-0000-4000-8000-000000000001"
	nativePath := filepath.Join(tmp, "worktrees", nativeID)
	runGit(repo, "worktree", "add", "--detach", nativePath, "origin/main")
	ancestorID := "aaaaaaaa-0000-4000-8000-000000000002"
	ancestorPath := filepath.Join(tmp, "sessions", ancestorID, "worktree")
	runGit(repo, "worktree", "add", "--detach", ancestorPath, "origin/main")
	nativeModel := Model{Dir: repo, GeneratedAt: now, Stations: []Station{}}
	nativeView, err := SelectView(ctx, "floor", state, &nativeModel, false)
	if err != nil {
		t.Fatal(err)
	}
	var nativeRow, ancestorRow *RemovableWorktree
	for i := range nativeModel.RemovableWorktrees {
		switch nativeModel.RemovableWorktrees[i].Path {
		case nativePath:
			nativeRow = &nativeModel.RemovableWorktrees[i]
		case ancestorPath:
			ancestorRow = &nativeModel.RemovableWorktrees[i]
		}
	}
	if nativeRow == nil || nativeRow.RemoveReason != privateWorktreeIDReason || nativeRow.RemoveCommand != "" || ancestorRow == nil || ancestorRow.RemoveReason != privateWorktreeIDReason || ancestorRow.RemoveCommand != "" {
		t.Fatalf("native-ID worktree rows = %+v", nativeModel.RemovableWorktrees)
	}
	var nativeHTML, nativeText bytes.Buffer
	if err := WriteHTML(&nativeHTML, nativeModel, ""); err != nil {
		t.Fatal(err)
	}
	if err := nativeView.WriteText(&nativeText, nativeModel); err != nil {
		t.Fatal(err)
	}
	nativeJSON, err := json.Marshal(nativeModel)
	if err != nil {
		t.Fatal(err)
	}
	nativeLabel := "worktrees/" + opaqueContainerRef("cwd", nativeID).String()
	for _, output := range []string{nativeText.String(), string(nativeJSON)} {
		if !strings.Contains(output, nativeLabel) || !strings.Contains(output, privateWorktreeIDReason) || strings.Contains(output, nativeID) || strings.Contains(output, ancestorID) {
			t.Fatalf("native-ID worktree output lost its row or reason: %s", output)
		}
	}
	// The page shows no private id, path or command text: it names the row and
	// the coordinator who identifies its owner.
	if page := nativeHTML.String(); strings.Contains(page, nativeLabel) || strings.Contains(page, privateWorktreeIDReason) || strings.Contains(page, nativeID) || strings.Contains(page, ancestorID) ||
		!strings.Contains(page, `<span class="worktree-name">Folder with a private name</span>`) || !strings.Contains(page, "The board cannot identify this worktree safely, so ask the coordinator to identify it and its owner for removal.") || strings.Contains(page, "git worktree") {
		t.Fatalf("native-ID worktree page row shows private or code text, or lost its words: %s", page)
	}
	if strings.Contains(nativeHTML.String(), `data-command=""`) || strings.Contains(nativeHTML.String(), `aria-label="Copy remove command for `+nativeLabel+`"`) {
		t.Fatalf("native-ID worktree has empty command controls: %s", nativeHTML.String())
	}

	// git -C changes the base for a relative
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

	plainSpace := filepath.Join(project, "wts", "space")
	trailingSpace := plainSpace + " "
	controlPath := filepath.Join(project, "wts", "bad\tpath")
	runGit(repo, "worktree", "add", "--detach", plainSpace, "origin/main")
	runGit(repo, "worktree", "add", "--detach", trailingSpace, "origin/main")
	runGit(repo, "worktree", "add", "--detach", controlPath, "origin/main")
	spaceModel := Model{Dir: project, GeneratedAt: now}
	if _, err := SelectView(ctx, "floor", state, &spaceModel, false); err != nil {
		t.Fatal(err)
	}
	var spaceCommand string
	for _, worktree := range spaceModel.RemovableWorktrees {
		if worktree.Path == trailingSpace {
			spaceCommand = worktree.RemoveCommand
		}
	}
	if want := "git worktree remove -- './wts/space '"; spaceCommand != want {
		t.Fatalf("trailing-space remove command = %q, want %q", spaceCommand, want)
	}
	var controlRow *RemovableWorktree
	for i := range spaceModel.RemovableWorktrees {
		if spaceModel.RemovableWorktrees[i].Path == controlPath {
			controlRow = &spaceModel.RemovableWorktrees[i]
		}
	}
	if controlRow == nil || controlRow.RemoveCommand != "" || controlRow.RemoveReason != unsafeWorktreePathReason {
		t.Fatalf("control-path row = %+v, want visible fixed refusal", controlRow)
	}
	unsafeModel := Model{Dir: plainSpace, GeneratedAt: now}
	if _, err := SelectView(ctx, "floor", state, &unsafeModel, false); err != nil {
		t.Fatal(err)
	}
	var unsafeRow *RemovableWorktree
	for i := range unsafeModel.RemovableWorktrees {
		if unsafeModel.RemovableWorktrees[i].Path == plainSpace {
			unsafeRow = &unsafeModel.RemovableWorktrees[i]
		}
	}
	if unsafeRow == nil || unsafeRow.RemoveCommand != "" || unsafeRow.RemoveReason != unsafeWorktreePathReason {
		t.Fatalf("no-command row = %+v, want visible fixed refusal", unsafeRow)
	}
	remove = exec.Command("/bin/sh", "-c", spaceCommand)
	remove.Dir = project
	if out, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("trailing-space remove command: %v\n%s", err, out)
	}
	if _, err := os.Stat(trailingSpace); !os.IsNotExist(err) {
		t.Fatalf("trailing-space worktree was not removed: %v", err)
	}
	if info, err := os.Stat(plainSpace); err != nil || !info.IsDir() {
		t.Fatalf("command removed the sibling without the space: %v", err)
	}
}

func TestRemovableWorktreeLabelsDisambiguateSameParentNames(t *testing.T) {
	for _, worktrees := range [][]RemovableWorktree{
		{{Path: "/one/parent/wt"}, {Path: "/two/parent/wt"}},
		{{Path: "/one/parent/wt"}, {Path: "/two/parent/wt "}},
	} {
		labelRemovableWorktrees(worktrees, testLabelKey)
		if worktrees[0].Label == worktrees[1].Label || !strings.Contains(worktrees[0].Label, " · ") || !strings.Contains(worktrees[1].Label, " · ") {
			t.Fatalf("colliding labels = %q and %q", worktrees[0].Label, worktrees[1].Label)
		}
	}
}

// Regression test for PR #2188: AttachRemovableWorktrees skips
// dispatch-thread evidence reads for candidates already resolved by launch
// journals, and worktreeSeatsFromDispatch matches multiple candidates in one
// pass while leaving conflicting multi-seat claims unknown.
func TestAttachRemovableWorktreesSkipsResolvedDispatchEvidenceAndMatchesCandidates(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	origin := filepath.Join(tmp, "origin.git")
	repo := filepath.Join(tmp, "repo")
	wtA := filepath.Join(tmp, "wt-a")
	wtB := filepath.Join(tmp, "wt-b ")
	wtZ := filepath.Join(tmp, "wt-z")
	wtConflict := filepath.Join(tmp, "wt-conflict")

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
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "second")
	runGit(repo, "push", "-u", "origin", "main")
	runGit(repo, "remote", "set-head", "origin", "main")
	// Add wtZ before wtB on the shared older commit HEAD~1, and wtA on origin/main,
	// exercising both unique-commit reachability deduplication and deterministic ordering.
	runGit(repo, "worktree", "add", "--detach", wtZ, "HEAD~1")
	runGit(repo, "worktree", "add", "--detach", wtB, "HEAD~1")
	runGit(repo, "worktree", "add", "--detach", wtA, "origin/main")

	baseRoot := filepath.Join(tmp, "amq-root ")
	journalDir := filepath.Join(baseRoot, "meta", "launch")
	if err := os.MkdirAll(journalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	journalData, err := json.Marshal(map[string]any{
		"plan": map[string]any{
			"agents": []map[string]any{
				{"handle": "agy", "cwd": wtA, "worktree": map[string]any{"path": wtA, "action": "create"}},
				{"handle": "codex", "cwd": wtB, "worktree": map[string]any{"path": wtB, "action": "create"}},
				{"handle": "claude", "cwd": wtZ, "worktree": map[string]any{"path": wtZ, "action": "create"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journalDir, "journal.json"), journalData, 0o600); err != nil {
		t.Fatal(err)
	}

	// With wtA already attributed by launch_journal, AttachRemovableWorktrees
	// must not touch lazy dispatch evidence files.
	evidence := &messageSource{
		ctx:    ctx,
		store:  Store{Dir: filepath.Join(tmp, "missing-evidence-store")},
		values: map[string]Message{},
	}
	state := Snapshot{
		BaseRoot: baseRoot,
		Messages: map[string]Message{
			"w1": {
				Key:          "w1",
				Thread:       "work/sample",
				Kind:         "status",
				From:         "codex",
				EvidenceHash: "deadbeef",
				Created:      "2026-12-10T10:00:00Z",
			},
		},
		evidence: evidence,
	}
	model := Model{Dir: repo, GeneratedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	state.AttachRemovableWorktrees(ctx, &model)
	if err := state.EvidenceError(); err != nil {
		t.Fatalf("AttachRemovableWorktrees read dispatch evidence for launch-resolved candidate: %v", err)
	}
	if len(model.RemovableWorktrees) != 3 ||
		model.RemovableWorktrees[0].Path != wtA || model.RemovableWorktrees[0].Seat != "agy" ||
		model.RemovableWorktrees[1].Path != wtB || model.RemovableWorktrees[1].Seat != "codex" ||
		model.RemovableWorktrees[2].Path != wtZ || model.RemovableWorktrees[2].Seat != "claude" {
		t.Fatalf("RemovableWorktrees = %+v, want sorted [wtA=agy, wtB=codex, wtZ=claude]", model.RemovableWorktrees)
	}

	// Single-pass candidate matching across context and worktree= lines,
	// preserving unknown attribution when two seats claim the same worktree.
	dispatchState := Snapshot{
		BaseRoot: baseRoot,
		Messages: map[string]Message{
			"m1": {
				Key:     "m1",
				Thread:  "work/one",
				Kind:    "status",
				From:    "codex",
				Context: map[string]any{"worktree_created": wtA},
				Created: "2026-12-10T10:00:00Z",
			},
			"m2": {
				Key:     "m2",
				Thread:  "work/two",
				Kind:    "status",
				From:    "claude",
				Body:    "created\n  worktree=" + wtB + "\n",
				Created: "2026-12-10T10:01:00Z",
			},
			"m3": {
				Key:     "m3",
				Thread:  "work/three",
				Kind:    "status",
				From:    "codex",
				Body:    "worktree=" + wtConflict + "\n",
				Created: "2026-12-10T10:02:00Z",
			},
			"m4": {
				Key:     "m4",
				Thread:  "work/four",
				Kind:    "status",
				From:    "claude",
				Context: map[string]any{"worktree_created": wtConflict},
				Created: "2026-12-10T10:03:00Z",
			},
		},
	}
	candidates := []workspace.WorktreeAuditEntry{
		{Path: wtA},
		{Path: wtB},
		{Path: wtConflict},
	}
	matches := dispatchState.worktreeSeatsFromDispatch(candidates, &model)
	if seat, ok := singleSeat(matches[wtA]); !ok || seat != "codex" {
		t.Fatalf("wtA match = %v, want codex", matches[wtA])
	}
	if seat, ok := singleSeat(matches[wtB]); !ok || seat != "claude" {
		t.Fatalf("wtB match = %v, want claude", matches[wtB])
	}
	if seat, ok := singleSeat(matches[wtConflict]); ok {
		t.Fatalf("wtConflict matched single seat %q, want ambiguous/unknown", seat)
	}
}
