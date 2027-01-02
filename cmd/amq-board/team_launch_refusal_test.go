package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type teamLaunchAnswerFixture struct {
	env     board.Env
	store   board.Store
	request board.TeamLaunchRequest
	record  board.OwnerActionRecord
	q       board.AnswerRequest
	calls   *int
}

func newTeamLaunchAnswerFixture(t *testing.T, f teamCreateTestEnv, session string, serial int, option string) teamLaunchAnswerFixture {
	t.Helper()
	request := board.TeamLaunchRequest{
		ProjectRoot: f.project, Session: session, OnLive: launch.OnLiveKeep,
		TrustDigest: "sha256:" + strings.Repeat("a", 64), Question: "full trust text", AMQPath: "/canonical/amq",
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := f.answer
	answer.Action = board.ActionTeamLaunch
	answer.ActionID = fmt.Sprintf("A-%08x-%012x", f.env.Now().Unix()/60, serial)
	answer.Expect = ""
	answer.Payload = string(payload)
	requester := board.TeamRequester{Handle: "claude", Root: f.base, RootID: f.store.BaseRootID}
	record, _, err := f.store.RequestTeamLaunch(answer, requester, request, f.env.Now().Add(30*time.Second), f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	q := answer
	q.Payload = ""
	q.Item, q.Option, q.Expect = q.ActionID, option, request.TrustDigest
	q.SetSignoffDeadline(f.env.Now().Add(time.Minute))
	digest, err := f.store.TeamLaunchSignoffDigest(q, f.store.BaseRootID, f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	q.SetSignoffProof(digest, "credential-one")

	oldExecutable, oldRun := teamLaunchAMQExecutable, runTeamLaunchCommand
	t.Cleanup(func() { teamLaunchAMQExecutable, runTeamLaunchCommand = oldExecutable, oldRun })
	teamLaunchAMQExecutable = func(board.Env) (string, error) { return request.AMQPath, nil }
	calls := new(int)
	runTeamLaunchCommand = func(_ context.Context, _ board.Env, _ string, _ []string) ([]byte, error) {
		*calls++
		return json.Marshal(launch.ReconcileResult{AggregateCode: 0, Outcome: launch.OutcomeCreated, SemanticDigest: request.TrustDigest})
	}
	return teamLaunchAnswerFixture{env: f.env, store: f.store, request: request, record: record, q: q, calls: calls}
}

func TestTeamLaunchAnswerRefusalsAndIndeterminateOutcomes(t *testing.T) {
	t.Run("decline starts nothing", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestDecline)
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if !result.OK || result.Outcome != "declined" || *fixture.calls != 0 {
			t.Fatalf("result = %+v, calls = %d", result, *fixture.calls)
		}
	})

	t.Run("expired signed answer starts nothing", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		fixture.env.Now = func() time.Time { return fixture.record.TeamRequest.ExpiresAt.Add(time.Second) }
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if !result.OK || result.Outcome != "expired" || *fixture.calls != 0 {
			t.Fatalf("result = %+v, calls = %d", result, *fixture.calls)
		}
	})

	t.Run("executable mismatch names both paths", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		teamLaunchAMQExecutable = func(board.Env) (string, error) { return "/other/amq", nil }
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if result.OK || *fixture.calls != 0 || !strings.Contains(result.Reason, fixture.request.AMQPath) || !strings.Contains(result.Reason, "/other/amq") {
			t.Fatalf("result = %+v, calls = %d", result, *fixture.calls)
		}
	})

	t.Run("signature for another session refuses", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		alpha := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		beta := newTeamLaunchAnswerFixture(t, f, "beta", 2, board.TeamRequestApprove)
		digest, credential := alpha.q.SignoffProof()
		beta.q.SetSignoffProof(digest, credential)
		result := submitTeamLaunchAnswer(context.Background(), beta.store, beta.env, beta.q)
		if result.OK || *beta.calls != 0 {
			t.Fatalf("result = %+v, calls = %d", result, *beta.calls)
		}
	})

	t.Run("changed digest is terminal without a retry", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		runTeamLaunchCommand = func(_ context.Context, _ board.Env, _ string, _ []string) ([]byte, error) {
			*fixture.calls++
			return json.Marshal(launch.ReconcileResult{AggregateCode: 6, Reason: "untrusted_config_digest"})
		}
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		replay := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if !result.OK || result.Outcome != "changed" || !replay.Replayed || *fixture.calls != 1 {
			t.Fatalf("result = %+v, replay = %+v, calls = %d", result, replay, *fixture.calls)
		}
	})

	t.Run("unreadable output stays indeterminate", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		runTeamLaunchCommand = func(_ context.Context, _ board.Env, _ string, _ []string) ([]byte, error) {
			*fixture.calls++
			return []byte("{"), nil
		}
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		replay := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if !result.Indeterminate || result.Outcome != "indeterminate" || !replay.Replayed || *fixture.calls != 1 {
			t.Fatalf("result = %+v, replay = %+v, calls = %d", result, replay, *fixture.calls)
		}
	})

	t.Run("committed starting state cannot execute twice", func(t *testing.T) {
		f := newTeamCreateTestEnvWithMode(t, "")
		fixture := newTeamLaunchAnswerFixture(t, f, "alpha", 1, board.TeamRequestApprove)
		fixture.q.Payload = string(fixture.record.Payload)
		starting := board.AnswerResult{ActionID: fixture.q.ActionID, Session: fixture.request.Session, Outcome: "starting"}
		if err := fixture.store.CommitOwnerAction(fixture.q, board.OwnerActionPending, teamLaunchStarting, starting, fixture.record.Payload, false); err != nil {
			t.Fatal(err)
		}
		fixture.q.Payload = ""
		result := submitTeamLaunchAnswer(context.Background(), fixture.store, fixture.env, fixture.q)
		if result.OK || !result.Indeterminate || *fixture.calls != 0 {
			t.Fatalf("result = %+v, calls = %d", result, *fixture.calls)
		}
	})
}
