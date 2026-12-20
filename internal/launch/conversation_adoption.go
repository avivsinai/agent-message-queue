package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	NativeAdoptionTargetOccupied   = "adoption_target_occupied"
	NativeAdoptionSourceUnverified = "adoption_source_owner_unverified"
	NativeAdoptionSourceIncomplete = "adoption_source_incomplete"
	NativeAdoptionSourceUnreadable = "adoption_source_unreadable"
	NativeConfigInvalid            = "adoption_config_invalid"
	NativeAdoptionCwdMismatch      = "adoption_cwd_mismatch"
	NativeAdoptionOtherOwner       = "adoption_conversation_owned"
	NativeAdoptionUnsupported      = "adoption_provider_unsupported"
	NativeAdoptionInvalidID        = "adoption_conversation_invalid"
)

// NativeConversationRefusalError preserves a stable adoption reason without
// adding a process exit-code family. A failed proof never permits fresh fallback.
type NativeConversationRefusalError struct {
	Code  string
	Cause error
}

func (err *NativeConversationRefusalError) Error() string {
	if err.Cause == nil {
		return err.Code
	}
	return fmt.Sprintf("%s: %v", err.Code, err.Cause)
}
func (err *NativeConversationRefusalError) Unwrap() error { return err.Cause }

// NewNativeConversationRefusal constructs a read-only source-proof refusal.
func NewNativeConversationRefusal(code string, cause error) error {
	return &NativeConversationRefusalError{Code: code, Cause: cause}
}

// NativeConversationInspection is the declared destination and selected native
// conversation. Implementations inspect provider-owned evidence only. They do
// not launch, signal, or write to a harness, and do not modify AMQ state.
type NativeConversationInspection struct {
	Root         *fsq.DeliveryRoot
	Handle       string
	Conversation ConversationIdentity
	ProjectRoot  string
	Cwd          string
	CwdIdentity  string
	LaunchNonce  string
	// ProviderVersion is the verified installed provider release.
	ProviderVersion string
	// EnvOverlay is the declared target provider environment. Inspectors use
	// only provider data-directory settings; source environments are never copied.
	EnvOverlay map[string]string
}

// NativeConversationInspector verifies ownership and completion of one exited
// source conversation, and refuses if a current or ambiguous owner remains.
type NativeConversationInspector interface {
	InspectNativeConversation(context.Context, NativeConversationInspection) error
}

func nativeAdoptionCause(err error) string {
	var refusal *NativeConversationRefusalError
	if errors.As(err, &refusal) && refusal.Cause != nil {
		return refusal.Cause.Error()
	}
	return err.Error()
}

func nativeAdoptionReason(err error) string {
	var refusal *NativeConversationRefusalError
	if errors.As(err, &refusal) && refusal.Code != "" {
		return refusal.Code
	}
	return NativeAdoptionSourceUnverified
}

// planAdoptedNativeConversation uses the adapter's ordinary resume plan after
// provider-owned ownership and completion proof. The synthetic conversation is
// only planning input; the ordinary ticket/journal/commit path owns persistence.
func planAdoptedNativeConversation(ctx context.Context, root *fsq.DeliveryRoot, adapter HarnessAdapter, base PlanRequest, nativeID, providerVersion string, inspectors map[string]NativeConversationInspector) (AgentPlan, error) {
	if err := verifyAdoptedNativeConversation(ctx, root, adapter, base, nativeID, providerVersion, inspectors); err != nil {
		return AgentPlan{}, err
	}
	return planResume(adapter, root, base, ConversationRecord{Identity: ConversationIdentity{Provider: adapter.Name(), ID: nativeID}})
}

func verifyAdoptedNativeConversation(ctx context.Context, root *fsq.DeliveryRoot, adapter HarnessAdapter, base PlanRequest, nativeID, providerVersion string, inspectors map[string]NativeConversationInspector) error {
	return verifyAdoptedNativeConversationRecovery(ctx, root, adapter, base, nativeID, providerVersion, "", false, inspectors)
}

