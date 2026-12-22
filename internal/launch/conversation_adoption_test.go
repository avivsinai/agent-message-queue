package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type recordingNativeInspector struct {
	calls      int
	versions   []string
	inspection NativeConversationInspection
	err        error
}

func (i *recordingNativeInspector) InspectNativeConversation(_ context.Context, inspection NativeConversationInspection) error {
	i.calls++
	i.versions = append(i.versions, inspection.ProviderVersion)
	i.inspection = inspection
	return i.err
}

func TestNativeConversationAdoptionBindsExecutionAndRecord(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].AdoptConversation = nativeID
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}

	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("adoption reconcile = %#v, %v", result, err)
	}
	expectedCwd, err := filepath.EvalSymlinks(request.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if inspector.calls != 2 || inspector.inspection.Cwd != expectedCwd ||
		inspector.inspection.CwdIdentity == "" || inspector.inspection.Conversation.ID != nativeID {
		t.Fatalf("adoption inspection = %#v", inspector.inspection)
	}
	if result.Agents[0].ConversationDisposition != DispositionResumed ||
		result.Plan.Agents[0].ConversationID != nativeID {
		t.Fatalf("adoption plan = %#v, plan agent = %#v", result.Agents[0], result.Plan.Agents[0])
	}
	ticket, err := LoadExecutionTicket(request.Root, "claude")
	if err != nil || ticket.ConversationID != nativeID || ticket.State != ExecutionPending {
		t.Fatalf("adoption execution ticket = %#v, %v", ticket, err)
	}
	record, err := LoadConversation(request.Root, "claude")
	if err != nil || record.State != CapturePending || record.Identity != (ConversationIdentity{}) {
		t.Fatalf("conversation was made resumable before execution acknowledgement: %#v, %v", record, err)
	}
	ticket, err = PrepareExecution(request.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	})
	if err != nil || ticket.ConversationID != nativeID || ticket.State != ExecutionAcknowledged {
		t.Fatalf("execution acknowledgement = %#v, %v", ticket, err)
	}
	record, err = LoadConversation(request.Root, "claude")
	if err != nil || record.State != CaptureReady || record.Identity != (ConversationIdentity{Provider: ClaudeProvider, ID: nativeID}) ||
		record.ExecutionEvidence == nil || record.ExecutionEvidence.ConversationID != nativeID {
		t.Fatalf("adopted conversation record = %#v, %v", record, err)
	}
	if inspector.calls != 2 {
		t.Fatalf("execution acknowledgement inspected the source again: %d calls", inspector.calls)
	}
}

func TestAgyNativeConversationAdoptionReachesPendingClaim(t *testing.T) {
	backend := &reconcileBackend{name: "agy-adoption-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].Adapter = AgyProvider
	request.Config.Agents[0].Command = []string{AgyProvider}
	request.Config.Agents[0].AdoptConversation = nativeID
	request.Adapters[AgyProvider] = reconcileAdapter{name: AgyProvider, mode: AdapterModeCapture, available: true}
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{AgyProvider: inspector}

	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("agy adoption reconcile = %#v, %v", result, err)
	}
	if inspector.calls != 2 || len(inspector.versions) != 2 ||
		inspector.versions[0] != AgyAdoptionVerifiedVersion || inspector.versions[1] != AgyAdoptionVerifiedVersion ||
		inspector.inspection.Conversation.Provider != AgyProvider {
		t.Fatalf("agy inspection = %#v, calls = %d", inspector.inspection, inspector.calls)
	}
	ticket, err := LoadExecutionTicket(request.Root, "claude")
	if err != nil || ticket.Provider != AgyProvider || ticket.ConversationID != nativeID || ticket.State != ExecutionPending {
		t.Fatalf("agy adoption ticket = %#v, %v", ticket, err)
	}
	ticket, err = PrepareExecution(request.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	})
	if err != nil || ticket.State != ExecutionAcknowledged || ticket.ExecutionProcess == nil || ticket.LauncherExecutableIdentity == "" || ticket.ProviderProcess == nil {
		t.Fatalf("agy adopted execution = %#v, %v", ticket, err)
	}
	acknowledged := ticket
	record, err := LoadConversation(request.Root, "claude")
	if err != nil || record.State != CaptureReady || record.LaunchNonce != ticket.LaunchNonce ||
		record.Identity != (ConversationIdentity{Provider: AgyProvider, ID: nativeID}) {
		t.Fatalf("agy adopted record = %#v, %v", record, err)
	}
	if err := RevertExecution(request.Root, "claude", ticket.LaunchNonce); err != nil {
		t.Fatalf("revert adopted agy exec failure: %v", err)
	}
	ticket, err = LoadExecutionTicket(request.Root, "claude")
	if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.Reason != "spawn_failed" ||
		ticket.ExecutionProcess == nil || *ticket.ExecutionProcess != *acknowledged.ExecutionProcess ||
		ticket.LauncherExecutableIdentity != acknowledged.LauncherExecutableIdentity ||
		ticket.ProviderProcess == nil || *ticket.ProviderProcess != *acknowledged.ProviderProcess {
		t.Fatalf("reverted agy ticket = %#v, %v", ticket, err)
	}
	record, err = LoadConversation(request.Root, "claude")
	if err != nil || record.State != CapturePending || record.Reason != CaptureReason("spawn_failed") ||
		record.Identity != (ConversationIdentity{}) || record.ExecutionEvidence != nil || len(record.EvidenceRefs) != 0 {
		t.Fatalf("reverted agy record = %#v, %v", record, err)
	}
	outcome := ReconcileResult{
		Outcome:         OutcomeCreated,
		Backend:         ticket.Backend,
		Agents:          []AgentReconcileResult{{Handle: "claude", ConversationDisposition: DispositionFresh}},
		ExecutionReport: &ExecutionReport{Seats: []ExecutionSeat{{Handle: "claude", Nonce: ticket.LaunchNonce}}},
	}
	ReportExecutionOutcomes(context.Background(), request.Root, &outcome, 50*time.Millisecond)
	if outcome.AggregateCode != 6 || outcome.Agents[0].Code != 6 || outcome.Agents[0].Reason != "execution_unconfirmed" ||
		outcome.Agents[0].ConversationDisposition != DispositionDegraded {
		t.Fatalf("reverted agy execution outcome = %+v aggregate=%d", outcome.Agents[0], outcome.AggregateCode)
	}
}

