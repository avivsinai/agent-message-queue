package main

import (
	"context"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamCreateBoardRefusesUnseenTrust(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	operations := newTeamTestOperations(t, fixture.base, false, &fixture.applyCall)
	prepare := operations.prepare
	operations.prepare = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		prepared, err := prepare(ctx, request)
		prepared.Outcome = launchapi.PrepareOutcomeActionRequired
		prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
			Kind: launchapi.RequiredActionTrustConfirmation, ReasonCode: "trust_confirmation_required",
			AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
		return prepared, err
	}
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, fixture.answer, operations, func(context.Context) bool { return true })
	if !strings.Contains(result.Reason, "run amq team new") || fixture.applyCall != 0 {
		t.Fatalf("unseen board trust result = %+v, apply calls = %d", result, fixture.applyCall)
	}
}

func TestTeamCreateBoardRefusesUnseenApprovalsReviewer(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	operations := newTeamTestOperations(t, fixture.base, false, &fixture.applyCall)
	operations.prepareDetailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
		detailed.Participants[0].ApprovalReviewer = "automatic-reviewer"
		return prepared, detailed, err
	}
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, fixture.answer, operations, func(context.Context) bool { return true })
	if !strings.Contains(result.Reason, "approvals reviewer") || !strings.Contains(result.Reason, "run amq team new") || fixture.applyCall != 0 {
		t.Fatalf("unseen board reviewer result = %+v, apply calls = %d", result, fixture.applyCall)
	}
}
