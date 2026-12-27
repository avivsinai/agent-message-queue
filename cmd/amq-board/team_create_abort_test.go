package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func startRealTeamChoices(t *testing.T, f teamRealCLIFixture, q board.AnswerRequest, operations teamCreateOperations) board.AnswerResult {
	t.Helper()
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if len(result.Choices) != 1 {
		t.Fatalf("team choices = %+v", result)
	}
	return result
}

func TestTeamCreateAbortRollsBackAndAllowsAnotherTeam(t *testing.T) {
	f, q, request, _ := realTeamRecoveryFixture(t)
	result := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
	q.Item = result.Choices[0].ActionID
	q.Option = "abort"
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
	if result.OK || !strings.Contains(result.Reason, "Removed .amqrc, .amq/launch.json, .amq/launch.local.json, .amq/.") || !strings.Contains(result.Reason, "session name recovery-team") {
		t.Fatalf("Abort = %+v", result)
	}
	for _, name := range append(append([]string(nil), teamDeclarationPaths...), ".amq") {
		if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("Abort left %s: %v", name, err)
		}
	}
	request.Name = "delta"
	q = board.AnswerRequest{Action: board.ActionTeamCreate,
		ActionID: fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, 2), Payload: string(mustTeamProofJSON(t, request))}
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, false, new(int)), func(context.Context) bool { return true })
	if result.ID == "" || result.Recipient != "delta-lead" {
		t.Fatalf("Start after Abort = %+v", result)
	}
}

// agent-message-queue-lo9s: .amqrc and .amq/launch.json of an ended team kept its
// project from every later team. A new team replaces both, and its Abort leaves
// the project free again. Review of the same bead: .amqrc alone, also with a
// relative root, was replaced without the preview guard and then kept.
func TestTeamCreateReplacesTheDeclarationOfAnEndedTeam(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		abort, amqrcOnly, relative bool
	}{
		{name: "start"},
		{name: "abort", abort: true},
		{name: "abort with .amqrc alone", abort: true, amqrcOnly: true},
		{name: "abort with a relative root", abort: true, amqrcOnly: true, relative: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, q, request, _ := realTeamRecoveryFixture(t)
			abort, project := tc.abort, f.projects["example"]
			writeTeamRecordForTest(t, f.base, project, "old-team", "closed")
			if !tc.amqrcOnly {
				writeTeamDeclarationForTest(t, project, "old-team")
			}
			selects := filepath.Join(f.base, "old-team")
			if tc.relative {
				var err error
				if selects, err = filepath.Rel(project, selects); err != nil {
					t.Fatal(err)
				}
			}
			amqrc := filepath.Join(project, ".amqrc")
			if err := os.WriteFile(amqrc, mustTeamProofJSON(t, map[string]string{"root": selects}), 0o600); err != nil {
				t.Fatal(err)
			}
			unseen := newTeamTestOperations(t, f.base, abort, new(int))
			unseen.confirmedTrust = false
			refused := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, unseen, func(context.Context) bool { return true })
			if !strings.Contains(refused.Reason, "its replacement needs a preview") {
				t.Fatalf("replacement without a preview = %+v", refused)
			}
			run := func() board.AnswerResult {
				return submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, abort, new(int)), func(context.Context) bool { return true })
			}
			result := run()
			if !abort {
				if result.ID == "" || result.Recipient != request.Name+"-lead" {
					t.Fatalf("team after an ended team = %+v", result)
				}
				selected, err := os.ReadFile(amqrc)
				if err != nil || !bytes.Contains(selected, []byte(filepath.Join(f.base, request.Name))) {
					t.Fatalf(".amqrc = %s, %v", selected, err)
				}
				declared, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
				if err != nil || !bytes.Contains(declared, []byte(`"default_session": "`+request.Name+`"`)) {
					t.Fatalf("launch.json = %s, %v", declared, err)
				}
				return
			}
			if len(result.Choices) != 1 {
				t.Fatalf("team choices = %+v", result)
			}
			q.Item, q.Option = result.Choices[0].ActionID, "abort"
			result = run()
			if result.OK || !strings.Contains(result.Reason, "Removed .amqrc, .amq/launch.json") {
				t.Fatalf("Abort = %+v", result)
			}
		})
	}
}

