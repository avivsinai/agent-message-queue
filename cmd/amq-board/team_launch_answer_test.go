package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestTeamLaunchApprovalRunsExactCommandOnce(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	request := board.TeamLaunchRequest{
		ProjectRoot: f.project, Session: "alpha", OnLive: launch.OnLiveKeep,
		TrustDigest: "sha256:" + strings.Repeat("a", 64), Question: "full trust text", AMQPath: "/canonical/amq",
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := f.answer
	answer.Action = board.ActionTeamLaunch
	answer.Expect = ""
	answer.Payload = string(payload)
	requester := board.TeamRequester{Handle: "claude", Root: f.base, RootID: f.store.BaseRootID}
	record, _, err := f.store.RequestTeamLaunch(answer, requester, request, f.env.Now().Add(time.Hour), f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	q := answer
	q.Payload = ""
	q.Item, q.Option, q.Expect = q.ActionID, board.TeamRequestApprove, request.TrustDigest
	q.SetSignoffDeadline(f.env.Now().Add(time.Minute))
	digest, err := f.store.TeamLaunchSignoffDigest(q, f.store.BaseRootID, f.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	q.SetSignoffProof(digest, "credential-one")

	oldExecutable, oldRun := teamLaunchAMQExecutable, runTeamLaunchCommand
	t.Cleanup(func() { teamLaunchAMQExecutable, runTeamLaunchCommand = oldExecutable, oldRun })
	teamLaunchAMQExecutable = func(board.Env) (string, error) { return request.AMQPath, nil }
	calls := 0
	var gotDir string
	var gotArgs []string
	runTeamLaunchCommand = func(_ context.Context, _ board.Env, dir string, args []string) ([]byte, error) {
		calls++
		gotDir = dir
		gotArgs = append([]string(nil), args...)
		return json.Marshal(launch.ReconcileResult{AggregateCode: 0, Outcome: launch.OutcomeCreated, SemanticDigest: request.TrustDigest})
	}
	result := submitTeamLaunchAnswer(context.Background(), f.store, f.env, q)
	if !result.OK || result.Outcome != "Started" || calls != 1 {
		t.Fatalf("approval = %+v, calls = %d", result, calls)
	}
	wantArgs := []string{"launch", "--session", "alpha", "--on-live", "keep", "--trust-digest", request.TrustDigest, "--json"}
	if gotDir != f.project || !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("command dir = %q, args = %v", gotDir, gotArgs)
	}
	replay := submitTeamLaunchAnswer(context.Background(), f.store, f.env, q)
	if !replay.OK || !replay.Replayed || replay.Outcome != "Started" || calls != 1 {
		t.Fatalf("replay = %+v, calls = %d", replay, calls)
	}
	saved, found, err := f.store.ReadOwnerAction(record.ActionID)
	if err != nil || !found || !saved.Terminal || saved.Result.Outcome != "Started" || saved.TeamRequest.NoticeID == "" {
		t.Fatalf("saved = %+v, found = %t, err = %v", saved, found, err)
	}
	notice, err := os.ReadFile(filepath.Join(f.evidence, "notice-count"))
	if err != nil || string(notice) != "1" {
		t.Fatalf("notice count = %q, %v", notice, err)
	}
}
