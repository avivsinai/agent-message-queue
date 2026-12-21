package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
	cfg, _ := loadConfig(fixture.project)
	created, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, browserPreview.ActionID, prepare)
	if err != nil {
		t.Fatal(err)
	}
	browserAuthority.prepareDetailed = prepare
	previewedAt, _ := time.Parse(time.RFC3339Nano, browserPreview.PreviewedAt)
	browserPreview, created, err = browserAuthority.buildPreview(t.Context(), fixture.store, fixture.env, fixture.state, request, browserPreview.ActionID, previewedAt, true)
	if err != nil {
		t.Fatal(err)
	}
	query := teamNewBrowserStartQuery(t, browserPreview, browserPreview.Request)
	recordQuery := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: query.ActionID, Payload: browserPreview.Request}
	if _, found, err := fixture.store.ReserveOwnerAction(recordQuery, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	var decisions []launchapi.DecisionV1
	committed := fakeTeamNewBrowserCommittedApply(browserPreview, &applyCalls)
	apply := func(ctx context.Context, input launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		decisions = slices.Clone(input.Decisions)
		return committed(ctx, input)
	}
	operations := teamCreateOperations{prepareDetailed: prepare, confirmedTrust: true, expectedTrust: &created.Expected, apply: apply}
	result = continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, recordQuery, created.Plan, operations)
	if result.Reason != "" || len(result.Choices) != 1 || result.Choices[0].ActionID != ack.ActionID || applyCalls != 0 {
		t.Fatalf("signed CLI Start saved choices = %+v, Apply calls = %d", result, applyCalls)
	}
	browserAuthority.prepareDetailed = prepare
	browserAuthority.apply = apply
	query = teamNewBrowserStartQuery(t, browserPreview, browserPreview.Request)
	query.Item, query.Option = ack.ActionID, string(launchapi.DecisionAcceptDegraded)
	result = browserAuthority.start(t.Context(), fixture.store, fixture.env, fixture.state, query)
	if result.Reason != "" || result.PasskeyRequired || applyCalls != 1 || len(decisions) != 2 {
		t.Fatalf("browser continuation = %+v, Apply calls = %d, decisions = %+v", result, applyCalls, decisions)
	}
}

func r8MixedTeamNewFixture(t *testing.T) (teamCreateTestEnv, board.AnswerRequest, teamNewPreview, teamCreateOperations, *int, *[]launchapi.DecisionV1) {
	t.Helper()
	fixture, repository, request := teamNewPreviewFixture(t)
	prepare := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
		prepared.Outcome = launchapi.PrepareOutcomeActionRequired
		prepared.RequiredActions = []launchapi.RequiredActionV1{
			{ActionID: "sha256:" + strings.Repeat("1", 64), Kind: launchapi.RequiredActionTrustConfirmation,
				AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}},
			{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: launchapi.RequiredActionUnsupportedCapability,
				AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionAcceptDegraded, launchapi.DecisionAbort}},
		}
		return prepared, detailed, err
	}
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, prepare)
	if err != nil {
		t.Fatal(err)
	}
	preview.afterCommit, preview.afterUndo = nil, nil
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	var appliedDecisions []launchapi.DecisionV1
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	operations.confirmedTrust = false
	operations.expectedTrust = &preview.Expected
	operations.prepareDetailed = prepare
	committed := fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
	operations.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		appliedDecisions = slices.Clone(request.Decisions)
		return committed(ctx, request)
	}
	return fixture, q, preview, operations, &applyCalls, &appliedDecisions
}

func TestTeamNewConfirmedTrustStillReturnsOtherLaunchChoices(t *testing.T) {
	fixture, q, preview, operations, applyCalls, _ := r8MixedTeamNewFixture(t)
	preview.confirmedTrust = true
	operations.confirmedTrust = true
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if len(result.Choices) != 1 || result.Choices[0].Kind != string(launchapi.RequiredActionUnsupportedCapability) || *applyCalls != 0 {
		t.Fatalf("confirmed trust choices = %+v, applies = %d", result, *applyCalls)
	}
	rerun := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, q, operations, func(context.Context) bool { return true })
	if len(rerun.Choices) != 1 || rerun.Choices[0].ActionID != "sha256:"+strings.Repeat("2", 64) || *applyCalls != 0 {
		t.Fatalf("confirmed trust rerun = %+v, applies = %d; want the remaining choice and no Apply", rerun, *applyCalls)
	}
}

func TestTeamCreateRepeatedAckReturnsTrustBeforeOrderedApply(t *testing.T) {
	fixture, q, preview, operations, applyCalls, appliedDecisions := r8MixedTeamNewFixture(t)
	initial := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if len(initial.Choices) != 2 || *applyCalls != 0 {
		t.Fatalf("initial choices = %+v, Apply calls = %d", initial, *applyCalls)
	}
	ack := q
	ack.Item, ack.Option = "sha256:"+strings.Repeat("2", 64), string(launchapi.DecisionAcceptDegraded)
	first := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, ack, operations, func(context.Context) bool { return true })
	if *applyCalls != 0 || len(first.Choices) != 1 || first.Choices[0].ActionID != "sha256:"+strings.Repeat("1", 64) {
		t.Fatalf("first capability answer = %+v, Apply calls = %d", first, *applyCalls)
	}
	repeated := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, ack, operations, func(context.Context) bool { return true })
	if *applyCalls != 0 || len(repeated.Choices) != 1 || repeated.Choices[0].ActionID != "sha256:"+strings.Repeat("1", 64) {
		t.Fatalf("repeated capability answer = %+v, Apply calls = %d; want trust still required", repeated, *applyCalls)
	}
	trust := q
	trust.Item, trust.Option = "sha256:"+strings.Repeat("1", 64), string(launchapi.DecisionTrustExactSubject)
	launched := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, trust, operations, func(context.Context) bool { return true })
	want := []launchapi.DecisionV1{{ActionID: "sha256:" + strings.Repeat("1", 64), Choice: launchapi.DecisionTrustExactSubject},
		{ActionID: "sha256:" + strings.Repeat("2", 64), Choice: launchapi.DecisionAcceptDegraded}}
	if launched.Reason != "" || launched.Indeterminate || launched.ID == "" || *applyCalls != 1 || !slices.Equal(*appliedDecisions, want) {
		t.Fatalf("final trust answer = %+v, Apply calls = %d, decisions = %+v; want ordered %+v", launched, *applyCalls, *appliedDecisions, want)
	}
}