// Review of agent-message-queue-lo9s: the undo of a team waited for ever for the
// removal of an .amqrc with other fields, which setup had kept. The next team
// was then refused without a next step.
func TestTeamCreateUndoKeepsAnAmqrcThatSetupKept(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	project := f.projects["example"]
	writeTeamRecordForTest(t, f.base, project, "old-team", "closed")
	writeTeamDeclarationForTest(t, project, "old-team")
	amqrc := filepath.Join(project, ".amqrc")
	kept := mustTeamProofJSON(t, map[string]string{"project": "example", "root": filepath.Join(f.base, request.Name)})
	if err := os.WriteFile(amqrc, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	operations = teamOperationsWithoutRealLead(t, f, request, operations)
	operations.closeRunner = teamCloseFakeRunner(t, request.Name)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Outcome != "launch undone" {
		t.Fatalf("undo = %+v", result)
	}
	if after, err := os.ReadFile(amqrc); err != nil || !bytes.Equal(after, kept) {
		t.Fatalf(".amqrc = %s, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(project, ".amq", "launch.json")); !os.IsNotExist(err) {
		t.Fatalf("the replaced declaration remains: %v", err)
	}
	undone := request.Name
	request.Name = "next-team"
	q.ActionID, q.Payload = fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, 2), string(mustTeamProofJSON(t, request))
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if want := "if this project no longer needs it, at the end of its \"root\", change " + undone + " to next-team, or choose another project root for this team"; !strings.HasSuffix(result.Reason, want) {
		t.Fatalf("next team = %+v, want %q", result, want)
	}
}

func teamDeclarationRollbackFixture(t *testing.T) (teamCreatePlan, string) {
	t.Helper()
	project := t.TempDir()
	plan := teamCreatePlan{
		Request:    board.TeamCreateRequest{Name: "recovery-team"},
		Repository: board.TeamRepository{ProjectRoot: project, Harness: "claude-code", Models: map[string]string{"sonnet": "claude-sonnet"}, LauncherPreference: []string{"tmux", "commands"}},
	}
	var err error
	plan.Fleet, _, err = teamFleet(plan.Request, plan.Repository)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := teamDeclarationBytes(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range expected {
		if err := os.WriteFile(filepath.Join(project, filepath.FromSlash(name)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range teamDeclarationPaths {
		plan.DeclarationFiles = append(plan.DeclarationFiles, teamDeclarationFileState{Path: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(expected[name]))})
	}
	plan.DeclarationDirCreated = true
	return plan, project
}

func TestTeamCreateRollbackPreservesChangedAndPreexistingAMQRC(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		t.Run(fmt.Sprintf("preexisting=%t", preexisting), func(t *testing.T) {
			plan, project := teamDeclarationRollbackFixture(t)
			path := filepath.Join(project, ".amqrc")
			original := []byte("changed\n")
			if preexisting {
				plan.DeclarationFiles[0].Existing = true
				plan.DeclarationFiles[0].SHA256 = ""
			}
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			result := rollbackTeamDeclaration(plan)
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, original) || !strings.Contains(teamAbortReason(plan, result), ".amqrc") {
				t.Fatalf("preserved .amqrc = %q, want %q, error=%v, rollback=%+v", after, original, err, result)
			}
			for _, name := range teamDeclarationPaths[1:] {
				if _, err := os.Stat(filepath.Join(project, filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Errorf("rollback left %s: %v", name, err)
				}
			}
		})
	}
}

// Regression for review E4: the exact kept list includes a pre-existing directory.
func TestTeamCreateRollbackPreservesPreexistingDeclarationDirectory(t *testing.T) {
	plan, project := teamDeclarationRollbackFixture(t)
	path := filepath.Join(project, ".amq")
	plan.DeclarationDirCreated = false
	result := rollbackTeamDeclaration(plan)
	wantKept := "Kept: .amq/, the session name recovery-team (choose a new name to start again)."
	if info, err := os.Stat(path); err != nil || !info.IsDir() || !strings.Contains(teamAbortReason(plan, result), wantKept) {
		t.Fatalf("pre-existing .amq: info=%v error=%v rollback=%+v", info, err, result)
	}
}

// A symlinked .amq must not redirect rollback outside the repository.
func TestTeamCreateRollbackConfinesSymlinkedDeclarationDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX symlink permissions")
	}
	for _, outside := range []bool{true, false} {
		t.Run(fmt.Sprintf("outside=%t", outside), func(t *testing.T) {
			plan, project := teamDeclarationRollbackFixture(t)
			target := filepath.Join(project, ".amq-real")
			linkTarget := ".amq-real"
			if outside {
				target = filepath.Join(t.TempDir(), "declarations")
				linkTarget = target
			}
			if err := os.Rename(filepath.Join(project, ".amq"), target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(linkTarget, filepath.Join(project, ".amq")); err != nil {
				t.Fatal(err)
			}
			before := make(map[string][]byte)
			for _, name := range teamDeclarationPaths[1:] {
				data, err := os.ReadFile(filepath.Join(project, filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				before[name] = data
			}
			result := rollbackTeamDeclaration(plan)
			if !strings.Contains(teamAbortReason(plan, result), ".amq/") || strings.Contains(teamAbortReason(plan, result), target) {
				t.Fatalf("symlink rollback reason = %q", teamAbortReason(plan, result))
			}
			for _, name := range teamDeclarationPaths[1:] {
				data, err := os.ReadFile(filepath.Join(target, filepath.Base(name)))
				if outside {
					if err != nil || !bytes.Equal(data, before[name]) {
						t.Fatalf("outside %s changed: %v", name, err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("inside %s was not removed: %v", name, err)
				}
			}
			if info, err := os.Lstat(filepath.Join(project, ".amq")); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf(".amq symlink was removed: info=%v error=%v", info, err)
			}
			if _, err := os.Stat(filepath.Join(project, ".amqrc")); !os.IsNotExist(err) {
				t.Fatalf(".amqrc was not removed: %v", err)
			}
		})
	}
}

// Regression for lead review #2601: rollback preserves user-owned declarations.
func TestTeamCreateRollbackPreservesSnapshotPreexistingDeclarations(t *testing.T) {
	plan, project := teamDeclarationRollbackFixture(t)
	files, created, err := teamDeclarationSnapshot(plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("snapshot marked a pre-existing declaration directory as created")
	}
	plan.DeclarationFiles, plan.DeclarationDirCreated = files, created
	result := rollbackTeamDeclaration(plan)
	for _, name := range append(append([]string(nil), teamDeclarationPaths...), ".amq") {
		if _, err := os.Lstat(filepath.Join(project, filepath.FromSlash(name))); err != nil {
			t.Errorf("pre-existing %s was removed: %v", name, err)
		}
	}
	if len(result.Removed) != 0 || len(result.Kept) != len(teamDeclarationPaths)+1 {
		t.Fatalf("pre-existing declarations rollback = %+v", result)
	}
}

// Regression for lead review #2601: a non-empty pre-existing directory survives.
func TestTeamCreateRollbackPreservesPreexistingDirectoryContents(t *testing.T) {
	plan, project := teamDeclarationRollbackFixture(t)
	for i := range plan.DeclarationFiles {
		plan.DeclarationFiles[i].Existing = true
		plan.DeclarationFiles[i].SHA256 = ""
	}
	plan.DeclarationDirCreated = false
	if err := os.WriteFile(filepath.Join(project, ".amq", "user-owned"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := rollbackTeamDeclaration(plan)
	if len(result.Removed) != 0 {
		t.Fatalf("pre-existing directory contents removed = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(project, ".amq", "user-owned")); err != nil {
		t.Fatalf("user-owned file was removed: %v", err)
	}
}
