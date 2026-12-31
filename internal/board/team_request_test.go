package board

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestTeamCreateRequestReusesOnlyTheSameOpenRequesterAndPlan(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	request := TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: "Read the project.",
		Launcher: "ghostty", Seats: []TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: ownerSendStoreActionID("0123456789ab"), Payload: string(payload)}
	requester := TeamRequester{Handle: "coordinator", Session: "ops", Root: "/private/ops", RootID: "root-id"}
	expires := now.Add(24 * time.Hour)
	if _, _, err := store.RequestTeamCreate(q, requester, "sha256:"+string(make([]byte, 64)), expires, json.RawMessage(`{"version":2}`), now); err == nil {
		t.Fatal("invalid plan digest was accepted")
	}
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	first, created, err := store.RequestTeamCreate(q, requester, digest, expires, json.RawMessage(`{"version":2}`), now)
	if err != nil || !created {
		t.Fatalf("save request: created=%v err=%v", created, err)
	}
	q.ActionID = ownerSendStoreActionID("ba9876543210")
	second, created, err := store.RequestTeamCreate(q, requester, "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", expires.Add(time.Hour), json.RawMessage(`{"version":3}`), now)
	if err != nil || created || second.ActionID != first.ActionID || !second.TeamRequest.ExpiresAt.Equal(expires) || second.TeamRequest.PlanDigest != first.TeamRequest.PlanDigest {
		t.Fatalf("same open request was not reused: %+v created=%v err=%v", second, created, err)
	}
	if err := store.CommitOwnerAction(AnswerRequest{Action: ActionTeamCreate, ActionID: first.ActionID, Payload: string(payload)}, OwnerActionPending, "session-create", AnswerResult{}, first.Payload, false); err != nil {
		t.Fatal(err)
	}
	saved, found, err := store.ReadOwnerAction(first.ActionID)
	if err != nil || !found || saved.TeamRequest == nil || saved.TeamRequest.Request.Mission != request.Mission {
		t.Fatalf("creation journal lost request metadata: %+v found=%v err=%v", saved, found, err)
	}
	otherRequester := requester
	otherRequester.Handle = "other"
	third, created, err := store.RequestTeamCreate(q, otherRequester, first.TeamRequest.PlanDigest, expires, first.Payload, now)
	if err != nil || !created || third.ActionID == first.ActionID {
		t.Fatalf("another requester shared the request: %+v created=%v err=%v", third, created, err)
	}
	if _, _, err := store.WithdrawTeamRequest(third.ActionID, requester, now); err == nil {
		t.Fatal("another requester withdrew the request")
	}
	withdrawn, changed, err := store.WithdrawTeamRequest(third.ActionID, otherRequester, now)
	if err != nil || !changed || !withdrawn.Terminal || withdrawn.State != TeamRequestWithdrawn || withdrawn.Result.Outcome != TeamRequestWithdrawn {
		t.Fatalf("withdraw request: %+v changed=%v err=%v", withdrawn, changed, err)
	}
	if _, changed, err := store.WithdrawTeamRequest(third.ActionID, otherRequester, now); err != nil || changed {
		t.Fatalf("repeat withdrawal was not idempotent: changed=%v err=%v", changed, err)
	}
	q.ActionID = ownerSendStoreActionID("abcdabcdabcd")
	fourth, created, err := store.RequestTeamCreate(q, requester, first.TeamRequest.PlanDigest, expires.Add(time.Hour), first.Payload, expires.Add(time.Second))
	if err != nil || !created || fourth.ActionID == first.ActionID {
		t.Fatalf("expired request was renewed: %+v created=%v err=%v", fourth, created, err)
	}
}

