package main

import (
	"strings"
	"testing"
)

func TestTeamRequestSignedApprovalWarnsWhenResumeDryRunFails(t *testing.T) {
	t.Setenv("AMQ_TEST_TEAM_RESUME_DRY_RUN_ERROR", "1")
	f, signed, currentDigest := newSignedResumeApproval(t)
	result := f.submit(signed)
	if !result.OK || result.Outcome != "created" || !strings.Contains(result.Reason, "resume approval not saved:") {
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

