package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestOwnerDispatchRefusalReportsValidatorSubprocessFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake validator")
	}
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	dir := t.TempDir()
	exe := filepath.Join(dir, "amq")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf 'validator exploded\\n' >&2\nexit 23\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := execRunner{amqExe: exe}
	runner.amqValidate = func(ctx context.Context) error {
		_, err := runner.Run(ctx, dir, []string{"amq", "env"})
		return err
	}
	reason := ownerDispatchRefusal(t.Context(), runner, func(context.Context) bool { return true })
	if reason != "AMQ validation command failed" || strings.Contains(reason, "validator exploded") {
		t.Fatalf("validator failure mapped to %q", reason)
	}
	if !strings.Contains(logs.String(), "validator exploded") {
		t.Fatalf("private validation log lost the diagnostic: %q", logs.String())
	}
	runner.amqValidate = func(context.Context) error { return errAMQContextChanged }
	if reason := ownerDispatchRefusal(t.Context(), runner, func(context.Context) bool { return true }); reason != "owner mailbox identity changed" {
		t.Fatalf("real identity mismatch mapped to %q", reason)
	}
	runner.amqValidate = func(context.Context) error { return errors.New("") }
	if reason := ownerDispatchRefusal(t.Context(), runner, func(context.Context) bool { return true }); reason != "AMQ validation command failed" {
		t.Fatalf("empty validator failure mapped to %q", reason)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if reason := ownerValidationRefusal(ctx, ctx.Err()); reason != "request ended before dispatch" {
		t.Fatalf("cancelled validation mapped to %q", reason)
	}
	deadline, stop := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer stop()
	if reason := ownerValidationRefusal(deadline, deadline.Err()); reason != "AMQ validation timed out" {
		t.Fatalf("deadline validation mapped to %q", reason)
	}
}

func TestSubmitOwnerLaunchRefusesLiveUnboundSessionBeforeRunner(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "single_launch_worker", func(f *answerFixture) { f.useAMQRead = true })
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Input.Results {
		result := &state.Input.Results[i]
		if result.Name != "amq" || result.Result.AMQ == nil {
			continue
		}
		context := result.Result.AMQ
		for i := range context.Sessions {
			if context.Sessions[i].Name == "source" {
				context.Sessions[i].Agents = []string{"user", "worker"}
				context.Sessions[i].Close = &board.LaunchCloseState{Outcome: "already_closed", Binding: "absent"}
			}
		}
		for i := range result.Result.Roster {
			if result.Result.Roster[i].Session == "source" && result.Result.Roster[i].Handle == "worker" {
				result.Result.Roster[i].PresenceSource = "notifier_live"
				result.Result.Roster[i].PresenceStatus = "active"
			}
		}
		context.Conversations = []board.Conversation{{Session: "source", Handle: "worker", ID: "saved-worker", State: "ready", Source: "launch"}}
	}
	q := ownerLaunchTestQuestion(board.ActionResumeSession, "A-000000000021", "")
	q.Session = "source"
	marker := filepath.Join(t.TempDir(), "resume-executed")
	runner := f.env.Run.(execRunner)
	runner.amqExe = recordingLaunchCLI(t, runner.amqExe, marker)
	f.env.Run = runner
	result := submitOwnerLaunch(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return true })
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("live unbound session executed resume: %v", err)
	}
	if !strings.Contains(result.Reason, "managed launch") || result.Indeterminate {
		t.Fatalf("live unbound resume preflight = %+v", result)
	}
}

