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

func finishRealTeamAbort(t *testing.T, f teamRealCLIFixture, q board.AnswerRequest, choice board.AnswerResult) board.AnswerResult {
	t.Helper()
	q.Item = choice.Choices[0].ActionID
	q.Option = "abort"
	return submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
}

// Regression for review E1: a file already gone at delete is not kept.
func TestTeamCreateAbortTreatsVanishedDeleteAsRemoved(t *testing.T) {
	f, q, _, _ := realTeamRecoveryFixture(t)
	choice := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
	teamRollbackBeforeDelete = func(path string) {
		if path == ".amq/launch.json" {
			teamRollbackBeforeDelete = nil
			if err := os.Remove(filepath.Join(f.projects["example"], ".amq", "launch.json")); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { teamRollbackBeforeDelete = nil })
	result := finishRealTeamAbort(t, f, q, choice)
	if result.Indeterminate || !strings.Contains(result.Reason, "Removed .amqrc, .amq/launch.json, .amq/launch.local.json, .amq/.") || !strings.Contains(result.Reason, "Kept: the session name") {
		t.Fatalf("vanished delete = %+v", result)
	}
}

// Regression for review E2: transient rollback errors remain retryable.
func TestTeamCreateAbortRetriesPermissionErrors(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires a non-root POSIX user")
	}
	f, q, request, _ := realTeamRecoveryFixture(t)
	choice := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
	directory := filepath.Join(f.projects["example"], ".amq")
	if err := os.Chmod(directory, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
	result := finishRealTeamAbort(t, f, q, choice)
	for _, path := range teamDeclarationPaths[1:] {
		if !strings.Contains(result.Reason, path+" (permission denied)") {
			t.Errorf("Abort has no plain cause for %s: %+v", path, result)
		}
	}
	if !result.Indeterminate {
		t.Fatalf("transient Abort was final: %+v", result)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.Terminal || saved.State != teamLaunchAborting {
		t.Fatalf("transient Abort state = %+v, found=%t, error=%v", saved, found, err)
	}
	applyCalls := 0
	q.Item = choice.Choices[0].ActionID
	q.Option = "accept_degraded"
	blocked := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, &applyCalls), func(context.Context) bool { return true })
	if blocked.Reason != "This launch is being aborted. Retry Abort." || applyCalls != 0 {
		t.Fatalf("choice during Abort = %+v, apply calls=%d", blocked, applyCalls)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	q.Item = choice.Choices[0].ActionID
	q.Option = "abort"
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
	if result.Indeterminate || !strings.Contains(result.Reason, "Removed .amqrc, .amq/launch.json, .amq/launch.local.json, .amq/.") {
		t.Fatalf("retry after chmod = %+v", result)
	}
	request.Name = "delta"
	q = board.AnswerRequest{Action: board.ActionTeamCreate,
		ActionID: fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, 3), Payload: string(mustTeamProofJSON(t, request))}
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, false, new(int)), func(context.Context) bool { return true })
	if result.ID == "" || result.Recipient != "delta-lead" {
		t.Fatalf("Start after permission retry = %+v", result)
	}
}

// Regression for review B1: unrecoverable cleanup states end with explicit keeps.
func TestTeamCreateAbortPermanentFailuresAreFinal(t *testing.T) {
	for _, kind := range []string{"missing-repository", "file-at-declaration-directory"} {
		t.Run(kind, func(t *testing.T) {
			f, q, _, _ := realTeamRecoveryFixture(t)
			choice := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
			project := f.projects["example"]
			want := "repository is gone"
			if kind == "missing-repository" {
				if err := os.RemoveAll(project); err != nil {
					t.Fatal(err)
				}
			} else {
				want = ".amq is not a directory"
				if err := os.RemoveAll(filepath.Join(project, ".amq")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, ".amq"), []byte("keep me"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result := finishRealTeamAbort(t, f, q, choice)
			saved, found, err := f.store.LookupOwnerAction(q)
			if kind == "missing-repository" && strings.Contains(result.Reason, ", .amq/,") {
				t.Errorf("gone repository lists a kept directory: %s", result.Reason)
			}
			if result.Indeterminate || !strings.Contains(result.Reason, want) || err != nil || !found || !saved.Terminal || saved.State != teamRefused {
				t.Fatalf("permanent Abort = %+v, saved=%+v, found=%t, error=%v", result, saved, found, err)
			}
			replayed := finishRealTeamAbort(t, f, q, choice)
			if !replayed.Replayed || replayed.Reason != result.Reason {
				t.Fatalf("permanent Abort replay = %+v, first=%+v", replayed, result)
			}
		})
	}
}

// Regression for review E3: delete-stage faults catch joined-path os.Remove mutants.
func TestTeamCreateAbortDeleteStageCannotEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX symlink permissions")
	}
	for _, stage := range []string{".amq/launch.json", ".amq"} {
		t.Run(stage, func(t *testing.T) {
			f, q, _, _ := realTeamRecoveryFixture(t)
			choice := startRealTeamChoices(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
			project := f.projects["example"]
			target := filepath.Join(t.TempDir(), "declarations")
			before := make(map[string][]byte)
			for _, name := range teamDeclarationPaths[1:] {
				data, err := os.ReadFile(filepath.Join(project, filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				before[name] = data
			}
			teamRollbackBeforeDelete = func(path string) {
				if path == stage {
					teamRollbackBeforeDelete = nil
					if err := os.Rename(filepath.Join(project, ".amq"), target); err != nil {
						t.Fatal(err)
					}
					if stage == ".amq" {
						for _, name := range teamDeclarationPaths[1:] {
							if err := os.WriteFile(filepath.Join(target, filepath.Base(name)), before[name], 0o600); err != nil {
								t.Fatal(err)
							}
						}
					}
					if err := os.Symlink(target, filepath.Join(project, ".amq")); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Cleanup(func() { teamRollbackBeforeDelete = nil })
			result := finishRealTeamAbort(t, f, q, choice)
			if !strings.Contains(result.Reason, "Kept: .amq/") || strings.Contains(result.Reason, target) {
				t.Fatalf("delete-stage symlink reason = %q", result.Reason)
			}
			for _, name := range teamDeclarationPaths[1:] {
				data, err := os.ReadFile(filepath.Join(target, filepath.Base(name)))
				if err != nil || !bytes.Equal(data, before[name]) {
					t.Fatalf("outside %s changed at %s: %v", name, stage, err)
				}
			}
			if info, err := os.Lstat(filepath.Join(project, ".amq")); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("delete-stage symlink was removed: info=%v error=%v", info, err)
			}
		})
	}
}