func verifyAdoptedNativeConversationRecovery(ctx context.Context, root *fsq.DeliveryRoot, adapter HarnessAdapter, base PlanRequest, nativeID, providerVersion, recoveryNonce string, recoveredBackend bool, inspectors map[string]NativeConversationInspector) error {
	// Codex remains a temporary missing-inspector limit until its resume-proof work adds one.
	if adapter.Name() != ClaudeProvider && adapter.Name() != PiProvider && adapter.Name() != AgyProvider {
		return NewNativeConversationRefusal(NativeAdoptionUnsupported, fmt.Errorf("provider %q cannot adopt native conversations", adapter.Name()))
	}
	identity := ConversationIdentity{Provider: adapter.Name(), ID: nativeID}
	if err := validateConversation(identity, adapter.Name()); err != nil {
		return NewNativeConversationRefusal(NativeAdoptionInvalidID, err)
	}
	if root == nil {
		return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, fmt.Errorf("a pinned session root is required before adoption"))
	}
	record, recordErr := LoadConversation(root, base.Handle)
	ticket, ticketErr := LoadExecutionTicket(root, base.Handle)
	ownReplayRecord := errors.Is(recordErr, os.ErrNotExist) || (recordErr == nil &&
		record.Handle == base.Handle && record.LaunchNonce == recoveryNonce &&
		((record.State == CapturePending && (record.PiSession == nil || record.PiSession.Requested == nativeID)) ||
			(record.State == CaptureReady && record.Identity == identity)))
	ownReplayTicket := errors.Is(ticketErr, os.ErrNotExist) || (ticketErr == nil &&
		ticket.Handle == base.Handle && ticket.LaunchNonce == recoveryNonce &&
		ticket.Provider == adapter.Name() && ticket.ConversationID == nativeID)
	ownReplayClaim := recoveryNonce != "" && recoveryNonce == base.LaunchNonce && ownReplayRecord && ownReplayTicket
	if recordErr == nil && !ownReplayClaim {
		if record.State == CapturePending {
			return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, errors.New(unfinishedNativeClaimRemedy(base.Handle)))
		}
		if remedy := staleNativeDeclarationRemedy(base.Handle, record, identity); remedy != "" {
			return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, errors.New(remedy))
		}
		return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, fmt.Errorf("seat %s already has a conversation record", base.Handle))
	} else if recordErr != nil && !errors.Is(recordErr, os.ErrNotExist) {
		return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, fmt.Errorf("inspect seat %s conversation record: %w", base.Handle, recordErr))
	}
	if ticketErr == nil && !ownReplayClaim {
		return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, fmt.Errorf("seat %s already has an execution ticket", base.Handle))
	} else if ticketErr != nil && !errors.Is(ticketErr, os.ErrNotExist) {
		return NewNativeConversationRefusal(NativeAdoptionTargetOccupied, fmt.Errorf("inspect seat %s execution ticket: %w", base.Handle, ticketErr))
	}
	if err := checkNativeConversationOwnersAcrossSessions(root, base.Session, base.nativeAdoptionBase, base.Handle, identity); err != nil {
		return err
	}
	cwd := base.Cwd
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(base.ProjectRoot, cwd)
	}
	resolvedCwd, err := resolvedPath(cwd)
	if err != nil {
		return NewNativeConversationRefusal(NativeAdoptionCwdMismatch, fmt.Errorf("resolve the declared seat working directory: %w", err))
	}
	cwdIdentity, err := fsq.StableTreeIdentity(resolvedCwd)
	if err != nil {
		return NewNativeConversationRefusal(NativeAdoptionCwdMismatch, fmt.Errorf("identify the declared seat working directory: %w", err))
	}
	if recoveredBackend {
		return nil
	}
	inspector := inspectors[identity.Provider]
	if inspector == nil {
		return NewNativeConversationRefusal(NativeAdoptionSourceUnverified, fmt.Errorf("native provider evidence is unavailable for %s", identity.Provider))
	}
	return inspector.InspectNativeConversation(ctx, NativeConversationInspection{
		Root: root, Handle: base.Handle, Conversation: identity,
		ProjectRoot: base.ProjectRoot, Cwd: resolvedCwd, CwdIdentity: cwdIdentity,
		LaunchNonce: base.LaunchNonce, ProviderVersion: providerVersion, EnvOverlay: cloneEnv(base.EnvOverlay),
	})
}