func TestNativeConversationRefusalDoesNotWriteOrCreate(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-refusal-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].AdoptConversation = nativeID
	request.NativeConversationInspectors = map[string]NativeConversationInspector{
		ClaudeProvider: &recordingNativeInspector{err: NewNativeConversationRefusal(NativeAdoptionSourceIncomplete, errors.New("last turn is unfinished"))},
	}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired ||
		len(result.Agents) != 1 || result.Agents[0].Reason != NativeAdoptionSourceIncomplete {
		t.Fatalf("adoption refusal = %#v, %v", result, err)
	}
	if backend.creates != 0 {
		t.Fatalf("refusal created %d backends", backend.creates)
	}
	if _, err := LoadExecutionTicket(request.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal left an execution ticket: %v", err)
	}
	if _, err := LoadConversation(request.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal left a conversation record: %v", err)
	}
}

func TestNativeConversationWithoutInspectorDoesNotWriteOrCreate(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-no-inspector-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.Config.Agents[0].AdoptConversation = "11111111-1111-4111-8111-111111111111"
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Agents[0].Reason != NativeAdoptionSourceUnverified || backend.creates != 0 {
		t.Fatalf("missing inspector result = %#v, creates = %d, err = %v", result, backend.creates, err)
	}
	if _, err := LoadExecutionTicket(request.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing inspector left an execution ticket: %v", err)
	}
	if _, err := LoadConversation(request.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing inspector left a conversation record: %v", err)
	}
}

func TestNativeConversationResumeCapabilityRefusalIsPreserved(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-no-resume-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.Config.Agents[0].AdoptConversation = "11111111-1111-4111-8111-111111111111"
	request.Adapters["claude"] = reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true, resumeUnsupported: true}
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Agents[0].Reason != "resume_capability_unsupported" ||
		backend.creates != 0 || inspector.calls != 0 {
		t.Fatalf("resume-capability refusal = %#v, creates = %d, inspections = %d, err = %v", result, backend.creates, inspector.calls, err)
	}
}

func TestNativeConversationDryRunDoesNotWriteSessionState(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-dry-run-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.Config.Agents[0].AdoptConversation = "11111111-1111-4111-8111-111111111111"
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: &recordingNativeInspector{}}
	trustRoot := t.TempDir()
	var err error
	request.TrustStore, err = OpenTrustStore(trustRoot, request.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	rootBefore := snapshotDryRunTree(t, request.Root.Base())
	trustBefore := snapshotDryRunTree(t, trustRoot)
	request.ConfirmTrust = func(Plan, string) (bool, error) {
		t.Fatal("dry-run requested a persisted trust confirmation")
		return false, nil
	}
	request.DryRun = true

	result, err := Reconcile(request)
	if err != nil || result.Plan == nil || result.Plan.Agents[0].ConversationID != request.Config.Agents[0].AdoptConversation {
		t.Fatalf("dry-run plan = %#v, %v", result, err)
	}
	if backend.creates != 0 {
		t.Fatalf("dry-run created %d backends", backend.creates)
	}
	if got := snapshotDryRunTree(t, request.Root.Base()); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("dry-run changed session state: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotDryRunTree(t, trustRoot); !reflect.DeepEqual(got, trustBefore) {
		t.Fatalf("dry-run changed trust state: before=%v after=%v", trustBefore, got)
	}
}

