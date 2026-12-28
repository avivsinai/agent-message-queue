package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t *testing.T, states ...string) {
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			f, q, request, _ := realTeamRecoveryFixture(t)
			record := team.Record{
				Schema: team.SchemaVersion, Name: request.Name, Repo: f.projects["example"], Session: request.Name, State: "open",
				SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: "2026-12-09T20:00:00Z",
				Lead:   team.Seat{Handle: request.Name + "-lead", Program: "claude", Model: "old-model", Worktree: f.projects["example"]},
				Coders: []team.Seat{},
			}
			if err := team.EnsureRecord(f.base, record); err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(f.base, "extensions", "amq-team", "teams", request.Name+".json")
			switch state {
			case "closed":
				record.State, record.ClosedUTC = "closed", "2026-12-09T21:00:00Z"
				data, err := json.MarshalIndent(record, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(recordPath, append(data, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "extra-field":
				if err := os.WriteFile(recordPath, []byte(`{"schema":1,"name":"recovery-team","repo":"/x","session":"recovery-team","state":"open","lead":{"handle":"recovery-team-lead","program":"claude","worktree":"/x"},"coders":[],"created_utc":"2026-01-01T00:00:00Z","future":1}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "other-schema":
				if err := os.WriteFile(recordPath, []byte(`{"schema":99,"name":"recovery-team"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := os.WriteFile(recordPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Remove(recordPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(recordPath, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var before []byte
			if state != "directory" {
				var err error
				before, err = os.ReadFile(recordPath)
				if err != nil {
					t.Fatal(err)
				}
			}
			applyCalls := 0
			operations := newTeamTestOperations(t, f.base, false, &applyCalls)
			missionCalls := 0
			operations.exec = func(ctx context.Context, env board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
				missionCalls++
				return execPinnedOwnerAMQ(ctx, env, dir, argv, stdin)
			}
			want := "already used by"
			if state == "closed" {
				want = "team " + request.Name + " has ended and its name stays reserved; choose another name"
			}
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
			if result.Indeterminate || !strings.Contains(result.Reason, want) || result.ID != "" {
				t.Fatalf("record collision result = %+v", result)
			}
			if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
				t.Fatalf("collision reserved an action: found=%t, error=%v", found, err)
			}
			if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
				t.Fatalf("collision created a session: %v", err)
			}
			for _, name := range append([]string{".amq"}, teamDeclarationPaths...) {
				if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Fatalf("collision created %s: %v", name, err)
				}
			}
			if state == "directory" {
				info, err := os.Stat(recordPath)
				if err != nil || !info.IsDir() {
					t.Fatalf("collision replaced the record directory: %v", err)
				}
			} else if after, err := os.ReadFile(recordPath); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("collision rewrote the existing record: %v", err)
			}
			if applyCalls != 0 || missionCalls != 0 {
				t.Fatalf("collision launched or sent: apply=%d Mission=%d", applyCalls, missionCalls)
			}
		})
	}
}

func TestTeamCreateRefusesBaseReservationBeforeMutation(t *testing.T) {
	f, q, request, _ := realTeamRecoveryFixture(t)
	identity, err := fsq.SnapshotDeliveryRoot(f.base)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fsq.OpenDeliveryRoot(f.base, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteDeclaredReservation(base, request.Name); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	applyCalls := 0
	operations := newTeamTestOperations(t, f.base, false, &applyCalls)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	want := "session " + request.Name + " is reserved by a declared team; launch into a new session"
	if result.Indeterminate || result.Reason != want || result.ID != "" {
		t.Fatalf("base reservation result = %+v", result)
	}
	if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("base reservation reserved an action: found=%t, error=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
		t.Fatalf("base reservation created a session: %v", err)
	}
	if applyCalls != 0 {
		t.Fatalf("base reservation called Apply %d times", applyCalls)
	}
}

func TestTeamCreateRejectsWrongProjectRootBeforeReservation(t *testing.T) {
	// Each row proves that its refusal changes nothing, so all rows use one queue.
	f, q, request, operations := realTeamRecoveryFixture(t)
	writeTeamRecordForTest(t, f.base, f.projects["example"], "old-team", "closed")
	cfg, _ := loadConfig(f.env.Dir)
	repository, _ := teamRepository(cfg.Board.TeamRoots, request.Repository)
	for _, tc := range []struct {
		name     string
		declared func(base, project string) map[string]string
		refusal  teamProjectRootRefusal
	}{
		// The refusal named no next step for a project of another queue (issue #3093).
		{"another queue root", func(base, _ string) map[string]string { return map[string]string{"root": base} }, "the selected project .amqrc selects a different queue root; if this project no longer needs that queue, move the file to a backup with mv -i .amqrc .amqrc.bak in the project folder and run the same amq team new again, or choose another project root for this team"},
		// Found in the review of agent-message-queue-suiy: setup got a new text for
		// this file, and the board then named a missing launcher. The review of #2978
		// found that the first advice, to add the queue folder, was refused too, and
		// that the refusal of setup came first and named the session as the root.
		{"no queue root", func(string, string) map[string]string { return map[string]string{} }, "the selected project .amqrc names no queue root; choose another project root for this team, one that has no .amqrc"},
		// Review of agent-message-queue-lo9s: a file with another field is kept, and
		// the refusal named no next step.
		{"ended team beside another field", func(base, _ string) map[string]string {
			return map[string]string{"project": "example", "root": filepath.Join(base, "old-team")}
		}, `the selected project .amqrc still names the folder of the ended team old-team, and it is kept because it has other fields; at the end of its "root", change old-team to recovery-team, or choose another project root for this team`},
		// The same step with a relative root was refused again: setup needs the exact path.
		{"relative root of an ended team", func(base, project string) map[string]string {
			return map[string]string{"project": "example", "root": relativeRoot(t, project, filepath.Join(base, "old-team"))}
		}, `the selected project .amqrc still names the folder of the ended team old-team, and it is kept because it has other fields; at the end of its "root", change old-team to recovery-team and write the root as the exact absolute path of that session, or choose another project root for this team`},
		// Review of #2995: a slash at the end hid the ended team and this step.
		{"ended team with a slash at the end", func(base, _ string) map[string]string {
			return map[string]string{"project": "example", "root": filepath.Join(base, "old-team") + "/"}
		}, `the selected project .amqrc still names the folder of the ended team old-team, and it is kept because it has other fields; at the end of its "root", change old-team to recovery-team and write the root as the exact absolute path of that session, or choose another project root for this team`},
		{"new session with a relative root", func(base, project string) map[string]string {
			return map[string]string{"project": "example", "root": relativeRoot(t, project, filepath.Join(base, "recovery-team"))}
		}, `the selected project .amqrc selects the session recovery-team with a path that setup does not accept; write its "root" as the absolute path of that session, or choose another project root for this team`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declared, err := json.Marshal(tc.declared(f.base, repository.ProjectRoot))
			if err != nil {
				t.Fatal(err)
			}
			amqrc := filepath.Join(repository.ProjectRoot, ".amqrc")
			if err := os.WriteFile(amqrc, declared, 0o600); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
			if strings.Contains(logs.String(), filepath.Join(f.base, request.Name)) {
				t.Errorf("the refusal of setup names the new session as the root: %s", logs.String())
			}
			if result.Indeterminate || result.Reason != tc.refusal.Error() || result.LogCause != tc.refusal.Error() {
				t.Fatalf("wrong project root refusal = %+v", result)
			}
			if strings.Contains(result.Reason, repository.ProjectRoot) || strings.Contains(result.Reason, "/") {
				t.Fatalf("wrong project root refusal leaked a command path: %q", result.Reason)
			}
			if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
				t.Fatalf("refused action was reserved: found=%t, error=%v", found, err)
			}
			if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
				t.Fatalf("refused preflight created a session: %v", err)
			}
			after, err := os.ReadFile(amqrc)
			if err != nil || string(after) != string(declared) {
				t.Fatalf("project root declaration changed: %s, error=%v", after, err)
			}
		})
	}
}

func relativeRoot(t *testing.T, project, root string) string {
	t.Helper()
	relative, err := filepath.Rel(project, root)
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

func TestTeamCreateRejectsUnavailableLauncherBeforeReservation(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	runner := f.env.Run.(execRunner)
	for index, entry := range runner.amqEnv {
		if strings.HasPrefix(entry, "PATH=") {
			runner.amqEnv[index] = "PATH=" + t.TempDir()
		}
	}
	f.env.Run = runner
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason == "" || (!strings.Contains(result.Reason, "managed launcher") && !strings.Contains(result.Reason, "tmux")) {
		t.Fatalf("unavailable launcher refusal = %+v", result)
	}
	if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("refused launcher action was reserved: found=%t, error=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
		t.Fatalf("unavailable-launcher preflight created a session: %v", err)
	}
}

func teamOperationsWithoutRealLead(t *testing.T, f teamRealCLIFixture, request board.TeamCreateRequest, operations teamCreateOperations) teamCreateOperations {
	t.Helper()
	realApply := operations.apply
	operations.apply = func(ctx context.Context, applyRequest launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applied, err := realApply(ctx, applyRequest)
		if err != nil {
			return applied, err
		}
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
		return applied, nil
	}
	return operations
}

func teamCloseFakeRunner(t *testing.T, session string) *ownerLaunchFakeRunner {
	t.Helper()
	prefix := "amq launch close --session " + session
	return &ownerLaunchFakeRunner{t: t, replies: map[string][]byte{
		prefix + " --dry-run --json":                    []byte(`{"schema":"amq/launch-close/v1","session":"` + session + `","generation":"generation-1","dry_run":true,"outcome":"would_close","exit_code":0}`),
		prefix + " --if-generation generation-1 --json": []byte(`{"schema":"amq/launch-close/v1","session":"` + session + `","dry_run":false,"outcome":"closed","exit_code":0}`),
	}}
}

func TestTeamCreateUndoesCommittedLaunchWhenRealChildLeadIsMissing(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	operations = teamOperationsWithoutRealLead(t, f, request, operations)
	closeRunner := teamCloseFakeRunner(t, request.Name)
	operations.closeRunner = closeRunner
	missionCalls := 0
	operations.exec = func(ctx context.Context, env board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		missionCalls++
		return execPinnedOwnerAMQ(ctx, env, dir, argv, stdin)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Outcome != "launch undone" || !strings.Contains(result.Reason, "launch undone: the team lead is absent") || missionCalls != 0 {
		t.Fatalf("missing child lead compensation = %+v, Mission calls=%d", result, missionCalls)
	}
	closePrefix := "amq launch close --session " + request.Name
	if closeRunner.count(closePrefix, "--dry-run", "--json") != 1 || closeRunner.count(closePrefix, "--if-generation", "generation-1", "--json") != 1 {
		t.Fatalf("close calls = %v", closeRunner.calls)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")); !os.IsNotExist(err) {
		t.Fatalf("fleet remains after compensation: %v", err)
	}
	for _, name := range append([]string{".amq"}, teamDeclarationPaths...) {
		if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Fatalf("compensation left %s: %v", name, err)
		}
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamRefused || !saved.Terminal {
		t.Fatalf("compensated reservation = %+v, found=%t, error=%v", saved, found, err)
	}
	records, err := team.List(f.base)
	if err != nil || len(records) != 0 {
		t.Fatalf("compensation wrote a Team record: %+v, error=%v", records, err)
	}
	replayed := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !replayed.Replayed || replayed.Outcome != "launch undone" || len(closeRunner.calls) != 2 || missionCalls != 0 {
		t.Fatalf("compensation replay = %+v, close calls=%v, Mission=%d", replayed, closeRunner.calls, missionCalls)
	}
}

func TestTeamCreateRetriesFailedLaunchUndo(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	operations = teamOperationsWithoutRealLead(t, f, request, operations)
	closeRunner := teamCloseFakeRunner(t, request.Name)
	closePrefix := "amq launch close --session " + request.Name
	closeRunner.errs = map[string]error{closePrefix + " --dry-run --json": errors.New("close preview unavailable")}
	operations.closeRunner = closeRunner
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !result.Indeterminate || !strings.Contains(result.Reason, "retry this action") || result.CheckThread == "" {
		t.Fatalf("failed compensation = %+v", result)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamCompensating || saved.Terminal {
		t.Fatalf("failed compensation reservation = %+v, found=%t, error=%v", saved, found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")); err != nil {
		t.Fatalf("failed close removed the fleet before cleanup: %v", err)
	}
	closeRunner.errs = nil
	hubConfig, err := config.LoadConfig(filepath.Join(f.base, "meta", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	hubConfig.Agents = append(hubConfig.Agents, "unrelated-seat")
	identity, err := fsq.SnapshotDeliveryRoot(f.base)
	if err != nil {
		t.Fatal(err)
	}
	hubRoot, err := fsq.OpenDeliveryRoot(f.base, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfigOn(hubRoot, hubConfig, true); err != nil {
		_ = hubRoot.Close()
		t.Fatal(err)
	}
	_ = hubRoot.Close()
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Outcome != "launch undone" || len(closeRunner.calls) != 3 {
		t.Fatalf("resumed compensation = %+v, close calls=%v", result, closeRunner.calls)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name, "extensions", "teams", "fleet.json")); !os.IsNotExist(err) {
		t.Fatalf("resumed compensation left the fleet: %v", err)
	}
}

func TestTeamCreateSavesSessionMutationBeforeCallingCLI(t *testing.T) {
	f, q, _, operations := realTeamRecoveryFixture(t)
	calls := 0
	operations.afterSessionCreate = func() {
		calls++
		panic("injected interruption after real session creation")
	}
	func() {
		defer func() {
			if got := recover(); got != "injected interruption after real session creation" {
				t.Fatalf("session interruption = %v", got)
			}
		}()
		_ = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	}()
	if calls != 1 {
		t.Fatalf("session interruption calls = %d", calls)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamSessionCreating || saved.Terminal {
		t.Fatalf("session mutation was not saved before the CLI boundary: %+v, found=%t, error=%v", saved, found, err)
	}
	// Review finding of PR 2994: the resume named no way out of this state.
	resumed := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !resumed.Indeterminate || calls != 1 || !strings.Contains(resumed.Reason, "the same amq team new command again") {
		t.Fatalf("resume = %+v, session creations = %d, want the way out", resumed, calls)
	}
}

func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationOpen(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "open")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationClosed(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "closed")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationCorrupt(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "corrupt")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationExtraField(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "extra-field")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationOtherSchema(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "other-schema")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationEmpty(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "empty")
}
func TestTeamCreateRefusesTeamRecordCollisionBeforeMutationDirectory(t *testing.T) {
	testTeamCreateRefusesTeamRecordCollisionBeforeMutation(t, "directory")
}
