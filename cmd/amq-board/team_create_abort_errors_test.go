package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Regression for review E1: a file already gone at delete is not kept.
func TestTeamCreateRollbackTreatsVanishedDeleteAsRemoved(t *testing.T) {
	plan, project := teamDeclarationRollbackFixture(t)
	teamRollbackBeforeDelete = func(path string) {
		if path == ".amq/launch.json" {
			teamRollbackBeforeDelete = nil
			if err := os.Remove(filepath.Join(project, ".amq", "launch.json")); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { teamRollbackBeforeDelete = nil })
	result := rollbackTeamDeclaration(plan)
	reason := teamAbortReason(plan, result)
	if result.Retry || !strings.Contains(reason, "Removed .amqrc, .amq/launch.json, .amq/launch.local.json, .amq/.") || !strings.Contains(reason, "Kept: the session name") {
		t.Fatalf("vanished delete = %+v, reason=%q", result, reason)
	}
}

// Regression for review E2: transient rollback errors remain retryable.
func TestTeamCreateRollbackRetriesPermissionErrors(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires a non-root POSIX user")
	}
	plan, project := teamDeclarationRollbackFixture(t)
	directory := filepath.Join(project, ".amq")
	if err := os.Chmod(directory, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
	result := rollbackTeamDeclaration(plan)
	reason := teamAbortReason(plan, result)
	for _, path := range teamDeclarationPaths[1:] {
		if !strings.Contains(reason, path+" (permission denied)") {
			t.Errorf("rollback has no plain cause for %s: %+v", path, result)
		}
	}
	if !result.Retry {
		t.Fatalf("transient rollback was final: %+v", result)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	result = rollbackTeamDeclaration(plan)
	if result.Retry || !strings.Contains(teamAbortReason(plan, result), "Removed .amqrc, .amq/launch.json, .amq/launch.local.json, .amq/.") {
		t.Fatalf("retry after chmod = %+v", result)
	}
}

// Regression for review B1: unrecoverable cleanup states end with explicit keeps.
func TestTeamCreateRollbackPermanentFailuresAreFinal(t *testing.T) {
	for _, kind := range []string{"missing-repository", "file-at-declaration-directory"} {
		t.Run(kind, func(t *testing.T) {
			plan, project := teamDeclarationRollbackFixture(t)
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
			result := rollbackTeamDeclaration(plan)
			reason := teamAbortReason(plan, result)
			if kind == "missing-repository" && strings.Contains(reason, ", .amq/,") {
				t.Errorf("gone repository lists a kept directory: %s", reason)
			}
			if result.Retry || !strings.Contains(reason, want) {
				t.Fatalf("permanent rollback = %+v, reason=%q", result, reason)
			}
			replayed := rollbackTeamDeclaration(plan)
			if !reflect.DeepEqual(replayed, result) {
				t.Fatalf("permanent rollback replay = %+v, first=%+v", replayed, result)
			}
		})
	}
}

// Regression for review E3: delete-stage faults catch joined-path os.Remove mutants.
func TestTeamCreateRollbackDeleteStageCannotEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX symlink permissions")
	}
	for _, stage := range []string{".amq/launch.json", ".amq"} {
		t.Run(stage, func(t *testing.T) {
			plan, project := teamDeclarationRollbackFixture(t)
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
			result := rollbackTeamDeclaration(plan)
			if !strings.Contains(teamAbortReason(plan, result), "Kept: .amq/") || strings.Contains(teamAbortReason(plan, result), target) {
				t.Fatalf("delete-stage symlink reason = %q", teamAbortReason(plan, result))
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

// Regression for lead review #2601: the caller saves retryable abort state.
func TestTeamCreateAbortCallerPreservesRetryAndPermanentOutcomes(t *testing.T) {
	for _, permanent := range []bool{false, true} {
		t.Run(fmt.Sprintf("permanent=%t", permanent), func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			if _, found, err := f.store.ReserveOwnerAction(f.answer, teamLaunchPrepared); err != nil || found {
				t.Fatalf("reserve prepared action: found=%t error=%v", found, err)
			}
			operations := newTeamTestOperations(t, f.base, true, &f.applyCall)
			f.plan.Launcher = "tmux"
			request, err := teamPrepareRequest(f.plan, f.store, f.env)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := operations.prepare(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			choices, _, err := teamLaunchChoices(prepared)
			if err != nil || len(choices) != 1 {
				t.Fatalf("prepared choices = %+v, error=%v", choices, err)
			}
			f.plan.SubjectDigest, f.plan.Choices = prepared.SubjectDigest, choices
			expected, err := teamDeclarationBytes(f.plan)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(f.project, ".amq"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, data := range expected {
				if err := os.WriteFile(filepath.Join(f.project, filepath.FromSlash(name)), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range teamDeclarationPaths {
				f.plan.DeclarationFiles = append(f.plan.DeclarationFiles, teamDeclarationFileState{Path: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(expected[name]))})
			}
			f.plan.DeclarationDirCreated = true
			answer := f.answer
			answer.Item, answer.Option = choices[0].ActionID, "abort"
			before, found, err := f.store.LookupOwnerAction(answer)
			if err != nil || !found {
				t.Fatalf("prepared action: found=%t error=%v", found, err)
			}
			teamRollbackBeforeDelete = func(path string) {
				if path != ".amq/launch.json" {
					return
				}
				teamRollbackBeforeDelete = nil
				if permanent {
					if err := os.RemoveAll(filepath.Join(f.project, ".amq")); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(f.project, ".amq"), []byte("keep me"), 0o600); err != nil {
						t.Fatal(err)
					}
					return
				}
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires a non-root POSIX user")
				}
				if err := os.Rename(filepath.Join(f.project, ".amq"), filepath.Join(f.project, ".amq-away")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(f.project, ".amq"), 0o000); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { teamRollbackBeforeDelete = nil })
			result := continueTeamCreate(t.Context(), f.store, f.env, before, answer, f.plan, operations)
			saved, found, err := f.store.LookupOwnerAction(answer)
			if err != nil || !found {
				t.Fatalf("saved abort: found=%t error=%v", found, err)
			}
			if permanent {
				if result.Indeterminate || saved.Terminal == false || saved.State != teamRefused {
					t.Fatalf("permanent abort = %+v, saved=%+v", result, saved)
				}
				replayed := submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, operations, func(context.Context) bool { return true })
				if !replayed.Replayed || replayed.Reason != result.Reason {
					t.Fatalf("permanent replay = %+v, first=%+v", replayed, result)
				}
				return
			}
			if !result.Indeterminate || saved.Terminal || saved.State != teamLaunchAborting {
				t.Fatalf("retryable abort = %+v, saved=%+v", result, saved)
			}
			if err := os.Remove(filepath.Join(f.project, ".amq")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(f.project, ".amq-away"), filepath.Join(f.project, ".amq")); err != nil {
				t.Fatal(err)
			}
			result = continueTeamCreate(t.Context(), f.store, f.env, saved, answer, f.plan, operations)
			saved, _, _ = f.store.LookupOwnerAction(answer)
			if result.Indeterminate || !saved.Terminal || saved.State != teamRefused {
				t.Fatalf("abort retry = %+v, saved=%+v", result, saved)
			}
		})
	}
}