func TestNativeConversationStaleDeclarationExplainsRemoval(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	const otherID = "33333333-3333-4333-8333-333333333333"
	for _, test := range []struct {
		name, reason string
		fresh        bool
	}{
		{name: "later_conversation", reason: NativeAdoptionTargetOccupied},
		{name: "fresh_was_explicit", reason: "adoption_fresh_conflict", fresh: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "adoption-stale-test", inspect: InspectAbsent}
			request := reconcileFixture(t, backend)
			request.Config.Agents[0].AdoptConversation = nativeID
			request.Fresh = test.fresh
			inspector := &recordingNativeInspector{}
			request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
			evidence := reconcileExecutionEvidence(backend, testLaunchNonce)
			evidence.ConversationID = otherID
			writeReconcileConversation(t, request, ConversationRecord{
				Version: ConversationVersion, Handle: "claude", State: CaptureReady,
				Identity: ConversationIdentity{Provider: ClaudeProvider, ID: otherID}, LaunchNonce: testLaunchNonce,
				ExecutionEvidence: evidence,
			})
			result, err := Reconcile(request)
			if strings.HasPrefix(result.Remedy, "adoption_target_occupied:") {
				t.Fatalf("human remedy begins with a machine reason: %q", result.Remedy)
			}
			if err != nil || result.AggregateCode != 6 || result.Agents[0].Reason != test.reason ||
				!strings.Contains(result.Remedy, "seat claude already has its own conversation; remove adopt_conversation for claude from .amq/launch.json") ||
				backend.creates != 0 || inspector.calls != 0 {
				t.Fatalf("stale declaration refusal = %#v, creates = %d, inspections = %d, err = %v", result, backend.creates, inspector.calls, err)
			}
		})
	}
}

func TestNativeConversationPendingClaimKeepsDeclaration(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-pending-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	writeReconcileConversation(t, request, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: testLaunchNonce,
	})
	inspector := &recordingNativeInspector{}
	err := verifyAdoptedNativeConversation(context.Background(), request.Root,
		reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint},
		PlanRequest{Handle: "claude", ProjectRoot: request.ProjectRoot, Cwd: request.ProjectRoot, LaunchNonce: testLaunchNonce},
		"11111111-1111-4111-8111-111111111111", "test",
		map[string]NativeConversationInspector{ClaudeProvider: inspector})
	if nativeAdoptionReason(err) != NativeAdoptionTargetOccupied ||
		!strings.Contains(err.Error(), "original launch journal") ||
		!strings.Contains(err.Error(), "Keep adopt_conversation for claude and its exact native ID") ||
		!strings.Contains(err.Error(), "Inspect the original launch journal and provider execution") ||
		strings.Contains(err.Error(), "amq launch --session") || inspector.calls != 0 {
		t.Fatalf("pending claim guidance = %v, inspections = %d", err, inspector.calls)
	}
}