// An unfinished target claim must retain its original declaration and journal.
// Ordinary adoption retry cannot safely create a replacement claim from this state.
func unfinishedNativeClaimRemedy(handle string) string {
	return fmt.Sprintf("seat %s has an unacknowledged launch claim. Keep adopt_conversation for %s and its exact native ID. Inspect the original launch journal and provider execution before deliberately abandoning the claim. Automatic recovery without the original journal is unavailable", handle, handle)
}

// A different ready conversation makes a retained declaration stale. Removing
// the declaration is deliberate here; it is never rewritten by a launch.
func staleNativeDeclarationRemedy(handle string, record ConversationRecord, wanted ConversationIdentity) string {
	if record.State != CaptureReady || record.Identity == wanted {
		return ""
	}
	return fmt.Sprintf("seat %s already has its own conversation; remove adopt_conversation for %s from .amq/launch.json", handle, handle)
}

// revalidateAdoptedNativeConversations rechecks before the first durable claim.
// Replay accepts absent claim files only at the journal's nonce. A present
// claim must match it fully. Reclaim supplies process proof only for its live
// backend; otherwise replay revalidates the source. Other seats stay checked.

func revalidateAdoptedNativeConversations(ctx context.Context, request ReconcileRequest, planned []plannedAgent, recoveryNonce string, recoveredBackend bool) (int, error) {
	for i, agent := range planned {
		if !agent.adopted {
			continue
		}
		base := PlanRequest{
			Handle: agent.plan.Handle, Session: request.Session, ProjectRoot: request.ProjectRoot,
			Cwd: agent.plan.Cwd, LaunchNonce: agent.plan.LaunchNonce, EnvOverlay: cloneEnv(agent.plan.EnvOverlay),
			nativeAdoptionBase: request.nativeAdoptionBase,
		}
		if err := verifyAdoptedNativeConversationRecovery(ctx, request.Root, agent.adapter, base, agent.plan.ConversationID, agent.providerVersion, recoveryNonce, recoveredBackend, request.NativeConversationInspectors); err != nil {
			return i, err
		}
	}
	return -1, nil
}

// joinAdoptionNeedsRecheck excludes kept seats and seats whose join already
// has durable progress. Their process belongs to this join, not a new claimant.
// A Rex seat starts its agent only once the binding is published, so while the
// join is pending its recorded pane proves no process.
func joinAdoptionNeedsRecheck(agent plannedAgent, journal LaunchJournal) bool {
	if !agent.adopted || slices.Contains(journal.JoinKept, agent.plan.Handle) {
		return false
	}
	if journal.Backend == LauncherRex {
		return true
	}
	return !slices.ContainsFunc(journal.JoinDeltas, func(delta JoinDelta) bool {
		return delta.Handle == agent.plan.Handle
	})
}

func freshNativeDeclarationRemedy(handle string, record ConversationRecord, wanted ConversationIdentity) string {
	if remedy := staleNativeDeclarationRemedy(handle, record, wanted); remedy != "" {
		return remedy
	}
	if record.State == CapturePending {
		return fmt.Sprintf("seat %s has an unacknowledged claim. Removing adopt_conversation for %s before a fresh start abandons that claim; a pending adoption without its original journal cannot be retried automatically", handle, handle)
	}
	return fmt.Sprintf("remove adopt_conversation for %s from .amq/launch.json before an intentional fresh start", handle)
}

