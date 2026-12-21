package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

// r7 P1-1/P1-2/P2-1: choices select by action ID, validate the exact option,
// and merge repeated answers without count-based completion.
func TestTeamDecisionsRequireExactOptionsAndMergeByAction(t *testing.T) {
	trust := launchapi.RequiredActionV1{ActionID: "trust", Kind: launchapi.RequiredActionTrustConfirmation,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}
	ack := launchapi.RequiredActionV1{ActionID: "ack", Kind: launchapi.RequiredActionUnsupportedCapability,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}}
	stale := launchapi.RequiredActionV1{ActionID: "stale", Kind: launchapi.RequiredActionStaleConversation,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionFreshOnce, launchapi.DecisionAbort}}
	answer := func(actionID, option string) board.AnswerRequest {
		return board.AnswerRequest{Item: actionID, Option: option}
	}
	for _, test := range []struct {
		name    string
		actions []launchapi.RequiredActionV1
		answer  board.AnswerRequest
		want    []launchapi.DecisionV1
	}{
		{name: "trust after non-trust", actions: []launchapi.RequiredActionV1{ack, trust}, answer: answer("trust", "trust_exact_subject"),
			want: []launchapi.DecisionV1{{ActionID: "trust", Choice: launchapi.DecisionTrustExactSubject}}},
		{name: "second non-trust", actions: []launchapi.RequiredActionV1{ack, stale, trust}, answer: answer("stale", "fresh_once"),
			want: []launchapi.DecisionV1{{ActionID: "stale", Choice: launchapi.DecisionFreshOnce}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, refused, err := teamDecisions(launchapi.PrepareResultV1{RequiredActions: test.actions}, test.answer)
			if err != nil || refused || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("decisions = %+v, refused=%t, error=%v; want %+v", got, refused, err, test.want)
			}
		})
	}
	for _, option := range []string{"accept_degraded", "bogus-option"} {
		t.Run("trust option "+option, func(t *testing.T) {
			decisions, refused, err := teamDecisions(launchapi.PrepareResultV1{RequiredActions: []launchapi.RequiredActionV1{trust}}, answer("trust", option))
			if err == nil || refused || len(decisions) != 0 {
				t.Fatalf("wrong trust option = %+v, refused=%t, error=%v", decisions, refused, err)
			}
		})
	}
	merged := mergeTeamDecisions(
		[]launchapi.DecisionV1{{ActionID: "ack", Choice: launchapi.DecisionAcceptDegraded}},
		[]launchapi.DecisionV1{{ActionID: "ack", Choice: launchapi.DecisionAcceptDegraded}},
		[]launchapi.RequiredActionV1{trust, ack},
	)
	if len(merged) != 1 || merged[0].ActionID != "ack" {
		t.Fatalf("repeated answer produced %+v", merged)
	}
}

// r7 SF5: only the launch-prepared record created by a signed Start permits
// a continuation without another passkey.
func TestTeamNewSignedStartContinuationSkipsSecondPasskey(t *testing.T) {
	preview := teamNewPreview{browserConfirmationDigest: strings.Repeat("5", 64),
		Expected: teamNewExpectedTrust{TrustRequired: true}}
	if teamNewSignedStartRequired(preview, board.OwnerActionRecord{State: teamLaunchPrepared}, true) {
		t.Fatal("signed Start's launch-prepared continuation required a second passkey")
	}
	if !teamNewSignedStartRequired(preview, board.OwnerActionRecord{}, false) {
		t.Fatal("unsigned Start did not require a passkey")
	}
}

// r7 SF5 integration: a launch-prepared record created by a signed Start
// accepts its remaining non-trust choice without another passkey.
func TestTeamNewBrowserContinuationDoesNotRequireSecondPasskey(t *testing.T) {
	fixture, request := newTeamNewBrowserHTTPFixture(t)
	ack := launchapi.RequiredActionV1{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionUnsupportedCapability,
		AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}}
	prepare := func(ctx context.Context, input launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, details, err := prepareTeamNewBrowserHTTP(ctx, input)
		prepared.RequiredActions = append(prepared.RequiredActions, ack)
		return prepared, details, err
	}
	browserAuthority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserHTTP}
	browserPreview, result := previewTeamNewBrowser(t, browserAuthority, fixture, request)
	if result.Reason != "" || !browserPreview.PasskeyRequired {
		t.Fatalf("browser continuation preview = %+v, result = %+v", browserPreview, result)
	}
	query := teamNewBrowserStartQuery(t, browserPreview, browserPreview.Request)
	cfg, _ := loadConfig(fixture.project)
	created, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, query.ActionID, prepare)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	recordQuery := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: query.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(recordQuery, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	operations := teamCreateOperations{prepareDetailed: prepare, confirmedTrust: true, expectedTrust: &created.Expected,
		apply: func(ctx context.Context, input launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
			applyCalls++
			if len(input.Decisions) != 2 || input.Decisions[0].Choice != launchapi.DecisionTrustExactSubject || input.Decisions[1].Choice != launchapi.DecisionAcceptDegraded {
				t.Fatalf("continuation decisions = %+v", input.Decisions)
			}
			return fakeTeamNewBrowserCommittedApply(browserPreview, new(int))(ctx, input)
		}}
	result = continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, recordQuery, created.Plan, operations)
	if result.Reason != "" || len(result.Choices) != 1 || result.Choices[0].ActionID != ack.ActionID || applyCalls != 0 {
		t.Fatalf("signed Start saved choices = %+v, Apply calls = %d", result, applyCalls)
	}
	record, found, err := fixture.store.LookupOwnerAction(recordQuery)
	if err != nil || !found || record.State != teamLaunchPrepared {
		t.Fatalf("signed Start record = %+v, found=%t, err=%v", record, found, err)
	}
	resumed, err := previewSavedTeamCreate(t.Context(), fixture.store, fixture.env, query.ActionID, request.Mission, prepare)
	if err != nil {
		t.Fatal(err)
	}
	resumed.browserConfirmationDigest = browserPreview.ConfirmationDigest
	query.Item, query.Option = ack.ActionID, string(launchapi.DecisionAcceptDegraded)
	query.Payload = recordQuery.Payload
	result = submitTeamNewActionWithApply(t.Context(), fixture.store, fixture.env, resumed, query, operations.apply)
	if result.Reason != "" || result.PasskeyRequired || applyCalls != 1 {
		t.Fatalf("browser continuation = %+v, Apply calls = %d", result, applyCalls)
	}

}