func TestNativeConversationRechecksOwnershipUnderLease(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-race-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].AdoptConversation = nativeID
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
	evidence := reconcileExecutionEvidence(backend, testLaunchNonce)
	evidence.ConversationID = nativeID
	owner, err := json.Marshal(ConversationRecord{
		Version: ConversationVersion, Handle: "sibling", State: CaptureReady,
		Identity:    ConversationIdentity{Provider: ClaudeProvider, ID: nativeID},
		LaunchNonce: testLaunchNonce, ExecutionEvidence: evidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	request.CrashHook = func(point string) error {
		if point != "lease_acquired" {
			return nil
		}
		// Model another completion arriving between unlocked planning and the lease.
		_, err := request.Root.WriteFileAtomic(conversationDir, "sibling.json", append(owner, '\n'), 0o600)
		return err
	}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Agents[0].Reason != NativeAdoptionOtherOwner {
		t.Fatalf("concurrent claim result = %#v, %v", result, err)
	}
	if backend.creates != 0 {
		t.Fatalf("concurrent claim created %d backends", backend.creates)
	}
	if inspector.calls != 1 {
		t.Fatalf("concurrent claim re-read the source instead of refusing the new owner: %d calls", inspector.calls)
	}
	if _, err := LoadExecutionTicket(request.Root, "claude"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("concurrent claim left a ticket: %v", err)
	}
	preserved, err := os.ReadFile(filepath.Join(request.Root.Base(), conversationDir, "sibling.json"))
	if err != nil || string(preserved) != string(append(owner, '\n')) {
		t.Fatalf("concurrent owner record changed: %v", err)
	}
}

func TestNativeConversationJournalRetryRechecksBeforeCreatingBackend(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-journal-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].AdoptConversation = nativeID
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
	request.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			return errors.New("injected journal crash")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("journal crash was not reported")
	}
	journal, hasJournal, err := loadOptionalJournal(request.Root)
	if err != nil || !hasJournal || len(journal.Conversations) != 1 || journal.Conversations[0].State != CapturePending {
		t.Fatalf("adoption journal = %#v, %t, %v", journal, hasJournal, err)
	}
	if len(journal.Plan.Agents) != 1 || journal.Plan.Agents[0].ConversationID != nativeID {
		t.Fatalf("journal lost native ID: %#v", journal.Plan.Agents)
	}
	if inspector.calls != 2 {
		t.Fatalf("initial proof calls = %d", inspector.calls)
	}
	// A source resumed outside AMQ during retry must not get a second backend.
	inspector.err = NewNativeConversationRefusal(NativeAdoptionSourceUnverified, errors.New("selected native conversation has a live holder"))
	request.CrashHook = nil
	rootBefore := snapshotDryRunTree(t, request.Root.Base())
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Agents[0].Reason != NativeAdoptionSourceUnverified ||
		!strings.Contains(result.Remedy, "unchanged declaration") || backend.creates != 0 || inspector.calls != 3 {
		t.Fatalf("journal retry source refusal = %#v, creates = %d, inspections = %d, err = %v", result, backend.creates, inspector.calls, err)
	}
	if after := snapshotDryRunTree(t, request.Root.Base()); !reflect.DeepEqual(after, rootBefore) {
		t.Fatalf("journal retry changed state: before=%v after=%v", rootBefore, after)
	}
	inspector.err = nil
	result, err = Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Plan == nil || result.Plan.Agents[0].ConversationID != nativeID {
		t.Fatalf("safe journal recovery = %#v, %v", result, err)
	}
	if inspector.calls != 4 || backend.creates != 1 {
		t.Fatalf("safe journal recovery calls = %d, creates = %d", inspector.calls, backend.creates)
	}
	ticket, err := LoadExecutionTicket(request.Root, "claude")
	if err != nil || ticket.ConversationID != nativeID {
		t.Fatalf("recovered execution ticket = %#v, %v", ticket, err)
	}
	record, err := LoadConversation(request.Root, "claude")
	if err != nil || record.State != CapturePending {
		t.Fatalf("recovered conversation = %#v, %v", record, err)
	}
}

func TestNativeConversationRecoveryRecognizesClaimAndBackend(t *testing.T) {
	for _, stage := range []string{"backend_created", "evidence_written", "conversations_written"} {
		t.Run(stage, func(t *testing.T) {
			backend := &reconcileBackend{name: "adoption-recovery-test", inspect: InspectAbsent}
			request := reconcileFixture(t, backend)
			const nativeID = "11111111-1111-4111-8111-111111111111"
			request.Config.Agents[0].AdoptConversation = nativeID
			inspector := &recordingNativeInspector{}
			request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
			request.CrashHook = func(point string) error {
				if point == stage {
					return errors.New("injected crash")
				}
				return nil
			}
			if _, err := Reconcile(request); err == nil {
				t.Fatal("injected crash was not reported")
			}
			journal, present, err := loadOptionalJournal(request.Root)
			if err != nil || !present {
				t.Fatalf("saved recovery journal: present=%t, err=%v", present, err)
			}
			ticket, err := LoadExecutionTicket(request.Root, "claude")
			if err != nil || ticket.LaunchNonce != journal.LaunchNonce || ticket.ConversationID != nativeID {
				t.Fatalf("claim nonce %q/native ID %s, expected %q/%s (err=%v)", ticket.LaunchNonce, ticket.ConversationID, journal.LaunchNonce, nativeID, err)
			}
			record, recordErr := LoadConversation(request.Root, "claude")
			if recordErr == nil && (record.State != CapturePending || record.LaunchNonce != journal.LaunchNonce) {
				t.Fatalf("pending conversation state=%s nonce=%q", record.State, record.LaunchNonce)
			} else if recordErr != nil && !errors.Is(recordErr, os.ErrNotExist) {
				t.Fatal(recordErr)
			}
			// Reclaim of the process this same journal created must not be
			// mistaken for a second external owner of the native conversation.
			inspector.err = NewNativeConversationRefusal(NativeAdoptionSourceUnverified, errors.New("source is live"))
			request.CrashHook = nil
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != 0 || result.Plan == nil || result.Plan.Agents[0].ConversationID != nativeID {
				t.Fatalf("recovery code=%d reason=%q err=%v detail=%q journal nonce=%q plan nonce=%q", result.AggregateCode, result.Reason, err, result.Agents[0].DebugDetail, journal.LaunchNonce, journal.Plan.Agents[0].LaunchNonce)
			}
			if backend.creates != 1 || backend.reclaims == 0 || inspector.calls != 2 {
				t.Fatalf("recovery created or inspected again: creates=%d reclaims=%d inspections=%d", backend.creates, backend.reclaims, inspector.calls)
			}
			recovered, err := LoadExecutionTicket(request.Root, "claude")
			if err != nil || recovered.LaunchNonce != journal.LaunchNonce || recovered.ConversationID != nativeID {
				t.Fatalf("recovered claim nonce=%q native ID=%q err=%v", recovered.LaunchNonce, recovered.ConversationID, err)
			}
			if _, present, err := loadOptionalJournal(request.Root); err != nil || present {
				t.Fatalf("recovery left journal: present=%t, err=%v", present, err)
			}
		})
	}
}

