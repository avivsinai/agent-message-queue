package launch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Recovery authorization: a matching journal must not bypass Prepare's plan
// or trust subject.
func TestApplyRecoveryKeepsPlanAndTrustAuthorization(t *testing.T) {
	request, dependencies, _ := committedRunnableApplyFixture(t)
	prepared, err := Prepare(context.Background(), request.Prepare, dependencies.PrepareDependencies)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(request.Prepare.Target.SessionRoot); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(request.Prepare.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(request.Prepare.Target.SessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	authorizedRootIdentity, err := stableTreeIdentityInfo(root.FileInfo())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := prepared
	snapshot.PlanDigest = "sha256:" + strings.Repeat("d", 64)
	decisions := map[RequiredActionKind]string{ActionTrustConfirmation: "trust_exact_subject"}
	reconcileRequest, err := buildApplyReconcileRequest(context.Background(), request.Prepare, request.Prepare.Participants, dependencies, root, nil, decisions, snapshot, authorizedRootIdentity)
	if err != nil {
		t.Fatal(err)
	}
	const nonce = "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	plan := ghosttyTestPlan(request.Prepare.Target.ProjectRoot, nonce)
	planDigest, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := NewLaunchJournal(reconcileRequest, LauncherGhostty, DetectResult{
		Available: true, Profile: ghosttyProfile(), HostIdentity: "host:test", InstanceIdentity: "ghostty:test",
	}, plan, planDigest, nonce,
		[]AgentReconcileResult{{Handle: "claude"}, {Handle: "codex"}},
		[]ConversationRecord{{Version: ConversationVersion, Handle: "claude", LaunchNonce: nonce, State: CapturePending}, {Version: ConversationVersion, Handle: "codex", LaunchNonce: nonce, State: CapturePending}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	journal.BootID = lease.holder.BootID
	if err := WriteJournal(root, lease, journal); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := reconcileRequest.ValidatePlan(plan); err == nil {
		t.Error("matching recovery journal bypassed the authorized plan")
	}
	actualTrustDigest, err := ExecutionTrustDigestWithAuthority(plan, request.Prepare.Target.Session, root, snapshot.BaseAuthorityDigest)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := reconcileRequest.ConfirmTrust(plan, actualTrustDigest); err == nil || ok {
		t.Errorf("matching recovery journal bypassed trust authorization: ok=%t err=%v", ok, err)
	}
}
