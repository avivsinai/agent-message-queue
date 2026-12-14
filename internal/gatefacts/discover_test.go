package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDiscoverReadsRepositoryFactsWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	runGit(t, ctx, dir, "init", "-b", "feature")
	runGit(t, ctx, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, ctx, dir, "remote", "add", "origin", "https://example.invalid/seat/project.git")
	runGit(t, ctx, dir, "tag", "v1.2.3")
	runGit(t, ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	facts, err := Discover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(dir)
	if facts.Worktree != root || facts.CurrentBranch != "feature" || facts.Remotes["origin"] != "https://example.invalid/seat/project.git" || facts.DefaultBranches["origin"] != "main" || !facts.Tags["v1.2.3"] || !facts.TagsComplete {
		t.Fatalf("discovered facts = %+v", facts)
	}
	// Repository identity must come from the selected worktree, not an
	// environment override carrying unrelated commits and remote metadata.
	other := t.TempDir()
	runGit(t, ctx, other, "init", "-b", "feature")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	again, err := Discover(ctx, dir)
	if err != nil || !reflect.DeepEqual(facts, again) {
		t.Fatalf("environment changed repository facts: before=%+v after=%+v err=%v", facts, again, err)
	}
}

func TestDirectoryChangeThroughSymlinkAsks(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(base, "primary")
	linked := filepath.Join(base, "linked")
	for _, directory := range []string{primary, linked} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(primary, filepath.Join(linked, "primary-link")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	repository := gate.Repository{Worktree: linked, ResolvedWorktree: linked}
	input, err := json.Marshal(map[string]string{"command": "cd primary-link && git status"})
	if err != nil {
		t.Fatal(err)
	}
	facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
	operand := filepath.Join(linked, "primary-link")
	resolved, err := filepath.EvalSymlinks(primary)
	if err != nil {
		t.Fatal(err)
	}
	if got := facts.ResolvedDirectories[operand]; got.Logical != resolved || got.Physical != resolved {
		t.Fatalf("resolved directory = %+v, want logical and physical %q", got, resolved)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "unverified_shell" {
		t.Fatalf("symlinked directory change = %+v, %v; want unverified-shell ask", result, err)
	}
	if err := os.Mkdir(filepath.Join(linked, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"a", "b", "sub"} {
		if err := os.Mkdir(filepath.Join(linked, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(primary, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(linked, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(linked, "physical", "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "outside"), 0o700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(linked, "a", "b"):             primary,
		filepath.Join(linked, "-primary-link"):      primary,
		filepath.Join(linked, "up"):                 base,
		filepath.Join(linked, "ps"):                 filepath.Join(primary, "sub"),
		filepath.Join(linked, "sub", ".git"):        filepath.Join(linked, "real"),
		filepath.Join(base, "back"):                 linked,
		filepath.Join(linked, "dangling"):           filepath.Join(primary, "missing"),
		filepath.Join(linked, "self"):               linked,
		filepath.Join(linked, "ilink"):              filepath.Join(linked, "physical", "a", "b"),
		filepath.Join(linked, "physical", "a", "c"): filepath.Join(base, "outside"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, command, decision, action string
	}{
		{name: "builtin wrapper", command: "builtin cd primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
		// Chained relative cd and missing-ancestor regressions.
		{name: "later relative cd", command: "cd inside && cd .. && git status", decision: gate.Allow},
		{name: "missing tail directory", command: "mkdir -p newdir/child && cd newdir/child && make", decision: gate.Allow},
		{name: "missing linked tail", command: "mkdir -p linked/sub && cd linked/sub && git status", decision: gate.Allow},
		{name: "missing single tail", command: "mkdir -p a && cd a && git status", decision: gate.Allow},
		// Relative deletion after a resolved cd regression.
		{name: "relative deletion uses resolved cd", command: "cd inside && rm -rf ../newdir/x", decision: gate.Allow},
		{name: "later relative same name", command: "cd inside && cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "bare cd", command: "cd && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "CDPATH", command: "CDPATH=/tmp cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "exported CDPATH", command: "export CDPATH=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "declared CDPATH", command: "declare -x CDPATH=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "typeset CDPATH", command: "typeset CDPATH=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "readonly CDPATH", command: "readonly CDPATH=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "printf CDPATH", command: "printf -v CDPATH /tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "assigned CDPATH expansion", command: ": ${CDPATH:=/tmp}; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh cdpath array", command: "cdpath=(/tmp); cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh cdpath append", command: "cdpath+=/tmp; cd inside && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "bash cdable vars", command: "shopt -s cdable_vars; v=/tmp/v; cd v && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh cdable vars", command: "setopt CDABLE_VARS; v=/tmp/v; cd v && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh short cdable vars", command: "set -T; v=/tmp/v; cd v && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh bundled short cdable vars", command: "set -eT; v=/tmp/v; cd v && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh interpreter short cdable vars", command: "zsh -T -c 'v=/tmp/v; cd v && git status'", decision: gate.Ask, action: "unverified_shell"},
		{name: "zsh setopt short cdable vars", command: "setopt -T; v=/tmp/v; cd v && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "cd stack operand", command: "cd +1 && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "dangling directory link", command: "cd dangling && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "unknown cd flag outside", command: "cd -e primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "combined cd flag outside", command: "cd -PL primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "two cd operands", command: "cd inside primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
		{name: "CDPATH assignment as cd operand", command: "cd CDPATH=other dir", decision: gate.Ask, action: "unverified_shell"},
		{name: "unknown cd flag inside", command: "cd -e inside && git status", decision: gate.Allow},
		{name: "git metadata deletion", command: "rm -rf .git", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "nested git metadata deletion", command: "rm -rf sub/.git", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git metadata symlink trailing slash", command: "rm -rf sub/.git/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git metadata symlink dot suffix", command: "rm -rf sub/.git/.", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "lexical parent with resolved inside parent", command: "rm -rf ../back/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git metadata unlink", command: "unlink .git", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "parent deletion", command: "rm -rf ..", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "relative parent deletion", command: "rm -rf ./..", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "nested parent deletion", command: "rm -rf a/../..", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "dash operand after terminator", command: "rm -f -- -primary-link/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through linked parent", command: "rm -rf primary-link/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through trailing slash", command: "rm -rf primary-link/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through relative trailing slash", command: "rm -rf ./primary-link/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through nested trailing slash", command: "rm -rf a/b/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "deletion through parent trailing slash", command: "rm -rf up/", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "physical parent with unclean path", command: "rm -rf ps/../x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "physical parent differs from logical parent", command: "rm -f ilink/../c/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "raw deletion resolutions stay independent", command: "rm -f a ps/../x b", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "failed resolution stays closed", command: "rm -f missing/../x y", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "relative deletion after cd", command: "cd a && rm -rf b/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "earlier deletion does not hide later cd", command: "rm -f b/y; cd a && rm -rf b/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "git deletion through linked parent", command: "git rm -- primary-link/x", decision: gate.Ask, action: "file_delete_outside_worktree"},
		{name: "double dash inside", command: "cd -- inside && git status", decision: gate.Allow},
		{name: "physical flag inside", command: "cd -P inside && git status", decision: gate.Allow},
		{name: "logical flag inside", command: "cd -L inside && git status", decision: gate.Allow},
		{name: "double dash outside", command: "cd -- primary-link && git status", decision: gate.Ask, action: "unverified_shell"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": test.command})
			facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != test.decision || result.Action != test.action {
				t.Fatalf("%s = %+v, %v; want %s %s", test.command, result, err, test.decision, test.action)
			}
		})
	}

	t.Run("raw deletion operands keep separate resolution keys", func(t *testing.T) {
		first, _, _, _ := gate.DeletionResolutionTarget(linked, "a")
		second, _, _, _ := gate.DeletionResolutionTarget(linked, "ps/../x")
		if first == second {
			t.Fatalf("raw operands collapsed to %q", first)
		}
	})

	for _, path := range []string{"primary-link/", ".git", "..", "./..", "a/../..", "self/.."} {
		t.Run("Delete tool "+path, func(t *testing.T) {
			input, _ = json.Marshal(map[string]string{"path": path})
			facts = ResolveDirectories(context.Background(), gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Delete", ToolInput: input, Repository: repository})
			result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != gate.Ask || result.Action != "file_delete_outside_worktree" {
				t.Fatalf("Delete tool %q = %+v, %v; want ask", path, result, err)
			}
		})
	}

	if err := os.MkdirAll(filepath.Join(primary, "a", "b", "c"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(primary, "a", "b", "c"), filepath.Join(primary, "logical")); err != nil {
		t.Fatal(err)
	}
	primaryRepository := gate.Repository{Worktree: primary, ResolvedWorktree: primary}
	input, _ = json.Marshal(map[string]string{"command": "cd logical/../.. && git status"})
	facts = ResolveDirectories(context.Background(), gate.Facts{Cwd: primary, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: primaryRepository})
	directoryKey, _, _ := gate.DirectoryResolutionTarget(primary, "logical/../..")
	cleanKey := filepath.Clean(directoryKey)
	if directoryKey == cleanKey {
		t.Fatalf("raw directory key collapsed to %q", directoryKey)
	}
	if _, found := facts.ResolvedDirectories[cleanKey]; found {
		t.Fatalf("directory evidence used clean key %q instead of raw key %q", cleanKey, directoryKey)
	}
	entry := facts.ResolvedDirectories[directoryKey]
	if entry.Logical != base || entry.Physical != filepath.Join(primary, "a") {
		t.Fatalf("logical/physical resolution = %+v", entry)
	}
	result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "unverified_shell" {
		t.Fatalf("logical directory escape = %+v, %v; want ask", result, err)
	}
	input, _ = json.Marshal(map[string]string{"command": "rm -f logical/../../x"})
	facts = ResolveDirectories(context.Background(), gate.Facts{Cwd: primary, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: primaryRepository})
	result, err = gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask || result.Action != "file_delete_outside_worktree" {
		t.Fatalf("logical deletion escape = %+v, %v; want ask", result, err)
	}
}

func TestResolveDirectoriesHonorsContext(t *testing.T) {
	root := t.TempDir()
	input, _ := json.Marshal(map[string]string{"command": "cd missing && git status"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	facts := ResolveDirectories(ctx, gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: gate.Repository{Worktree: root}})
	if facts.DirectoryResolutionComplete {
		t.Fatal("canceled directory resolution is complete")
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Ask {
		t.Fatalf("canceled directory resolution = %+v, %v; want ask", result, err)
	}
}

func TestDiscoverForCallResolvesDirectoryFacts(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]string{"command": "cd sub && rm -f ../x"})
	facts, err := DiscoverForCall(context.Background(), gate.Policy{Enabled: true}, gate.Facts{
		Cwd: root, ToolName: "Bash", ToolInput: input, OwnerChannel: "terminal",
	}, QueueScope{})
	if err != nil {
		t.Fatal(err)
	}
	if !facts.DirectoryResolutionComplete || facts.Repository.ResolvedWorktree == "" {
		t.Fatalf("DiscoverForCall returned incomplete directory facts: %+v", facts)
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil || result.Decision != gate.Allow {
		t.Fatalf("resolved inside cd and deletion = %+v, %v; want allow", result, err)
	}
}

func TestPlainSymlinkedFolderKeepsMainDeletionBehavior(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(base, "gx", "plain")
	if err := os.MkdirAll(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "gxlink", "plain")
	if err := os.Symlink(filepath.Join(base, "gx"), filepath.Join(base, "gxlink")); err != nil {
		t.Skipf("directory symlink is unavailable: %v", err)
	}
	repository := gate.Repository{Worktree: linked, ResolvedWorktree: physical}
	for _, command := range []string{"rm -f x", "rm -rf build"} {
		t.Run(command, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": command})
			facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: linked, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: repository})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != gate.Allow {
				t.Fatalf("plain symlinked folder %q = %+v, %v; want main allow", command, result, err)
			}
		})
	}
}

func TestIncompleteDirectoryEvidenceKeepsOwnerPrompt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, command, decision string
	}{
		{name: "glob deletion asks", command: "rm -rf build/*", decision: gate.Ask},
		{name: "home deletion asks", command: "rm -f ~/x", decision: gate.Ask},
		{name: "literal future directory allows", command: "mkdir -p build && cd build && make", decision: gate.Allow},
		{name: "operand cap asks", command: "rm -f" + strings.Repeat(" x", 65), decision: gate.Ask},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": test.command})
			facts := ResolveDirectories(context.Background(), gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", ToolInput: input, Repository: gate.Repository{Worktree: root, ResolvedWorktree: root}})
			result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
			if err != nil || result.Decision != test.decision {
				t.Fatalf("decision = %+v, %v; want %s", result, err, test.decision)
			}
		})
	}
}

func TestDiscoverForCallPreservesInvalidToolInput(t *testing.T) {
	input, _ := json.Marshal(map[string]string{"command": ""})
	policy := gate.Policy{Enabled: true}
	facts := gate.Facts{Cwd: t.TempDir(), ToolName: "Bash", ToolInput: input}
	facts, err := DiscoverForCall(context.Background(), policy, facts, QueueScope{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := gate.Decide(policy, facts)
	if err != nil || result.Decision != gate.Deny || result.Action != "invalid_tool_input" {
		t.Fatalf("invalid Bash input = %+v, %v", result, err)
	}
}

func TestDiscoverRequiresAbsoluteWorkingDirectory(t *testing.T) {
	_, err := Discover(context.Background(), "relative")
	if err == nil {
		t.Fatal("relative working directory was accepted")
	}
}

func runGit(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
}