func TestNativeConversationRecoveryAfterHarnessAcknowledgement(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-recovery-ack-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request.Config.Agents[0].AdoptConversation = nativeID
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
	request.CrashHook = func(point string) error {
		if point == "conversations_written" {
			return errors.New("injected crash")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("injected crash was not reported")
	}
	ticket, err := LoadExecutionTicket(request.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket, err = PrepareExecution(request.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	})
	if err != nil || ticket.State != ExecutionAcknowledged {
		t.Fatalf("late execution acknowledgement = state %q, err=%v", ticket.State, err)
	}
	record, err := LoadConversation(request.Root, "claude")
	if err != nil || record.State != CaptureReady ||
		record.Identity != (ConversationIdentity{Provider: ClaudeProvider, ID: nativeID}) || record.LaunchNonce != ticket.LaunchNonce {
		t.Fatalf("acknowledged native record: state=%s identity=%v nonce=%q err=%v", record.State, record.Identity, record.LaunchNonce, err)
	}
	inspector.err = NewNativeConversationRefusal(NativeAdoptionSourceUnverified, errors.New("source is live"))
	request.CrashHook = nil
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Plan == nil || result.Plan.Agents[0].ConversationID != nativeID {
		t.Fatalf("recovery after acknowledgement: code=%d reason=%q err=%v", result.AggregateCode, result.Reason, err)
	}
	if backend.creates != 1 || backend.reclaims == 0 || inspector.calls != 2 {
		t.Fatalf("acknowledgement recovery did duplicate work: creates=%d reclaims=%d inspections=%d", backend.creates, backend.reclaims, inspector.calls)
	}
	if _, present, err := loadOptionalJournal(request.Root); err != nil || present {
		t.Fatalf("acknowledgement recovery left journal: present=%t err=%v", present, err)
	}
}

func TestJoinAdoptionNeedsRecheck(t *testing.T) {
	journal := LaunchJournal{JoinKept: []string{"kept"}, JoinDeltas: []JoinDelta{{Handle: "joined"}}}
	for _, test := range []struct {
		handle  string
		backend string
		adopted bool
		want    bool
	}{
		{handle: "added", adopted: true, want: true},
		{handle: "joined", adopted: true},
		// Pre-merge review of the Rex join: the recorded pane may be reopened.
		{handle: "joined", backend: LauncherRex, adopted: true, want: true},
		{handle: "kept", adopted: true},
		{handle: "added"},
	} {
		agent := plannedAgent{adopted: test.adopted, plan: AgentPlan{Handle: test.handle}}
		journal.Backend = test.backend
		if got := joinAdoptionNeedsRecheck(agent, journal); got != test.want {
			t.Fatalf("join adoption progress for %q = %t, want %t", test.handle, got, test.want)
		}
	}
}

// An uncovered adopted join seat must not acquire another process after its
// source becomes live again. Kept seats and completed deltas are not claimants.
func TestJoinReplayRechecksAdoptedSourceBeforeAddingSeat(t *testing.T) {
	req, backend, _ := seedJoinJournal(t, testConversationID)
	inspector := req.NativeConversationInspectors[ClaudeProvider].(*recordingNativeInspector)
	beforeProofCalls := inspector.calls
	if beforeProofCalls == 0 {
		t.Fatal("initial adoption did not inspect source proof")
	}
	inspector.err = NewNativeConversationRefusal(NativeAdoptionSourceUnverified, errors.New("source is live elsewhere"))
	result, err := Reconcile(req)
	if err != nil || result.AggregateCode != 6 || result.Reason != NativeAdoptionSourceUnverified {
		t.Fatalf("join replay result = %#v, err = %v", result, err)
	}
	if backend.creates != 0 || inspector.calls != beforeProofCalls+1 {
		t.Fatalf("join replay created a second process: creates=%d proof calls=%d", backend.creates, inspector.calls)
	}
	if _, err := LoadJournal(req.Root); err != nil {
		t.Fatalf("refused join replay lost its journal: %v", err)
	}
}

func TestAdoptedConversationRefusesFreshModes(t *testing.T) {
	for _, test := range []struct {
		name   string
		fresh  bool
		policy ResumePolicy
	}{
		{name: "fresh flag", fresh: true, policy: ResumeEnabled},
		{name: "policy fresh", policy: ResumeFresh},
		{name: "policy disabled", policy: ResumeDisabled},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &reconcileBackend{name: "fresh-native-test", inspect: InspectAbsent}
			req := reconcileFixture(t, backend)
			req.Fresh = test.fresh
			req.Config.Agents[0].ResumePolicy = test.policy
			req.Config.Agents[0].AdoptConversation = testConversationID
			before := ConversationRecord{
				Version: ConversationVersion, Handle: "claude", State: CaptureReady, LaunchNonce: testLaunchNonce,
				Identity:          ConversationIdentity{Provider: ClaudeProvider, ID: testConversationID},
				ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
			}
			writeReconcileConversation(t, req, before)
			result, err := Reconcile(req)
			if err != nil || result.AggregateCode != 6 || result.Reason != "adoption_fresh_conflict" || backend.creates != 0 {
				t.Fatalf("fresh result = %#v, creates = %d, err = %v", result, backend.creates, err)
			}
			if !strings.Contains(result.Remedy, "adopt_conversation") {
				t.Fatalf("fresh conflict remedy = %q", result.Remedy)
			}
			after, err := LoadConversation(req.Root, "claude")
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("fresh start changed the adopted conversation: before=%#v after=%#v err=%v", before, after, err)
			}
		})
	}
}

