package launch

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func resumeGrantReconcileFixture(t *testing.T) ReconcileRequest {
	t.Helper()
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	_, amqPath := testExecutable(t, ClaudeProvider)
	req.AMQPath = amqPath
	req.TrustDeclaration = true
	req.ResumeOnly = true
	req.DryRun = true
	req.ConfirmTrust = nil
	req.ResumeGrantVerifier = resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return true, nil })
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
		ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
	})
	return req
}

func currentResumeGrantDigest(t *testing.T, req ReconcileRequest) string {
	t.Helper()
	result, err := Reconcile(req)
	if err != nil || result.SemanticDigest == "" {
		t.Fatalf("resume digest = %q, %v", result.SemanticDigest, err)
	}
	return result.SemanticDigest
}

func saveReconcileResumeGrant(t *testing.T, req ReconcileRequest, digest string, created time.Time) ResumeGrant {
	t.Helper()
	grant := testResumeGrant(created)
	grant.CurrentDigest = digest
	if err := req.TrustStore.ReplaceResumeGrant(grant); err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestResumeGrantAllowsResumeWithoutOwnerPrompt(t *testing.T) {
	req := resumeGrantReconcileFixture(t)
	digest := currentResumeGrantDigest(t, req)
	grant := saveReconcileResumeGrant(t, req, digest, time.Now().UTC())
	calls := 0
	req.ConfirmTrust = func(Plan, string) (bool, error) { calls++; return false, nil }
	var logs bytes.Buffer
	oldLog := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldLog) })
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 0 || result.Reason == "untrusted_config_digest" || calls != 0 {
		t.Fatalf("grant resume = %+v, %v, prompts=%d", result, err, calls)
	}
	if !strings.Contains(logs.String(), grant.ActionID) || strings.Contains(logs.String(), grant.Assertion.Signature) {
		t.Fatalf("grant log = %q", logs.String())
	}
}

func TestResumeGrantRefusalsKeepNormalRemedyAndNameReason(t *testing.T) {
	for _, test := range []struct {
		name        string
		mutateGrant func(*ResumeGrant)
		mutateReq   func(*ReconcileRequest)
		want        string
	}{
		{name: "changed declaration", mutateReq: func(req *ReconcileRequest) {
			req.Config.Agents[0].Command = append(req.Config.Agents[0].Command, "--model", "changed")
		}, want: "digest does not match"},
		{name: "eight days old", mutateGrant: func(grant *ResumeGrant) {
			grant.CreatedAt = grant.CreatedAt.Add(-8 * 24 * time.Hour)
		}, want: "approval is at least 7 days old"},
		{name: "another session", mutateGrant: func(grant *ResumeGrant) { grant.Session = "other" }, want: "session does not match"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := resumeGrantReconcileFixture(t)
			digest := currentResumeGrantDigest(t, req)
			grant := testResumeGrant(time.Now().UTC())
			if test.mutateGrant != nil {
				test.mutateGrant(&grant)
			}
			grant.CurrentDigest = digest
			if err := req.TrustStore.ReplaceResumeGrant(grant); err != nil {
				t.Fatal(err)
			}
			if test.mutateReq != nil {
				test.mutateReq(&req)
			}
			result, err := Reconcile(req)
			if err != nil || result.Reason != "untrusted_config_digest" {
				t.Fatalf("refusal = %+v, %v", result, err)
			}
			if !strings.Contains(result.Remedy, "from an owner terminal") || !strings.Contains(result.Remedy, "resume grant not used: "+test.want) ||
				strings.Count(result.Remedy, "resume grant not used:") != 1 {
				t.Fatalf("refusal remedy = %q", result.Remedy)
			}
		})
	}
}

func TestExpiredResumeGrantFallsThroughToOwnerConfirmation(t *testing.T) {
	req := resumeGrantReconcileFixture(t)
	digest := currentResumeGrantDigest(t, req)
	grant := testResumeGrant(time.Now().UTC().Add(-8 * 24 * time.Hour))
	grant.CurrentDigest = digest
	if err := req.TrustStore.ReplaceResumeGrant(grant); err != nil {
		t.Fatal(err)
	}
	req.DryRun = false
	calls := 0
	req.ConfirmTrust = func(Plan, string) (bool, error) { calls++; return false, nil }
	result, err := Reconcile(req)
	if err != nil || result.Reason != "untrusted_config_digest" || calls != 1 ||
		!strings.Contains(result.Remedy, "resume grant not used: approval is at least 7 days old") {
		t.Fatalf("expired grant confirmation = %+v, %v, prompts=%d", result, err, calls)
	}
}

func TestResumeGrantVerifierErrorIsLogged(t *testing.T) {
	req := resumeGrantReconcileFixture(t)
	digest := currentResumeGrantDigest(t, req)
	saveReconcileResumeGrant(t, req, digest, time.Now().UTC())
	req.ResumeGrantVerifier = resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) {
		return false, errors.New("registry unavailable")
	})
	var logs bytes.Buffer
	oldLog := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldLog) })
	result, err := Reconcile(req)
	if err != nil || result.Reason != "untrusted_config_digest" || !strings.Contains(logs.String(), "registry unavailable") {
		t.Fatalf("verifier failure = %+v, %v, logs=%q", result, err, logs.String())
	}
}

func TestResumeGrantCorruption(t *testing.T) {
	t.Run("trusted plan never reads grant", func(t *testing.T) {
		req := resumeGrantReconcileFixture(t)
		digest := currentResumeGrantDigest(t, req)
		if err := req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
			t.Fatal(err)
		}
		writeCorruptResumeGrant(t, req)
		calls := 0
		req.ResumeGrantVerifier = resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { calls++; return false, nil })
		result, err := Reconcile(req)
		if err != nil || result.AggregateCode != 0 || calls != 0 {
			t.Fatalf("trusted resume = %+v, %v, verifier calls=%d", result, err, calls)
		}
	})
	t.Run("untrusted plan refuses with normal remedy", func(t *testing.T) {
		req := resumeGrantReconcileFixture(t)
		writeCorruptResumeGrant(t, req)
		result, err := Reconcile(req)
		if err != nil || result.Reason != "untrusted_config_digest" ||
			!strings.Contains(result.Remedy, "from an owner terminal") || !strings.Contains(result.Remedy, "resume grant not used: could not be read") {
			t.Fatalf("corrupt grant refusal = %+v, %v", result, err)
		}
	})
}

func TestFreshStartIgnoresResumeGrant(t *testing.T) {
	req := resumeGrantReconcileFixture(t)
	digest := currentResumeGrantDigest(t, req)
	saveReconcileResumeGrant(t, req, digest, time.Now().UTC())
	calls := 0
	req.ResumeGrantVerifier = resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { calls++; return true, nil })
	req.ResumeOnly = false
	result, err := Reconcile(req)
	if err != nil || result.Reason != "untrusted_config_digest" || calls != 0 || strings.Contains(result.Remedy, "resume grant not used:") {
		t.Fatalf("fresh start = %+v, %v, verifier calls=%d", result, err, calls)
	}
}

func writeCorruptResumeGrant(t *testing.T, req ReconcileRequest) {
	t.Helper()
	if err := os.MkdirAll(req.TrustStore.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(req.TrustStore.Path()), resumeGrantFilename)
	if err := os.WriteFile(path, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
