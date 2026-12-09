package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestSubmitOwnerLaunchChecksOwnerPrivilegesAndPinnedSession(t *testing.T) {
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
	if got := check("A-000000000002", func(_ *board.Snapshot, _ *board.AnswerRequest, _ *board.Store) {}, func(context.Context) bool { return false }); got.Reason != "owner mailbox identity changed or request ended before dispatch" {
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

func TestSubmitOwnerLaunchRefusesSeatPinnedAuthority(t *testing.T) {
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