type capabilityCountingAdapter struct {
	reconcileAdapter
	calls int
}

func (a *capabilityCountingAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	a.calls++
	return a.reconcileAdapter.Capabilities(ctx)
}

func TestNativeConversationRejectsDuplicateAcrossAdapterAliases(t *testing.T) {
	backend := &reconcileBackend{name: "adoption-alias-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	second := &capabilityCountingAdapter{reconcileAdapter: reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	_, firstExecutable := testExecutable(t, "first")
	_, secondExecutable := testExecutable(t, "second")
	request.Config.Agents[0].Adapter = firstExecutable
	request.Config.Agents[0].Command = []string{firstExecutable}
	request.Config.Agents[0].AdoptConversation = nativeID
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{
		Handle: "second", Adapter: secondExecutable, Command: []string{secondExecutable},
		ResumePolicy: ResumeEnabled, AdoptConversation: nativeID,
	})
	request.Adapters = map[string]HarnessAdapter{
		firstExecutable:  reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true},
		secondExecutable: second,
	}
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: inspector}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 || result.Agents[1].Reason != NativeAdoptionOtherOwner ||
		backend.creates != 1 || second.calls != 0 || inspector.calls != 2 {
		t.Fatalf("duplicate alias refusal = %#v, creates = %d, second probes = %d, inspections = %d, err = %v",
			result, backend.creates, second.calls, inspector.calls, err)
	}
}

