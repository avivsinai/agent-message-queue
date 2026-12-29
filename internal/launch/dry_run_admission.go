package launch

import (
	"fmt"
	"reflect"
	"strings"
)

// reconcileDryRunAdmission performs only the admission reads before an apply
// obtains its write lease. Recovery, focus, rebind and create stay out of this
// path: their outcomes are previews, not partially applied launch operations.
func reconcileDryRunAdmission(request ReconcileRequest, journal LaunchJournal, hasJournal bool, nonce string, planned []plannedAgent, result *ReconcileResult) (returnErr error) {
	refuse := func(reason string) {
		markPlannedAgents(result, planned, 6, reason)
		result.AggregateCode, result.Outcome = 6, OutcomeActionRequired
		if reason != "" {
			result.Reason = reason
		}
	}
	backendFailure := func(err error) {
		code := reconcileErrorCode(err)
		markPlannedAgents(result, planned, code, "backend_reconciliation_failed")
		result.AggregateCode, result.Outcome, result.Reason = code, OutcomeActionRequired, err.Error()
	}
	if result.AggregateCode != 0 {
		if binding, bound, err := loadOptionalBinding(request.Root); err == nil && bound && !hasJournal && refuseEndedBinding(request, planned, binding, result) {
			return
		}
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
			result.Remedy = unresolvedReplaceRemedy(request.Root, request.Session, pendingHandle)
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
	if hasJournal {
		var classification ReconcileResult
		backendName, _, _, _, recoveredCreate, classifyErr := classifyJournalRecovery(request, journal, binding, hasBinding, &classification)
		if classifyErr != nil {
			return classifyErr
		}
		if classification.Outcome == OutcomeActionRequired {
			result.Outcome, result.Reason = classification.Outcome, classification.Reason
			result.Recovery = classification.Recovery
			markPlannedAgents(result, planned, 6, classification.Reason)
			result.AggregateCode = 6
			return nil
		}
		created := hasBinding && journalMatchesBinding(journal, binding)
		recreates := journal.JoinBinding == nil && !recoveredCreate && !created
		if recreates && refuseSecondTeam(request.Root, nil, planned, false, true, result) {
			return nil
		}
		result.Backend = backendName
		result.Outcome = OutcomeWouldRecover
		result.Recovery = classification.Recovery
		return nil
	}
	requested := strings.TrimSpace(request.Launcher)
	if requested == "" {
		requested = LauncherAuto
	}
	selected := requested
	if requested == LauncherAuto && hasBinding {
		selected = binding.Backend
	}
	if selected == LauncherAuto {
		var ok bool
		selected, _, _, ok, err = selectPreferredBackend(request)
		if err != nil {
			backendFailure(err)
			return
		}
		if !ok {
			refuse("launcher_not_available")
			return
		}
	}
	backend := request.Backends[selected]
	if backend == nil {
		refuse("launcher_not_available")
		result.Backend = selected
		return
	}
	detect := backend.Detect()
	if err := detect.Validate(); err != nil {
		backendFailure(err)
		return
	}
	if !detect.Available {
		refuse("launcher_not_available")
		result.Backend = selected
		savedLauncher := ""
		if hasBinding {
			savedLauncher = binding.Backend
		}
		refuseLauncherNotAvailable(result, request, selected, detect, savedLauncher)
		return
	}
	result.Backend = selected
	// A preview refuses the placement that the create would refuse.
	wouldCreate := func() {
		if _, err := admitCreatePlacement(request, selected, backend); err != nil {
			refuse(PlacementUnsupportedReason)
			result.Detail = err.Error()
			return
		}
		result.Outcome = OutcomeWouldCreate
	}
	if !hasBinding {
		if !refuseSecondTeam(request.Root, nil, planned, false, true, result) {
			wouldCreate()
		}
		return nil
	}
	boundBackend := request.Backends[binding.Backend]
	if boundBackend == nil {
		refuse("bound_launcher_not_available")
		return
	}
	boundDetect := boundBackend.Detect()
	if err := boundDetect.Validate(); err != nil {
		backendFailure(err)
		return
	}
	currentHost := boundDetect.hostIdentity()
	bindingForeign := compareHostIdentity(binding.HostIdentity, currentHost) != identityMatch
	requestForeign := request.HostIdentity != "" && compareHostIdentity(request.HostIdentity, currentHost) != identityMatch
	if bindingForeign || requestForeign {
		if refuseSecondTeam(request.Root, &binding, planned, true, false, result) {
			return
		}
		refuse("foreign_binding")
		result.Remedy = foreignBindingRemedy(request.Session, binding, boundDetect.hostIdentityOr(request.HostIdentity), boundDetect.InstanceIdentity, selected, false)
		recorded, current := binding.HostIdentity, currentHost.identity()
		if requestForeign && !bindingForeign {
			recorded, current = request.HostIdentity, currentHost.identity()
		}
		result.Evidence = withHostIdentityEvidence(result.Evidence, recorded, current)
		result.Evidence = withAdditionalEvidence(result.Evidence, unprovenRebindEvidence(request.Root, &binding, planned, true))
		return
	}
	if !boundDetect.Available {
		refuse("bound_launcher_not_available")
		return
	}
	if binding.InstanceIdentity != "" && boundDetect.InstanceIdentity != binding.InstanceIdentity {
		if refuseSecondTeam(request.Root, &binding, planned, false, false, result) {
			return
		}
		refuse("backend_identity_changed")
		result.Remedy = foreignBindingRemedy(request.Session, binding, boundDetect.hostIdentityOr(request.HostIdentity), boundDetect.InstanceIdentity, selected, false)
		result.Evidence = withAdditionalEvidence(result.Evidence, unprovenRebindEvidence(request.Root, &binding, planned, false))
		return
	}
	layout, err := boundBackend.Inspect(InspectRequest{Binding: binding, Root: request.Root})
	if err != nil {
		backendFailure(err)
		return
	}
	if request.RebootGeneration != "" && (layout.ActionRequired || layout.Status != InspectAbsent) {
		refuse("layout_changed")
		return
	}
	switch layout.Status {
	case InspectUnknown:
		result.Evidence = layout.Evidence
		if binding.Backend == selected && refuseEndedLayout(request, backend, planned, binding, layout, result) {
			return
		}
		refuse("inspect_unknown")
		if binding.Backend == LauncherTMux {
			result.Remedy = unknownTmuxRemedy(binding, layout.Evidence)
		}
		if layout.Evidence == ghosttyHiddenEvidence {
			result.Remedy = ghosttyHiddenRemedy
		}
	case InspectPresent:
		attachSafe := true
		for _, agent := range planned {
			attachSafe = attachSafe && !agent.write
		}
		if binding.Backend == selected && binding.Profile == detect.Profile.Identity() {
			seats, join, reason := reconcileLiveSeats(request, binding, planned)
			result.Seats = seats
			if reason != "" {
				if reason != ReasonLiveParticipantRefused || !refuseEndedLayout(request, backend, planned, binding, layout, result) {
					refuse(reason)
				}
				return
			}
			if join {
				refuseEndedLayout(request, backend, planned, binding, layout, result)
				result.Outcome = OutcomeWouldCreate
				return
			}
			if ended := endedBoundSeats(request, backend, binding, result.Agents); len(ended) > 0 {
				if recoversInPlace(request, binding, planned, ended) {
					result.Outcome = OutcomeWouldRecover
				} else {
					refuseEndedSeats(request, planned, ended, binding, result)
				}
				return
			}
			if !attachSafe || layoutLacksPlannedSeat(result, planned, binding) {
				refuse("binding_present_without_resumable_conversation")
				result.Remedy = liveJoinRemedy(request, binding)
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
		// A preview does not confirm or carry out a launcher rebind.
		refuse("present_binding_incompatible")
		return
	case InspectAbsent:
		if refuseSecondTeam(request.Root, &binding, planned, false, true, result) {
			return
		}
		if binding.Backend != selected && !request.Rebind {
			if requested == LauncherAuto {
				refuse("launcher_not_available")
			} else {
				refuse("explicit_rebind_required")
			}
			return
		}
		if binding.Backend != selected && request.Rebind {
			refuse("rebind_confirmation_required")
			return
		}
		wouldCreate()
	default:
		backendFailure(fmt.Errorf("backend returned invalid Inspect status %q", layout.Status))
	}
	return nil
}
