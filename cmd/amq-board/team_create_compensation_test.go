package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type teamCompensationRunner struct {
	t          *testing.T
	session    string
	live       string
	closes     []string
	crashAfter bool
}

func (r *teamCompensationRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	key := strings.Join(argv, " ")
	prefix := "amq launch close --session " + r.session
	if key == prefix+" --dry-run --json" {
		if r.live == "" {
			return []byte(`{"schema":"amq/launch-close/v1","session":"` + r.session + `","dry_run":true,"outcome":"already_closed","exit_code":0}`), nil
		}
		return []byte(`{"schema":"amq/launch-close/v1","session":"` + r.session + `","generation":"` + r.live + `","dry_run":true,"outcome":"would_close","exit_code":0}`), nil
	}
	if strings.HasPrefix(key, prefix+" --if-generation ") {
		generation := strings.TrimSuffix(strings.TrimPrefix(key, prefix+" --if-generation "), " --json")
		r.closes = append(r.closes, generation)
		if generation != r.live {
			return []byte(`{"schema":"amq/launch-close/v1","session":"` + r.session + `","dry_run":false,"outcome":"refused","exit_code":2}`), errors.New("generation mismatch")
		}
		r.live = ""
		if r.crashAfter {
			r.crashAfter = false
			panic("injected crash after close")
		}
		return []byte(`{"schema":"amq/launch-close/v1","session":"` + r.session + `","dry_run":false,"outcome":"closed","exit_code":0}`), nil
	}
	r.t.Fatalf("unexpected close-runner command %s", key)
	return nil, nil
}