func recordingLaunchCLI(t *testing.T, realCLI, marker string) string {
	t.Helper()
	dir := t.TempDir()
	source := fmt.Sprintf(`package main
import (
 "fmt"
 "os"
 "os/exec"
)
func main() {
 if len(os.Args) >= 3 && os.Args[1] == "session" && os.Args[2] == "list" {
  fmt.Print(%q)
  return
 }
 if len(os.Args) >= 3 && os.Args[1] == "session" && os.Args[2] == "resume" {
  if err := os.WriteFile(%q, []byte("called"), 0600); err != nil { panic(err) }
  fmt.Print(%q)
  return
 }
 cmd := exec.Command(%q, os.Args[1:]...)
 cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
 if err := cmd.Run(); err != nil {
  if ee, ok := err.(*exec.ExitError); ok { os.Exit(ee.ExitCode()) }
  panic(err)
 }
}
`, `{"sessions":[{"name":"source","kind":"canonical","agents":["user","worker"],"conversations":[{"handle":"worker","id":"saved-worker","state":"ready","source":"launch"}]}]}`, marker, `{"session":"source","outcome":"created","aggregate_code":0,"agents":[{"code":0,"conversation_disposition":"resumed"}]}`, realCLI)
	sourcePath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(sourcePath, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(dir, "amq-recorder.exe")
	if err := testenv.BuildGoProgram(t.Context(), testenv.GoBuildOptions{
		Output: executable, Packages: []string{sourcePath},
	}); err != nil {
		t.Fatalf("build recording CLI: %v", err)
	}
	return executable
}

func TestSubmitOwnerLaunchChecksOwnerPrivilegesAndPinnedSession(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.useAMQRead = true })
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	base := ownerLaunchTestQuestion(board.ActionCloseSession, "A-0123456789ff", "")
	base.Session = "source"
	currentVersion := func(context.Context) bool { return true }
	allowed := submitOwnerLaunch(t.Context(), f.store, f.env, state, base, currentVersion)
	if allowed.Reason != "" || allowed.Indeterminate || allowed.Outcome != "already_closed" {
		t.Fatalf("real pinned close = %+v", allowed)
	}

	check := func(id string, mutate func(*board.Snapshot, *board.AnswerRequest, *board.Store), version func(context.Context) bool) board.AnswerResult {
		t.Helper()
		s, q, store := state, base, f.store
		q.ActionID = ownerSendTestID(id)
		mutate(&s, &q, &store)
		return submitOwnerLaunch(t.Context(), store, f.env, s, q, version)
	}
	if got := check("A-000000000001", func(_ *board.Snapshot, q *board.AnswerRequest, _ *board.Store) { q.Session = "missing" }, currentVersion); got.Reason != "session is not in the published project" {
		t.Fatalf("unpublished session = %+v", got)
	}
	if got := check("A-000000000002", func(_ *board.Snapshot, _ *board.AnswerRequest, _ *board.Store) {}, func(context.Context) bool { return false }); got.Reason != "owner mailbox identity changed" {
		t.Fatalf("changed AMQ = %+v", got)
	}
	if got := check("A-000000000003", func(s *board.Snapshot, _ *board.AnswerRequest, _ *board.Store) {
		s.Input.Results = append([]board.NamedResult(nil), s.Input.Results...)
		for i := range s.Input.Results {
			if s.Input.Results[i].Name == "amq" {
				s.Input.Results[i].Result.Status = board.StatusUnavailable
			}
		}
	}, currentVersion); !strings.Contains(got.Reason, "sources are unavailable") {
		t.Fatalf("unhealthy source = %+v", got)
	}

	config := filepath.Join(f.model.Dir, ".amq", board.ConfigFile)
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := check("A-000000000004", func(_ *board.Snapshot, _ *board.AnswerRequest, _ *board.Store) {}, currentVersion); !strings.Contains(got.Reason, "configuration") {
		t.Fatalf("unreadable configuration = %+v", got)
	}
	if err := os.WriteFile(config, []byte(`{"liveness_window":"1ns"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := check("A-000000000005", func(_ *board.Snapshot, _ *board.AnswerRequest, _ *board.Store) {}, currentVersion); !strings.Contains(got.Reason, "update first") {
		t.Fatalf("stale publication = %+v", got)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if got := check("A-000000000006", func(_ *board.Snapshot, _ *board.AnswerRequest, store *board.Store) { store.BaseRoot += "/different" }, currentVersion); got.Reason != "owner mailbox identity changed" {
		t.Fatalf("different owner root = %+v", got)
	}
	if got := check("A-000000000007", func(_ *board.Snapshot, q *board.AnswerRequest, _ *board.Store) { q.Action = board.ActionResumeSession }, currentVersion); !strings.Contains(got.Reason, "saved launch conversation") {
		t.Fatalf("missing saved conversations = %+v", got)
	}
}

func TestSubmitOwnerLaunchRefusesEndedRequest(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.useAMQRead = true })
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := ownerLaunchTestQuestion(board.ActionCloseSession, "A-000000000008", "")
	q.Session = "source"
	ctx, cancel := context.WithCancel(t.Context())
	got := submitOwnerLaunch(ctx, f.store, f.env, state, q, func(context.Context) bool { cancel(); return true })
	if got.Reason != "request ended before dispatch" {
		t.Fatalf("cancelled dispatch = %+v", got)
	}
}

func TestSubmitOwnerLaunchRefusesSeatPinnedAuthority(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.actor = "worker" })
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := ownerLaunchTestQuestion(board.ActionCloseSession, "A-0123456789fe", "")
	q.Session = "source"
	got := submitOwnerLaunch(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return true })
	if !strings.Contains(got.Reason, "browser answers are disabled") {
		t.Fatalf("seat-pinned authority = %+v", got)
	}
}
