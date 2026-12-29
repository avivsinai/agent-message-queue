package launch

import (
	"fmt"
	"testing"
)

// Regression: a fresh/disabled declaration was refused for a missing record
// and kept a resumed disposition for a ready record under resume-only.
func TestResumeOnlyHonorsDeclaredFreshPolicy(t *testing.T) {
	for _, entry := range []struct {
		name   string
		reboot bool
	}{{name: "targeted"}, {name: "resume all", reboot: true}} {
		for _, policy := range []ResumePolicy{ResumeFresh, ResumeDisabled} {
			for _, recordState := range []string{"none", "ready"} {
				t.Run(fmt.Sprintf("%s/%s/%s", entry.name, policy, recordState), func(t *testing.T) {
					backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
					req := reconcileFixture(t, backend)
					req.ResumeOnly = true
					req.Config.Agents[0].ResumePolicy = policy
					if entry.reboot {
						req.Launcher = LauncherAuto
						req.RebootGeneration = testLaunchNonce
					}
					if recordState == "ready" {
						writeReconcileConversation(t, req, ConversationRecord{
							Version: ConversationVersion, Handle: "claude", State: CaptureReady, LaunchNonce: testLaunchNonce,
							Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
							ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
						})
					}
					result := ReconcileResult{}
					planned, err := buildReconcilePlan(req, testLaunchNonce, &result)
					if err != nil {
						t.Fatalf("build plan: %v", err)
					}
					if len(planned) != 1 || len(result.Agents) != 1 {
						t.Fatalf("planned=%d agents=%d, want one seat", len(planned), len(result.Agents))
					}
					wantDisposition := DispositionFresh
					if policy == ResumeDisabled {
						wantDisposition = DispositionDisabled
					}
					agent := result.Agents[0]
					if agent.Code != 0 || agent.ConversationDisposition != wantDisposition {
						t.Fatalf("agent=%+v, want a new conversation with disposition %q", agent, wantDisposition)
					}
					plan := planned[0].plan
					if plan.ResumePolicy != policy || plan.ConversationID == "" || plan.ConversationID == testConversationID {
						t.Fatalf("plan=%+v, want policy %q and a new conversation", plan, policy)
					}
				})
			}
		}
	}
}
