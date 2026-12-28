package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func declaredLaunchRecord(t *testing.T, project, session string, closed bool) string {
	t.Helper()
	base := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envBaseRoot, base)
	for _, path := range []string{base, filepath.Join(base, session)} {
		configPath := filepath.Join(path, "meta", "config.json")
		if _, err := os.ReadFile(configPath); errors.Is(err, fs.ErrNotExist) {
			if err := config.WriteConfig(configPath, config.Config{Version: 1, Agents: []string{"claude"}}, false); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	repo := filepath.Join(project, "repository")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := team.NewRecord(team.Record{
		Schema: team.SchemaVersion, Name: session, Session: session, Repo: repo, State: "open", Origin: team.OriginDeclared,
		CreatedUTC: "2026-12-09T20:00:00Z",
		Lead:       team.Seat{Handle: "director", Program: "claude", Model: "lead-model", Worktree: repo},
		Coders:     []team.Seat{{Handle: "writer", Program: "claude", Model: "coder-model", Worktree: repo}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	if closed {
		if _, err := team.CloseDeclaredRecord(base, session); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

func declaredRequest(project string) launchapi.PrepareRequestV1 {
	return launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{
			ProjectRoot: project, SessionRoot: filepath.Join(project, defaultCoopRoot, "collab"), Session: "collab",
		},
		Launcher: "commands",
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "operator", Runnable: false,
		}}},
	}
}

func declaredLaunchSnapshot(t *testing.T, project, state string) string {
	t.Helper()
	entries := []string{"project"}
	entries = append(entries, snapshotTree(t, project)...)
	entries = append(entries, "state")
	entries = append(entries, snapshotTree(t, state)...)
	return strings.Join(entries, "\n")
}

func TestDeclaredRecordStopsLegacyLaunchBeforePlanning(t *testing.T) {
	for _, test := range []struct {
		name   string
		closed bool
		adopt  bool
	}{
		{name: "open declaration"},
		{name: "closed declaration", closed: true},
		{name: "conversation adoption", adopt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, state := launchCLIFixture(t, "collab")
			if test.adopt {
				data, err := os.ReadFile(setupConfigPath)
				if err != nil {
					t.Fatal(err)
				}
				configuration, err := launch.ParseProjectConfig(setupConfigPath, data)
				if err != nil {
					t.Fatal(err)
				}
				configuration.Agents[0].AdoptConversation = "123e4567-e89b-42d3-a456-426614174000"
				data, err = launch.MarshalProjectConfig(configuration)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(setupConfigPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			declaredLaunchRecord(t, project, "collab", test.closed)
			previousAdapters := launchAdapters
			calls := 0
			launchAdapters = func(configuration launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				calls++
				return previousAdapters(configuration)
			}
			before := declaredLaunchSnapshot(t, project, state)
			root := filepath.Join(project, defaultCoopRoot, "collab")
			stdout, _, err := captureEnvOutput(t, func() error {
				return runLaunchEngine([]string{"--root", root, "--json"})
			})
			want := "session collab has a declared team record; close it with " + newWakeRemedy("amq", "team", "close", "--root", filepath.Join(project, defaultCoopRoot), "collab").String() + " or launch into a new session"
			if test.closed {
				want = "session collab has a closed declared team record; launch into a new session"
			}
			if GetExitCode(err) != ExitActionRequired || err == nil || err.Error() != want {
				t.Fatalf("declared launch error = %v, code=%d, stdout=%s\nwant %q", err, GetExitCode(err), stdout, want)
			}
			if calls != 0 {
				t.Fatalf("declared launch reached adapter setup %d times", calls)
			}
			if after := declaredLaunchSnapshot(t, project, state); after != before {
				t.Fatalf("declared launch changed the project tree\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestBaseReservationStopsResumeDryRunAndPublicPrepare(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	basePath := filepath.Join(project, defaultCoopRoot)
	t.Setenv(envBaseRoot, basePath)
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteDeclaredReservation(base, "collab"); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	before := declaredLaunchSnapshot(t, project, state)
	request := declaredRequest(project)
	for _, test := range []struct {
		name string
		run  func() error
	}{
		{name: "resume dry run", run: func() error {
			_, _, err := captureEnvOutput(t, func() error {
				return runLaunchEngine([]string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
			})
			return err
		}},
		{name: "public prepare", run: func() error {
			_, _, err := captureEnvOutput(t, func() error { return runPublicPrepareThenApply(t.Context(), request, true) })
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.run()
			want := "session collab has a declared team name reservation; launch into a new session"
			if GetExitCode(err) != ExitActionRequired || err == nil || err.Error() != want {
				t.Fatalf("base reservation error = %v, code=%d", err, GetExitCode(err))
			}
		})
	}
	if after := declaredLaunchSnapshot(t, project, state); after != before {
		t.Fatalf("base reservation changed the project tree\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestDeclaredRecordStopsPublicPrepareAndApply(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	request := declaredRequest(project)
	prepared, err := launchapi.Prepare(context.Background(), request)
	if err != nil || prepared.Outcome != launchapi.PrepareOutcomeReady || len(prepared.RequiredActions) != 0 {
		t.Fatalf("initial public prepare = %+v, error=%v", prepared, err)
	}
	declaredLaunchRecord(t, project, "collab", false)
	before := declaredLaunchSnapshot(t, project, state)
	stdout, _, err := captureEnvOutput(t, func() error { return runPublicPrepareThenApply(t.Context(), request, true) })
	want := "session collab has a declared team record; close it with " + newWakeRemedy("amq", "team", "close", "--root", filepath.Join(project, defaultCoopRoot), "collab").String() + " or launch into a new session"
	if GetExitCode(err) != ExitActionRequired || err == nil || err.Error() != want {
		t.Fatalf("public prepare error = %v, code=%d, stdout=%s", err, GetExitCode(err), stdout)
	}
	apply := launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	}
	data, err := json.Marshal(apply)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", path, "--json"}) })
	if GetExitCode(err) != ExitActionRequired || err == nil || err.Error() != want {
		t.Fatalf("public apply error = %v, code=%d, stdout=%s", err, GetExitCode(err), stdout)
	}
	if after := declaredLaunchSnapshot(t, project, state); after != before {
		t.Fatalf("declared public launch changed the project tree\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestClosedDeclarationWithoutChildStopsPublicApply(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	request := declaredRequest(project)
	prepared, err := launchapi.Prepare(context.Background(), request)
	if err != nil || prepared.Outcome != launchapi.PrepareOutcomeReady {
		t.Fatalf("prepare before declaration = %+v, %v", prepared, err)
	}
	declaredLaunchRecord(t, project, "collab", true)
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	if err := os.RemoveAll(sessionRoot); err != nil {
		t.Fatal(err)
	}
	result, err := launchapi.Apply(context.Background(), launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	})
	if err != nil || result.Outcome != "action_required" || result.ReasonCode != "session_declared" {
		t.Fatalf("Apply with reserved absent child = %+v, %v", result, err)
	}
	if _, err := os.Stat(sessionRoot); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Apply published a replacement child: %v", err)
	}
	if err := fsq.EnsureRootDirs(sessionRoot); err != nil {
		t.Fatal(err)
	}
	result, err = launchapi.Apply(context.Background(), launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	})
	if err != nil || result.Outcome != "action_required" || result.ReasonCode != "session_declared" {
		t.Fatalf("Apply with a recreated child = %+v, %v", result, err)
	}
	reservation := filepath.Join(project, defaultCoopRoot, launch.DeclaredReservationPath("collab"))
	if err := os.WriteFile(reservation, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = launchapi.Apply(context.Background(), launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	})
	if err != nil || result.ReasonCode != "session_declared" || result.FailureDetail != "session collab is reserved by a declared team; launch into a new session" {
		t.Fatalf("Apply with a corrupt reservation = %+v, %v", result, err)
	}
}

func TestUnreadableRecordStopsLaunchBeforePlanning(t *testing.T) {
	project, state := launchCLIFixture(t, "collab")
	base := declaredLaunchRecord(t, project, "collab", false)
	path := filepath.Join(base, "extensions", "amq-team", "teams", "collab.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousAdapters := launchAdapters
	calls := 0
	launchAdapters = func(configuration launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		calls++
		return previousAdapters(configuration)
	}
	before := declaredLaunchSnapshot(t, project, state)
	_, _, err := captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--root", filepath.Join(base, "collab"), "--json"})
	})
	if GetExitCode(err) != ExitActionRequired || err == nil || !strings.Contains(err.Error(), "cannot verify the team record for session collab") {
		t.Fatalf("unreadable launch error = %v, code=%d", err, GetExitCode(err))
	}
	if calls != 0 {
		t.Fatalf("unreadable record reached adapter setup %d times", calls)
	}
	if after := declaredLaunchSnapshot(t, project, state); after != before {
		t.Fatalf("unreadable record changed launch state\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestBaseReservationStopsAliasDryRun(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	basePath := filepath.Join(project, defaultCoopRoot)
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteDeclaredReservation(base, "collab"); err != nil {
		t.Fatal(err)
	}
	if err := base.Close(); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(basePath, "alias")
	if err := os.Symlink("collab", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runLaunchEngine([]string{"--root", alias, "--dry-run", "--json"})
	})
	want := "session collab has a declared team name reservation; launch into a new session"
	if GetExitCode(err) != ExitActionRequired || err == nil || err.Error() != want {
		t.Fatalf("alias dry run = %v, code=%d", err, GetExitCode(err))
	}
	if err := guardDeclaredTeamLaunch(basePath, "beta"); err != nil {
		t.Fatalf("ordinary session preflight = %v", err)
	}
}
