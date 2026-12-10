package main

import (
	"bytes"
	"context"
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

func abortRealTeam(t *testing.T, f teamRealCLIFixture, q board.AnswerRequest, operations teamCreateOperations) board.AnswerResult {
	t.Helper()
	result := startRealTeamChoices(t, f, q, operations)
	q.Item = result.Choices[0].ActionID
	q.Option = "abort"
	return submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
}

func TestTeamCreateAbortRollsBackAndAllowsAnotherTeam(t *testing.T) {
	f, q, request, _ := realTeamRecoveryFixture(t)
	result := abortRealTeam(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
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

func TestTeamCreateAbortPreservesChangedAndPreexistingAMQRC(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		t.Run(fmt.Sprintf("preexisting=%t", preexisting), func(t *testing.T) {
			f, q, request, _ := realTeamRecoveryFixture(t)
			path := filepath.Join(f.projects["example"], ".amqrc")
			var original []byte
			if preexisting {
				original = []byte(fmt.Sprintf("{\n  \"root\": %q\n}\n", filepath.Join(f.base, request.Name)))
				if err := os.WriteFile(path, original, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
			if !preexisting {
				var err error
				original, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				original = append(original, '\n')
				if err := os.WriteFile(path, original, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			q.Item = result.Choices[0].ActionID
			q.Option = "abort"
			result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, original) || !strings.Contains(result.Reason, ".amqrc") {
				t.Fatalf("preserved .amqrc = %q, want %q, error=%v, Abort=%+v", after, original, err, result)
			}
			for _, name := range teamDeclarationPaths[1:] {
				if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Errorf("Abort left %s: %v", name, err)
				}
			}
		})
	}
}

// Regression for review E4: the exact kept list includes a pre-existing directory.
func TestTeamCreateAbortPreservesPreexistingDeclarationDirectory(t *testing.T) {
	f, q, _, _ := realTeamRecoveryFixture(t)
	path := filepath.Join(f.projects["example"], ".amq")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	result := abortRealTeam(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
	wantKept := "Kept: .amq/, the session name recovery-team (choose a new name to start again)."
	if info, err := os.Stat(path); err != nil || !info.IsDir() || !strings.Contains(result.Reason, wantKept) {
		t.Fatalf("pre-existing .amq: info=%v error=%v Abort=%+v", info, err, result)
	}
}

// Regression for review R1: a symlinked .amq must not redirect Abort outside the repository.
func TestTeamCreateAbortConfinesSymlinkedDeclarationDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX symlink permissions")
	}
	for _, outside := range []bool{true, false} {
		t.Run(fmt.Sprintf("outside=%t", outside), func(t *testing.T) {
			f, q, _, _ := realTeamRecoveryFixture(t)
			choice := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
			project := f.projects["example"]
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
			q.Item = choice.Choices[0].ActionID
			q.Option = "abort"
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
			if !strings.Contains(result.Reason, ".amq/") || strings.Contains(result.Reason, target) {
				t.Fatalf("symlink Abort reason = %q", result.Reason)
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