func TestTeamRequestWithdrawalCannotOvertakeCreation(t *testing.T) {
	// Regression for the PR #3260 review: withdrawal must not overtake creation.
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	request := TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: "Read the project.",
		Launcher: "ghostty", Seats: []TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: ownerSendStoreActionID("0123456789ab"), Payload: string(payload)}
	requester := TeamRequester{Handle: "coordinator", Session: "ops", Root: "/private/ops", RootID: "root-id"}
	record, created, err := store.RequestTeamCreate(q, requester, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil || !created {
		t.Fatalf("save request: created=%v err=%v", created, err)
	}

	approvalStarted := make(chan struct{})
	finishApproval := make(chan struct{})
	approvalDone := make(chan error, 1)
	var creationCommit error
	go func() {
		approvalDone <- store.WithAnswerSnapshot(context.Background(), func(Snapshot) {
			close(approvalStarted)
			<-finishApproval
			// This is the journal transition immediately before amq session create.
			creationCommit = store.CommitOwnerAction(q, OwnerActionPending, "session-create", AnswerResult{}, record.Payload, false)
		})
	}()
	select {
	case <-approvalStarted:
	case err := <-approvalDone:
		t.Fatalf("approval lock failed before creation: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("approval did not acquire the answer lock")
	}

	type withdrawalResult struct {
		record  OwnerActionRecord
		changed bool
		err     error
	}
	withdrawalDone := make(chan withdrawalResult, 1)
	withdrawalStarted := make(chan struct{})
	go func() {
		close(withdrawalStarted)
		withdrawn, changed, err := store.WithdrawTeamRequest(q.ActionID, requester, now)
		withdrawalDone <- withdrawalResult{record: withdrawn, changed: changed, err: err}
	}()
	<-withdrawalStarted

	var early *withdrawalResult
	select {
	case result := <-withdrawalDone:
		early = &result
	case <-time.After(500 * time.Millisecond):
	}
	close(finishApproval)
	approvalErr := <-approvalDone
	if early != nil {
		t.Fatalf("withdrawal completed while creation held the answer lock: %+v; approval=%v commit=%v", *early, approvalErr, creationCommit)
	}
	if approvalErr != nil || creationCommit != nil {
		t.Fatalf("creation transition: approval=%v commit=%v", approvalErr, creationCommit)
	}

	var withdrawn withdrawalResult
	select {
	case withdrawn = <-withdrawalDone:
	case <-time.After(2 * time.Second):
		t.Fatal("withdrawal did not re-check the request after creation released the lock")
	}
	if withdrawn.err == nil || withdrawn.changed {
		t.Fatalf("withdrawal after creation started = %+v, want refusal", withdrawn)
	}
	saved, found, err := store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || saved.Terminal || saved.State != "session-create" {
		t.Fatalf("creation journal after refused withdrawal = %+v found=%v err=%v", saved, found, err)
	}
}

func TestTeamCreateConcurrentRepeatsShareOneOpenRequest(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	request := TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "alpha", Mission: "Read the project.",
		Launcher: "ghostty", Seats: []TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	requester := TeamRequester{Handle: "coordinator", Session: "ops", Root: "/private/ops", RootID: "root-id"}
	ids := []string{"0123456789ab", "1123456789ab", "2123456789ab", "3123456789ab", "4123456789ab", "5123456789ab", "6123456789ab", "7123456789ab"}
	type result struct {
		record  OwnerActionRecord
		created bool
		err     error
	}
	results := make(chan result, len(ids))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, suffix := range ids {
		wg.Add(1)
		go func(suffix string) {
			defer wg.Done()
			<-start
			q := AnswerRequest{Action: ActionTeamCreate, ActionID: ownerSendStoreActionID(suffix), Payload: string(payload)}
			record, created, err := store.RequestTeamCreate(q, requester, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
			results <- result{record: record, created: created, err: err}
		}(suffix)
	}
	close(start)
	wg.Wait()
	close(results)
	var actionID string
	createdCount := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.created {
			createdCount++
		}
		if actionID == "" {
			actionID = result.record.ActionID
		}
		if result.record.ActionID != actionID {
			t.Fatalf("concurrent repeats created %q and %q", actionID, result.record.ActionID)
		}
	}
	if createdCount != 1 {
		t.Fatalf("created count = %d, want one saved request", createdCount)
	}
}
