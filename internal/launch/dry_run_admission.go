package launch

import (
	"fmt"
	"reflect"
	"strings"
)

// reconcileDryRunAdmission performs only the admission reads before an apply
// obtains its write lease. Recovery, focus, rebind and create stay out of this
// path: their outcomes are previews, not partially applied launch operations.
func reconcileDryRunAdmission(request ReconcileRequest, journal LaunchJournal, hasJournal bool, nonce string, planned []plannedAgent, result *ReconcileResult) {
	refuse := func(reason string) {
		markPlannedAgents(result, planned, 6, reason)
		result.AggregateCode, result.Outcome = 6, OutcomeActionRequired
		if reason != "" {
			result.Reason = reason
		}
	}
	if result.AggregateCode != 0 {
		result.Outcome = OutcomeActionRequired
		result.Reason = firstReconcileReason(result.Agents, result.AggregateCode)
		return
	}
	if hasJournal {
		current, present, err := loadOptionalJournal(request.Root)
		if err != nil {
			refuse("launch_journal_unreadable")
			return
		}
		if !present || !reflect.DeepEqual(current, journal) {
			refuse("launch_journal_changed")
			return
		}
	}
	binding, hasBinding, err := loadOptionalBinding(request.Root)
	if err != nil {
		refuse("binding_unreadable")
		return
	}
	if hasBinding && binding.Backend == LauncherTMux {
		if pendingHandle, pendingErr := unresolvedFreshSeatReplace(request.Root, binding, ""); pendingErr != nil {
			refuse("ticket_unverified")
			result.Reason = pendingErr.Error()
			return
		} else if pendingHandle != "" {
			refuse("seat_replace_unresolved")
			result.Remedy = fmt.Sprintf("unresolved seat replace for %s; rerun amq launch seat replace --session %s --handle %s", pendingHandle, request.Session, pendingHandle)
			return
		}
	}
	if request.HeldLease != nil && request.HeldLease.LaunchNonce() != nonce {
		refuse("launch_lease_unavailable")
		return
	}
	inspection, err := inspectLeaseLocked(request.Root)
	if err != nil {
		refuse(err.Error())
		return
	}
	if inspection.State == LeaseValid {
		refuse((&LeaseHeldError{Nonce: inspection.Nonce, Evidence: inspection.Evidence, Holder: inspection.Holder}).Error())
		return
	}
	if inspection.State == LeaseUnverified {
		refuse((&LeaseUnverifiedError{Evidence: inspection.Evidence}).Error())
		return
	}
	if inspection.State != LeaseStale && inspection.State != LeaseMissing {
		refuse("launch_lease_unavailable")
		return
	}
	if request.RebootGeneration != "" && (!hasBinding || request.RebootGeneration != binding.EffectiveGeneration()) {
		refuse("binding_changed")
		return
	}
	requested := strings.TrimSpace(request.Launcher)
	if requested == "" {
		requested = LauncherAuto
	}
	selected := requested
	if hasJournal {
		selected = journal.Backend
	} else if requested == LauncherAuto && hasBinding {
		selected = binding.Backend
	}
	if selected == LauncherAuto {
		var ok bool
		selected, _, _, ok, err = selectPreferredBackend(request)
		if err != nil {
			refuse(fmt.Sprintf("%d", reconcileErrorCode(err)))
			result.Reason = err.Error()
			return
		}
		if !ok {
			refuse("launcher_not_available")
			return
		}
	}
	backend := request.Backends[selected]
	if backend == nil {
		if hasJournal {
			refuse("journaled_launcher_not_available")
		} else {
			refuse("launcher_not_available")
		}
		result.Backend = selected
		return
	}
	detect := backend.Detect()
	if err := detect.Validate(); err != nil {
		refuse("backend_reconciliation_failed")
		result.Reason = err.Error()
		return
	}
	if !detect.Available {
		refuse("launcher_not_available")
		result.Backend = selected
		if len(detect.Degradations) > 0 {
			result.Detail = detect.Degradations[0].Reason
		}
		return
	}
	result.Backend = selected
	if hasJournal && (detect.Profile.Identity() != journal.Profile || detect.HostIdentity != journal.HostIdentity || detect.InstanceIdentity != journal.InstanceIdentity) {
		refuse("launch_journal_context_mismatch")
		return
	}
	if !hasBinding {
		result.Outcome = OutcomeWouldCreate
		if hasJournal {
			result.Outcome = OutcomeWouldRecover
		}
		return
	}
	boundBackend := request.Backends[binding.Backend]
	if boundBackend == nil {
		refuse("bound_launcher_not_available")
		return
	}
	boundDetect := boundBackend.Detect()
	if err := boundDetect.Validate(); err != nil {
		refuse("backend_reconciliation_failed")
		result.Reason = err.Error()
		return
	}
	currentHost := request.HostIdentity
	if currentHost == "" {
		currentHost = boundDetect.HostIdentity
	}
	if currentHost != "" && binding.HostIdentity != currentHost {
		refuse("foreign_binding")
		return
	}
	if !boundDetect.Available {
		refuse("bound_launcher_not_available")
		return
	}
	if binding.InstanceIdentity != "" && boundDetect.InstanceIdentity != binding.InstanceIdentity {
		refuse("backend_identity_changed")
		return
	}
	layout, err := boundBackend.Inspect(InspectRequest{Binding: binding, Root: request.Root})
	if err != nil {
		refuse("backend_reconciliation_failed")
		result.Reason = err.Error()
		return
	}
	if hasJournal {
		if layout.ActionRequired || layout.Status == InspectUnknown {
			refuse("inspect_unknown")
			result.Evidence = layout.Evidence
			return
		}
		if journal.JoinBinding != nil && !reflect.DeepEqual(*journal.JoinBinding, binding) {
			refuse("launch_journal_binding_conflict")
			return
		}
		if journalMatchesBinding(journal, binding) && journal.Phase != JournalCreated && journal.JoinBinding == nil {
			refuse("launch_journal_incomplete")
			return
		}
		result.Outcome = OutcomeWouldRecover
		return
	}
	if request.RebootGeneration != "" && (layout.ActionRequired || layout.Status != InspectAbsent) {
		refuse("layout_changed")
		return
	}
	switch layout.Status {
	case InspectUnknown:
		refuse("inspect_unknown")
		result.Evidence = layout.Evidence
	case InspectPresent:
		attachSafe := true
		for _, agent := range planned {
			attachSafe = attachSafe && !agent.write
		}
		if binding.Backend == selected && binding.Profile == detect.Profile.Identity() {
			if !attachSafe {
				refuse("binding_present_without_resumable_conversation")
				return
			}
			_, canFocus := backend.(BackendFocuser)
			if !canFocus || !detect.Profile.Has(CapFocus) {
				refuse("bound_launcher_cannot_focus")
				return
			}
			result.Outcome = OutcomeWouldAttach
			result.Evidence = layout.Evidence
			return
		}
		if !request.Rebind || request.ConfirmRebind == nil {
			refuse("present_binding_incompatible")
			return
		}
		disposition, confirmed, confirmErr := request.ConfirmRebind(binding, false)
		if confirmErr != nil {
			refuse("backend_reconciliation_failed")
			result.Reason = confirmErr.Error()
			return
		}
		if !confirmed || (disposition != RebindClose && disposition != RebindLeave) {
			refuse("rebind_not_confirmed")
			return
		}
		result.Outcome = OutcomeWouldCreate
	case InspectAbsent:
		if binding.Backend != selected && !request.Rebind {
			if requested == LauncherAuto {
				refuse("launcher_not_available")
			} else {
				refuse("explicit_rebind_required")
			}
			return
		}
		if binding.Backend != selected && request.Rebind {
			if request.ConfirmRebind == nil {
				refuse("rebind_confirmation_required")
				return
			}
			disposition, confirmed, confirmErr := request.ConfirmRebind(binding, false)
			if confirmErr != nil {
				refuse("backend_reconciliation_failed")
				result.Reason = confirmErr.Error()
				return
			}
			if !confirmed || (disposition != RebindClose && disposition != RebindLeave) {
				refuse("rebind_not_confirmed")
				return
			}
		}
		result.Outcome = OutcomeWouldCreate
	default:
		refuse("backend_reconciliation_failed")
		result.Reason = fmt.Sprintf("backend returned invalid Inspect status %q", layout.Status)
	}
}
