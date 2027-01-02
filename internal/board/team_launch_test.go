package board

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTeamLaunchRequestSignoffProjectionAndReplay(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	request := TeamLaunchRequest{ProjectRoot: "/project", Session: "collab", OnLive: "keep", TrustDigest: digest,
		Question: "Full trust question\nclaude --resume exact\n", AMQPath: "/usr/local/bin/amq"}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	requester := TeamRequester{Handle: "coordinator", Session: "ops", Root: "/ops", RootID: "root-id"}
	q := AnswerRequest{Action: ActionTeamLaunch, ActionID: ownerSendStoreActionID("0123456789ab"), Payload: string(payload)}
	expires := now.Add(time.Hour)
	first, created, err := store.RequestTeamLaunch(q, requester, request, expires, now)
	if err != nil || !created {
		t.Fatalf("request: created=%v err=%v", created, err)
	}
	q.ActionID = ownerSendStoreActionID("ba9876543210")
	reused, created, err := store.RequestTeamLaunch(q, requester, request, expires.Add(time.Hour), now)
	if err != nil || created || reused.ActionID != first.ActionID || !reused.TeamRequest.ExpiresAt.Equal(expires) {
		t.Fatalf("reuse: record=%+v created=%v err=%v", reused, created, err)
	}
	signed := AnswerRequest{Action: ActionTeamLaunch, ActionID: first.ActionID, Item: first.ActionID, Option: TeamRequestApprove, Expect: digest}
	approveDigest, err := store.TeamLaunchSignoffDigest(signed, "base-root-id", now)
	if err != nil || approveDigest == "" {
		t.Fatalf("approval digest = %q, %v", approveDigest, err)
	}
	signed.Option = TeamRequestDecline
	declineDigest, err := store.TeamLaunchSignoffDigest(signed, "base-root-id", now)
	if err != nil || declineDigest == approveDigest {
		t.Fatalf("decline digest = %q, approve = %q, err = %v", declineDigest, approveDigest, err)
	}
	signed.Expect = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	if _, err := store.TeamLaunchSignoffDigest(signed, "base-root-id", now); err == nil {
		t.Fatal("a different plan digest was accepted")
	}
	signed.Expect, signed.Option = digest, TeamRequestApprove

	items, _, err := teamRequestInbox(Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, now)
	if err != nil || len(items) != 1 || items[0].Body != request.Question || len(items[0].Options) != 2 {
		t.Fatalf("pending projection = %+v, err = %v", items, err)
	}
	page := buildInboxItem(items[0], now)
	if page.AnswerAction != ActionTeamLaunch || page.QuestionDigest != digest || page.TeamRequestJSON == "" {
		t.Fatalf("page projection = %+v", page)
	}

	journal := AnswerRequest{Action: ActionTeamLaunch, ActionID: first.ActionID, Payload: string(payload)}
	if err := store.CommitOwnerAction(journal, OwnerActionPending, "team_launch_starting", AnswerResult{}, first.Payload, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TeamLaunchSignoffDigest(signed, "base-root-id", now); err == nil {
		t.Fatal("a starting launch accepted another approval")
	}
	result := AnswerResult{ActionID: first.ActionID, Outcome: "Started", OK: true}
	if err := store.CommitOwnerAction(journal, "team_launch_starting", "team_launch_started", result, first.Payload, true); err != nil {
		t.Fatal(err)
	}
	saved, found, err := store.ReadOwnerAction(first.ActionID)
	if err != nil || !found {
		t.Fatalf("read terminal launch: found=%v err=%v", found, err)
	}
	replay := store.TeamLaunchReplay(signed, saved)
	if !replay.Replayed || replay.Outcome != "Started" || replay.Session != request.Session {
		t.Fatalf("replay = %+v", replay)
	}
}
