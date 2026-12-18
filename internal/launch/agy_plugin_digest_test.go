package launch

import (
	"testing"

	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
)

// The user-level agy plugin is outside declaration inputs, so installing it
// cannot change the plan or execution-trust subject.
func TestAgyPromptPluginLeavesDeclarationDigestsUnchanged(t *testing.T) {
	plan := validPlan()
	beforePlan, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	beforeTrust, err := plan.TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteagy.InstallPromptPlugin(t.TempDir(), "/stable/amq-remote"); err != nil {
		t.Fatal(err)
	}
	afterPlan, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	afterTrust, err := plan.TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if beforePlan != afterPlan || beforeTrust != afterTrust {
		t.Fatalf("plugin changed declaration digests: plan %q -> %q, trust %q -> %q", beforePlan, afterPlan, beforeTrust, afterTrust)
	}
}
