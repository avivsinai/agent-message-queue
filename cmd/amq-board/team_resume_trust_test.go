package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestTeamRequestSignedApprovalWarnsWhenResumeDryRunFails(t *testing.T) {
	t.Setenv("AMQ_TEST_TEAM_RESUME_DRY_RUN_ERROR", "1")
	f, signed, currentDigest := newSignedResumeApproval(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || !strings.Contains(result.Reason, teamResumeTrustWarningPrefix) {
		t.Fatalf("approval = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, false)
}

func TestTeamRequestSignedApprovalRechecksLocalDeclarationAfterDryRun(t *testing.T) {
	t.Setenv("AMQ_TEST_TEAM_RESUME_EDIT_LOCAL", "1")
	f, signed, currentDigest := newSignedResumeApproval(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || !strings.Contains(result.Reason, "launch.local.json") {
		t.Fatalf("approval = %+v", result)
	}
	requireResumeTrust(t, f, currentDigest, false)
}

func TestTeamRequestResumeTrustDryRunHasFourSecondLimit(t *testing.T) {
	f, _, currentDigest := newSignedResumeApproval(t)
	request, err := board.DecodeTeamCreatePayload(f.answer.Payload)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := decodeTeamCreatePlan(f.record.Payload, request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	operations := teamCreateOperations{approvedResume: true, exec: func(ctx context.Context, _ board.Env, _ string, _ []string, _ io.Reader) ([]byte, error) {
		deadline, ok := ctx.Deadline()
		remaining := time.Until(deadline)
		if !ok || remaining > 4*time.Second || remaining < 3*time.Second {
			t.Fatalf("dry-run deadline = %v, remaining = %v, present = %t", deadline, remaining, ok)
		}
		return nil, context.DeadlineExceeded
	}}
	warning := teamResumeTrustWarning(t.Context(), f.env, plan, operations)
	if !strings.Contains(warning, "The team runs. Its next resume asks for approval once at the computer.") {
		t.Fatalf("warning = %q", warning)
	}
	requireResumeTrust(t, f, currentDigest, false)
}