func (r *teamCompensationRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func callTeamCreate(t *testing.T, f teamRealCLIFixture, q board.AnswerRequest, operations teamCreateOperations) (result board.AnswerResult, panicked any) {
	t.Helper()
	func() {
		defer func() { panicked = recover() }()
		result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	}()
	return result, panicked
}

func dropRealTeamLead(t *testing.T, f teamRealCLIFixture, request board.TeamCreateRequest) {
	t.Helper()
	child := filepath.Join(f.base, request.Name)
	cfg, err := config.LoadConfig(filepath.Join(child, "meta", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = []string{"user"}
	identity, err := fsq.SnapshotDeliveryRoot(child)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(child, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := config.WriteConfigOn(root, cfg, true); err != nil {
		t.Fatal(err)
	}
}

func TestTeamCreateMissionSentDoesNotUndoWhenLeadDisappears(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	recordPath := filepath.Join(f.base, "extensions", "amq-team", "teams", request.Name+".json")
	operations.beforeMission = func() {
		if err := os.MkdirAll(filepath.Dir(recordPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
	operations.closeRunner = runner
	result, _ := callTeamCreate(t, f, q, operations)
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamMissionSent || !result.Indeterminate {
		t.Fatalf("Mission-sent setup = %+v, saved=%+v, found=%t, error=%v", result, saved, found, err)
	}
	if err := os.Remove(recordPath); err != nil {
		t.Fatal(err)
	}
	dropRealTeamLead(t, f, request)
	operations.beforeMission = nil
	result, _ = callTeamCreate(t, f, q, operations)
	if result.Outcome == "launch undone" || len(runner.closes) != 0 || result.ID == "" || result.Indeterminate {
		t.Fatalf("Mission-sent retry ran compensation or lost Mission: %+v, closes=%v", result, runner.closes)
	}
	saved, found, err = f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamComplete || !saved.Terminal {
		t.Fatalf("Mission-sent completion = %+v, found=%t, error=%v", saved, found, err)
	}
}

func testTeamCreateRollsBackRefusedApply(t *testing.T, mode string) {
	matched := 0
	for _, mode := range []string{mode} {
		if mode != "error" && mode != "not_applied" && mode != "subject_changed" && mode != "empty_identity" {
			continue
		}
		matched++
		t.Run(mode, func(t *testing.T) {
			f, q, request, operations := realTeamRecoveryFixture(t)
			operations.apply = func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
				if mode == "error" {
					return launchapi.ApplyResultV1{}, errors.New("launcher refused before any mutation")
				}
				digest, backend := request.SubjectDigest, "tmux"
				if mode == "subject_changed" {
					digest = "sha256:" + strings.Repeat("9", 64)
				}
				if mode == "empty_identity" {
					digest, backend = "", ""
				}
				return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
					SubjectDigest: digest, Backend: backend, Outcome: "refused", Disposition: launchapi.MutationDispositionNotAppliedV1}, nil
			}
			runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
			operations.closeRunner = runner
			result, _ := callTeamCreate(t, f, q, operations)
			if result.Indeterminate || result.Outcome != "launch undone" || !strings.Contains(result.Reason, "stays used") || len(runner.closes) != 0 {
				t.Fatalf("Apply refusal = %+v, closes=%v", result, runner.closes)
			}
			if _, err := os.Stat(filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")); !os.IsNotExist(err) {
				t.Fatalf("Apply refusal left fleet: %v", err)
			}
			for _, name := range append([]string{".amq"}, teamDeclarationPaths...) {
				if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Fatalf("Apply refusal left %s: %v", name, err)
				}
			}
			saved, found, err := f.store.LookupOwnerAction(q)
			if err != nil || !found || saved.State != teamRefused || !saved.Terminal {
				t.Fatalf("Apply refusal reservation = %+v, found=%t, error=%v", saved, found, err)
			}
		})
	}
	for _, mode := range []string{mode} {
		if mode != "uncertain_result" && mode != "error_with_result" && mode != "ended_program" {
			continue
		}
		matched++
		t.Run(mode, func(t *testing.T) {
			f, q, request, operations := realTeamRecoveryFixture(t)
			operations.apply = func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
				result := launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
					SubjectDigest: request.SubjectDigest, Backend: "tmux", Outcome: "indeterminate", Disposition: launchapi.MutationDispositionUncertainV1}
				if mode == "error_with_result" {
					return result, errors.New("the Apply result was lost")
				}
				if mode == "ended_program" {
					result.Outcome, result.Disposition = "action_required", launchapi.MutationDispositionCommittedV1
					result.FailureDetail = "execution_unconfirmed: seat fleet-1: the program in pane %2 ended with exit status 3; last lines: cannot read /srv/example/config | run login"
				}
				return result, nil
			}
			runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
			operations.closeRunner = runner
			result, _ := callTeamCreate(t, f, q, operations)
			if !result.Indeterminate || result.Outcome == "launch undone" || len(runner.closes) != 0 {
				t.Fatalf("uncertain Apply was rolled back: %+v, closes=%v", result, runner.closes)
			}
			if mode == "ended_program" {
				want := "execution_unconfirmed: seat fleet-1: the program in pane %2 ended with exit status 3; last lines: cannot read <path> | run login; to start again, exit each agent of session " + request.Name + " in its terminal, then run in the project of the base queue " +
					board.Quote([]string{"amq", "launch", "close", "--root", filepath.Join(f.base, request.Name), "--stop"}) + " and then " +
					board.Quote([]string{"amq", "session", "remove", "--root", f.base, request.Name}) + " and then the same amq team new command with --name " + request.Name
				if !strings.HasSuffix(result.Reason, want) || !strings.HasSuffix(result.LogCause, teamCreateLogCause(nil, want)) {
					t.Errorf("reason = %q, log cause = %q, want both to end with %q", result.Reason, result.LogCause, want)
				}
			}
			if _, err := os.Stat(filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")); err != nil {
				t.Fatalf("uncertain Apply removed fleet: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.projects["example"], ".amqrc")); err != nil {
				t.Fatalf("uncertain Apply removed declarations: %v", err)
			}
			saved, found, err := f.store.LookupOwnerAction(q)
			if err != nil || !found || saved.State != teamLaunchApplying || saved.Terminal {
				t.Fatalf("uncertain Apply reservation = %+v, found=%t, error=%v", saved, found, err)
			}
		})
	}
	if matched != 1 {
		t.Fatalf("rollback selector %q matched %d rows", mode, matched)
	}
}

func TestTeamCreateCompensationKeepsChangedFleet(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	operations = teamOperationsWithoutRealLead(t, f, request, operations)
	runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
	operations.closeRunner = runner
	fleet := filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")
	inner := operations.apply
	operations.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applied, err := inner(ctx, request)
		if writeErr := os.WriteFile(fleet, []byte("{\"owner\":\"edited\"}\n"), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		return applied, err
	}
	result, _ := callTeamCreate(t, f, q, operations)
	data, err := os.ReadFile(fleet)
	if err != nil || !strings.Contains(string(data), "edited") || result.Outcome == "launch undone" || !result.Indeterminate {
		t.Fatalf("changed fleet was removed or undo claimed: %+v, fleet=%q, error=%v", result, data, err)
	}
}

func TestTeamCreateRosterReadErrorDoesNotCompensate(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
	operations.closeRunner = runner
	operations.beforeMission = func() {
		if err := os.WriteFile(filepath.Join(f.base, request.Name, "meta", "config.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, _ := callTeamCreate(t, f, q, operations)
	if len(runner.closes) != 0 || result.Outcome == "launch undone" || !result.Indeterminate {
		t.Fatalf("roster read error triggered compensation: %+v, closes=%v", result, runner.closes)
	}
}

func TestTeamCreateCompensationNeverClosesAnotherGeneration(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	operations = teamOperationsWithoutRealLead(t, f, request, operations)
	runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1", crashAfter: true}
	operations.closeRunner = runner
	_, panicked := callTeamCreate(t, f, q, operations)
	if panicked == nil {
		t.Fatal("fixture did not crash after close")
	}
	runner.live = "generation-2"
	fleet := filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")
	result, _ := callTeamCreate(t, f, q, operations)
	data, err := os.ReadFile(fleet)
	if err != nil || len(data) == 0 || !result.Indeterminate {
		t.Fatalf("replacement generation lost fleet or error: %+v, fleet=%q, error=%v", result, data, err)
	}
	for _, generation := range runner.closes {
		if generation == "generation-2" {
			t.Fatalf("compensation closed a different generation: %v", runner.closes)
		}
	}
}

func TestTeamCreateCompensationCrashAfterCloseResumesExactlyOnce(t *testing.T) {
	testTeamCreateCompensationCrashResumesExactlyOnce(t, "after-close")
}
func TestTeamCreateCompensationCrashMidRollbackAMQRCResumesExactlyOnce(t *testing.T) {
	testTeamCreateCompensationCrashResumesExactlyOnce(t, "mid-rollback-amqrc")
}
func TestTeamCreateCompensationCrashMidRollbackDirResumesExactlyOnce(t *testing.T) {
	testTeamCreateCompensationCrashResumesExactlyOnce(t, "mid-rollback-dir")
}
func testTeamCreateCompensationCrashResumesExactlyOnce(t *testing.T, point string) {
	if !slices.Contains([]string{"after-close", "mid-rollback-amqrc", "mid-rollback-dir"}, point) {
		t.Fatalf("unknown compensation crash point %q", point)
	}
	for _, point := range []string{point} {
		t.Run(point, func(t *testing.T) {
			f, q, request, operations := realTeamRecoveryFixture(t)
			operations = teamOperationsWithoutRealLead(t, f, request, operations)
			runner := &teamCompensationRunner{t: t, session: request.Name, live: "generation-1"}
			operations.closeRunner = runner
			switch point {
			case "after-close":
				runner.crashAfter = true
			case "mid-rollback-amqrc", "mid-rollback-dir":
				target := ".amqrc"
				if point == "mid-rollback-dir" {
					target = ".amq"
				}
				fired := false
				teamRollbackBeforeDelete = func(path string) {
					if path == target && !fired {
						fired = true
						panic("injected crash during declaration rollback")
					}
				}
				t.Cleanup(func() { teamRollbackBeforeDelete = nil })
			}
			_, panicked := callTeamCreate(t, f, q, operations)
			if panicked == nil {
				t.Fatalf("fixture did not crash at %s", point)
			}
			teamRollbackBeforeDelete = nil
			result, _ := callTeamCreate(t, f, q, operations)
			if len(runner.closes) != 1 || result.Outcome != "launch undone" || result.Indeterminate {
				t.Fatalf("compensation did not resume exactly once: %+v, closes=%v", result, runner.closes)
			}
			replayed, _ := callTeamCreate(t, f, q, operations)
			if !replayed.Replayed || len(runner.closes) != 1 {
				t.Fatalf("terminal replay repeated close: %+v, closes=%v", replayed, runner.closes)
			}
		})
	}
}

func TestTeamCreateRollsBackRefusedApplyError(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "error")
}
func TestTeamCreateRollsBackRefusedApplyNotApplied(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "not_applied")
}
func TestTeamCreateRollsBackRefusedApplySubjectChanged(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "subject_changed")
}
func TestTeamCreateRollsBackRefusedApplyEmptyIdentity(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "empty_identity")
}
func TestTeamCreateRollsBackRefusedApplyUncertainResult(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "uncertain_result")
}
func TestTeamCreateRollsBackRefusedApplyErrorWithResult(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "error_with_result")
}

// Review finding of PR 2979: team new dropped the cause of a seat whose program
// ended at once.
func TestTeamCreateShowsWhyLaunchWasNotConfirmed(t *testing.T) {
	testTeamCreateRollsBackRefusedApply(t, "ended_program")
}