func checkNativeConversationOwnersAcrossSessions(root *fsq.DeliveryRoot, session string, base *fsq.DeliveryRoot, handle string, identity ConversationIdentity) error {
	baseRoot, closeBase, err := openNativeAdoptionBase(root, session, base)
	if err != nil {
		return NewNativeConversationRefusal(NativeAdoptionOtherOwner, err)
	}
	defer func() { _ = closeBase() }()
	selectedIsBase := os.SameFile(baseRoot.FileInfo(), root.FileInfo())
	if err := checkNativeConversationOwnersInRoot(baseRoot, handle, identity, selectedIsBase); err != nil {
		return err
	}
	// The selected root may be a symlink, which ReadDir does not report as a
	// directory. Always scan it directly with its same-handle exemption.
	if !selectedIsBase {
		if err := checkNativeConversationOwnersInRoot(root, handle, identity, true); err != nil {
			return err
		}
	}
	entries, err := baseRoot.ReadDir(".")
	if err != nil {
		return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("list native adoption base root: %w", err))
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child, err := baseRoot.OpenDirectChild(entry.Name())
		if err != nil {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("open sibling root %s: %w", filepath.Join(baseRoot.Base(), entry.Name()), err))
		}
		agents, statErr := child.Stat("agents")
		if errors.Is(statErr, os.ErrNotExist) {
			_ = child.Close()
			continue
		}
		if statErr != nil {
			_ = child.Close()
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("inspect sibling root %s agents: %w", child.Base(), statErr))
		}
		if !agents.IsDir() {
			_ = child.Close()
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("sibling root %s agents is not a directory", child.Base()))
		}
		selected := os.SameFile(child.FileInfo(), root.FileInfo())
		if selected {
			if err := child.Close(); err != nil {
				return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("close selected root %s: %w", child.Base(), err))
			}
			continue
		}
		checkErr := checkNativeConversationOwnersInRoot(child, handle, identity, false)
		closeErr := child.Close()
		if checkErr != nil {
			return checkErr
		}
		if closeErr != nil {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("close sibling root %s: %w", child.Base(), closeErr))
		}
	}
	return nil
}

func openNativeAdoptionBase(root *fsq.DeliveryRoot, session string, opened *fsq.DeliveryRoot) (*fsq.DeliveryRoot, func() error, error) {
	if opened != nil {
		return opened, func() error { return nil }, nil
	}
	basePath := root.Base()
	if session != "" {
		basePath = filepath.Dir(basePath)
	}
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		return nil, nil, err
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		return nil, nil, err
	}
	return base, base.Close, nil
}

// acquireNativeAdoptionBaseLock runs innermost, after the session lease and
// handle locks. It never waits for a session-creation or session lease lock.
// The same opened base root guards the final scan through ticket durability.
func acquireNativeAdoptionBaseLock(request *ReconcileRequest, planned []plannedAgent) (func() error, error) {
	adopted := slices.ContainsFunc(planned, func(agent plannedAgent) bool { return agent.adopted })
	if !adopted {
		return nil, nil
	}
	base, _, err := openNativeAdoptionBase(request.Root, request.Session, nil)
	if err != nil {
		return nil, err
	}
	request.nativeAdoptionBase = base
	file, err := openAdvisoryLock(base, "meta/launch/native-adoption.lock")
	if err != nil {
		_ = base.Close()
		return nil, err
	}
	if err := lockExclusive(file); err != nil {
		_ = file.Close()
		_ = base.Close()
		return nil, err
	}
	released := false
	return func() error {
		if released {
			return nil
		}
		released = true
		request.nativeAdoptionBase = nil
		return errors.Join(lock.Unlock(file), file.Close(), base.Close())
	}, nil
}

func checkNativeConversationOwnersInRoot(root *fsq.DeliveryRoot, handle string, identity ConversationIdentity, selected bool) error {
	entries, err := root.ReadDir(conversationDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("list owned conversations: %w", err))
	}
	for _, entry := range entries {
		otherHandle, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || (selected && otherHandle == handle) {
			continue
		}
		record, err := LoadConversation(root, otherHandle)
		if err != nil {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("read conversation owner %s: %w", otherHandle, err))
		}
		if record.State == CaptureReady && record.Identity == identity {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("seat %s already owns native conversation %s in root %s", otherHandle, identity.ID, root.Base()))
		}
		if record.State == CapturePending && record.PiSession != nil &&
			identity.Provider == PiProvider && record.PiSession.Requested == identity.ID {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("seat %s already requested native conversation %s", otherHandle, identity.ID))
		}
	}
	tickets, err := root.ReadDir(executionDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("list execution conversations: %w", err))
	}
	for _, entry := range tickets {
		otherHandle, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || (selected && otherHandle == handle) {
			continue
		}
		ticket, err := LoadExecutionTicket(root, otherHandle)
		if err != nil {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("read execution owner %s: %w", otherHandle, err))
		}
		if ticket.Provider == identity.Provider && ticket.ConversationID == identity.ID {
			return NewNativeConversationRefusal(NativeAdoptionOtherOwner, fmt.Errorf("seat %s has an execution ticket for native conversation %s", otherHandle, identity.ID))
		}
	}
	return nil
}