// #2711 maintainer review: sibling ready, ticket, and pending owners were invisible to the selected session.
func TestNativeConversationSiblingRootOwnerRefuses(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	for _, provider := range []string{ClaudeProvider, PiProvider, AgyProvider} {
		ownerKinds := []string{"ready", "ticket"}
		if provider == PiProvider {
			ownerKinds = append(ownerKinds, "pending")
		}
		for _, ownerKind := range ownerKinds {
			t.Run(provider+"/"+ownerKind, func(t *testing.T) {
				request := reconcileFixture(t, &reconcileBackend{name: "adoption-sibling", inspect: InspectAbsent})
				sibling := openAdoptionSiblingRoot(t, request, "other")
				handle := request.Config.Agents[0].Handle
				lease, err := AcquireLease(sibling, testLaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.LockHandles(handle); err != nil {
					t.Fatal(err)
				}
				switch ownerKind {
				case "ready":
					record := ConversationRecord{
						Version: ConversationVersion, Handle: handle, State: CaptureReady, LaunchNonce: testLaunchNonce,
						Identity: ConversationIdentity{Provider: provider, ID: nativeID},
						ExecutionEvidence: &ConversationExecutionEvidence{
							Backend: "test", Profile: "test", Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: nativeID,
						},
					}
					if err := WriteConversation(sibling, lease, record); err != nil {
						t.Fatal(err)
					}
				case "pending":
					if err := WriteConversation(sibling, lease, ConversationRecord{
						Version: ConversationVersion, Handle: handle, State: CapturePending, LaunchNonce: testLaunchNonce,
						PiSession: &PiSessionConfirmation{Requested: nativeID, DispatchedAt: time.Now()},
					}); err != nil {
						t.Fatal(err)
					}
				default:
					ticket := adoptionSiblingTicket(t, request, sibling, handle, provider, nativeID)
					if err := WriteExecutionTicket(sibling, lease, ticket); err != nil {
						t.Fatal(err)
					}
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				inspector := &recordingNativeInspector{}
				mode := AdapterModeMint
				version := "test"
				if provider == AgyProvider {
					mode, version = AdapterModeCapture, AgyAdoptionVerifiedVersion
				}
				err = verifyAdoptedNativeConversation(context.Background(), request.Root,
					reconcileAdapter{name: provider, mode: mode},
					PlanRequest{Handle: handle, Session: request.Session, ProjectRoot: request.ProjectRoot, Cwd: request.ProjectRoot, LaunchNonce: testLaunchNonce},
					nativeID, version, map[string]NativeConversationInspector{provider: inspector})
				if nativeAdoptionReason(err) != NativeAdoptionOtherOwner || inspector.calls != 0 {
					t.Fatalf("sibling %s %s owner refusal = %v, inspections = %d", provider, ownerKind, err, inspector.calls)
				}
			})
		}
	}
}

// #2711 maintainer review: a symlinked selected session was skipped by the base directory scan.
func TestNativeConversationScansSymlinkedSelectedRoot(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	request := reconcileFixture(t, &reconcileBackend{name: "adoption-symlink", inspect: InspectAbsent})
	base := filepath.Dir(request.Root.Base())
	target := filepath.Join(t.TempDir(), "selected")
	if err := os.MkdirAll(filepath.Join(target, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "linked")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(link)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(link, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	request.Root = root
	request.Session = "linked"
	lease, err := AcquireLease(root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("other"); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(root, lease, ConversationRecord{
		Version: ConversationVersion, Handle: "other", State: CaptureReady, LaunchNonce: testLaunchNonce,
		Identity: ConversationIdentity{Provider: ClaudeProvider, ID: nativeID},
		ExecutionEvidence: &ConversationExecutionEvidence{
			Backend: "test", Profile: "test", Outcome: OutcomeCreated, LaunchNonce: testLaunchNonce, ConversationID: nativeID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	inspector := &recordingNativeInspector{}
	err = verifyAdoptedNativeConversation(context.Background(), request.Root,
		reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint},
		PlanRequest{Handle: "claude", Session: request.Session, ProjectRoot: request.ProjectRoot, Cwd: request.ProjectRoot, LaunchNonce: testLaunchNonce},
		nativeID, "test", map[string]NativeConversationInspector{ClaudeProvider: inspector})
	if nativeAdoptionReason(err) != NativeAdoptionOtherOwner || inspector.calls != 0 {
		t.Fatalf("symlinked selected-root owner refusal = %v, inspections = %d", err, inspector.calls)
	}
}

type gatedNativeInspector struct {
	calls   int
	started chan<- struct{}
	release <-chan struct{}
}

func (i *gatedNativeInspector) InspectNativeConversation(context.Context, NativeConversationInspection) error {
	i.calls++
	if i.calls == 2 {
		i.started <- struct{}{}
		<-i.release
	}
	return nil
}

// #2711 maintainer review: two direct session roots could both claim one native conversation.
func TestNativeConversationConcurrentRootsHaveOneOwner(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	backendA := &reconcileBackend{name: "adoption-race-a", inspect: InspectAbsent}
	requestA := reconcileFixture(t, backendA)
	requestA.Config.Agents[0].AdoptConversation = nativeID
	rootB := openAdoptionSiblingRoot(t, requestA, "other")
	backendB := &reconcileBackend{name: "adoption-race-b", inspect: InspectAbsent}
	requestB := requestA
	requestB.Root = rootB
	requestB.Session = "other"
	requestB.Backends = map[string]Backend{backendB.name: backendB}
	requestB.Launcher = backendB.name
	requestB.Preferences = []string{backendB.name}

	var initial sync.WaitGroup
	initial.Add(2)
	confirm := func(Plan, string) (bool, error) {
		initial.Done()
		initial.Wait()
		return true, nil
	}
	requestA.ConfirmTrust = confirm
	requestB.ConfirmTrust = confirm
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	requestA.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: &gatedNativeInspector{started: started, release: release}}
	requestB.NativeConversationInspectors = map[string]NativeConversationInspector{ClaudeProvider: &gatedNativeInspector{started: started, release: release}}

	type outcome struct {
		result ReconcileResult
		err    error
	}
	results := make(chan outcome, 2)
	go func() {
		result, err := Reconcile(requestA)
		results <- outcome{result: result, err: err}
	}()
	go func() {
		result, err := Reconcile(requestB)
		results <- outcome{result: result, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("neither adoption reached its locked source recheck")
	}
	close(release)
	created, refused := 0, 0
	for range 2 {
		select {
		case got := <-results:
			if got.err != nil {
				t.Fatal(got.err)
			}
			switch {
			case got.result.Outcome == OutcomeCreated && got.result.AggregateCode == 0:
				created++
			case got.result.Outcome == OutcomeActionRequired && got.result.Reason == NativeAdoptionOtherOwner:
				refused++
			default:
				t.Fatalf("concurrent adoption result = %#v", got.result)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent adoption did not finish")
		}
	}
	if created != 1 || refused != 1 {
		t.Fatalf("concurrent adoption created = %d, refused = %d", created, refused)
	}
}

func openAdoptionSiblingRoot(t *testing.T, request ReconcileRequest, name string) *fsq.DeliveryRoot {
	t.Helper()
	path := filepath.Join(filepath.Dir(request.Root.Base()), name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	agents, err := root.OpenOrCreateDirectChild("agents", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if err := agents.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func adoptionSiblingTicket(t *testing.T, request ReconcileRequest, root *fsq.DeliveryRoot, handle, provider, nativeID string) ExecutionTicket {
	t.Helper()
	executable, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	mode := AdapterModeMint
	version := "test"
	argv := []string{executable}
	backend, profile := CommandsBackendName, CommandsProfile().Identity()
	var dynamic []DynamicArg
	if provider == AgyProvider {
		mode, version = AdapterModeCapture, AgyInitVerifiedVersion
		argv = []string{executable, "--conversation", nativeID}
		backend, profile = "", ""
		dynamic = []DynamicArg{{Index: 2, Kind: DynamicArgConversationID}}
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: handle, LaunchNonce: testLaunchNonce, Mode: mode, Provider: provider, ProviderVersion: version,
		ConversationID: nativeID, Backend: backend, Profile: profile,
		ProjectRoot: request.ProjectRoot, SessionRoot: root.Base(), Cwd: request.ProjectRoot,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: argv, DynamicArgv: dynamic,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestNativeConversationRejectsAnotherSeatPendingTicket(t *testing.T) {
	fixture := newExecutionFixture(t)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	ticket := mustExecutionTicket(t, fixture, testLaunchNonce)
	ticket.Handle = "sibling"
	ticket.ConversationID = nativeID
	lease, err := AcquireLease(fixture.root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("sibling"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(fixture.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(fixture.root.Base(), executionDirectory, "sibling.json"))
	if err != nil {
		t.Fatal(err)
	}
	err = checkNativeConversationOwnersAcrossSessions(fixture.root, "", nil, "claude", ConversationIdentity{Provider: ClaudeProvider, ID: nativeID})
	var refusal *NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != NativeAdoptionOtherOwner {
		t.Fatalf("pending owner check = %v", err)
	}
	after, err := os.ReadFile(filepath.Join(fixture.root.Base(), executionDirectory, "sibling.json"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("pending owner ticket changed: %v", err)
	}
}

func TestPiNativeAdoptionUsesExactSessionResume(t *testing.T) {
	backend := &reconcileBackend{name: "pi-adoption-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	const nativeID = "11111111-1111-4111-8111-111111111111"
	_, executable := testExecutable(t, PiProvider)
	request.Config.Agents[0] = ProjectAgentConfig{Handle: "worker", Adapter: executable, Command: []string{executable}, ResumePolicy: ResumeEnabled, AdoptConversation: nativeID}
	adapter := NewPiAdapter(executable)
	adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{
		"--version": "1.2.0\n", "--help": "  --session-id <id>   Use exact project session ID, creating it if missing\n",
	}}
	request.Adapters = map[string]HarnessAdapter{executable: adapter}
	inspector := &recordingNativeInspector{}
	request.NativeConversationInspectors = map[string]NativeConversationInspector{PiProvider: inspector}

	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("pi adoption = %#v, %v", result, err)
	}
	if inspector.calls != 2 {
		t.Fatalf("pi source proof calls = %d, result=%+v", inspector.calls, result)
	}
	argv := result.Plan.Agents[0].Argv
	if len(argv) < 2 || argv[len(argv)-2] != "--session-id" || argv[len(argv)-1] != nativeID || result.Plan.Agents[0].ConversationID != nativeID {
		t.Fatalf("pi adoption resume argv = %v, conversation = %q", argv, result.Plan.Agents[0].ConversationID)
	}
}
