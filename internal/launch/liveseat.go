package launch

import (
	"slices"
	"strings"
)

const (
	SeatKept    = "kept"
	SeatCreated = "created"
	SeatRefused = "refused"
)

const (
	ReasonLiveParticipantRefused = "live_participant_refused"
	ReasonCohortRefused          = "cohort_refused"
)

const (
	StartModeResumed = "resumed"
	StartModeFresh   = "fresh"
)

const (
	OnLiveRefuse = "refuse"
	OnLiveKeep   = "keep"
)

// SeatFacts is the observation for one desired handle. Keep eligibility is
// the conjunction of managed, owned, attached, and live; hostile facts
// (foreign, stale, profile mismatch, unknown inspect) fail closed.
type SeatFacts struct {
	Handle       string
	Managed      bool
	Owned        bool
	Attached     bool
	Live         bool
	Inspect      InspectStatus
	Foreign      bool
	Stale        bool
	ProfileMatch bool
	Missing      bool
	OnLive       string
}

// SeatDisposition is the Apply preflight row for one handle.
type SeatDisposition struct {
	Handle     string
	Decision   string
	ReasonCode string
	StartMode  string
}

func eligibleToKeep(facts SeatFacts) bool {
	return facts.Managed && facts.Owned && facts.Attached && facts.Live &&
		facts.Inspect == InspectPresent && facts.ProfileMatch && !facts.Foreign && !facts.Stale && !facts.Missing
}

// classifyLiveSeats applies the cohort rule as a pure function: any refused
// live seat turns remaining missing seats into cohort_refused; if every live
// seat is kept, missing seats are created.
func classifyLiveSeats(roster []SeatFacts) []SeatDisposition {
	rows := make([]SeatDisposition, 0, len(roster))
	refused := false
	for _, facts := range roster {
		row := classifyOneLiveSeat(facts)
		if row.Decision == SeatRefused {
			refused = true
		}
		rows = append(rows, row)
	}
	if !refused {
		return rows
	}
	for i := range rows {
		if rows[i].Decision == SeatCreated {
			rows[i] = SeatDisposition{
				Handle: rows[i].Handle, Decision: SeatRefused,
				ReasonCode: ReasonCohortRefused,
			}
		}
	}
	return rows
}

func classifyOneLiveSeat(facts SeatFacts) SeatDisposition {
	if eligibleToKeep(facts) {
		if facts.OnLive == OnLiveKeep {
			return SeatDisposition{Handle: facts.Handle, Decision: SeatKept, StartMode: StartModeResumed}
		}
		return SeatDisposition{Handle: facts.Handle, Decision: SeatRefused, ReasonCode: ReasonLiveParticipantRefused}
	}
	if facts.Missing && facts.Inspect == InspectAbsent && !facts.Foreign && !facts.Stale {
		return SeatDisposition{Handle: facts.Handle, Decision: SeatCreated, StartMode: StartModeFresh}
	}
	return SeatDisposition{Handle: facts.Handle, Decision: SeatRefused, ReasonCode: ReasonLiveParticipantRefused}
}

type liveJoinBackend interface {
	supportsLiveJoin() bool
}

func omittedPlacementJoinSupported(backend Backend, placement *Placement) bool {
	if placement != nil {
		return false
	}
	joiner, ok := backend.(liveJoinBackend)
	return ok && joiner.supportsLiveJoin()
}

func onLiveKeepHandles(participants []PrepareParticipant) []string {
	handles := make([]string, 0)
	for _, participant := range participants {
		if participant.OnLive == OnLiveKeep {
			handles = append(handles, participant.Handle)
		}
	}
	return handles
}

// agentsForCreate returns the seats that this create opens: all of them, or the
// ones that the joined layout has no terminal for. A joining seat that resumes
// its saved conversation has no record to write, so the record does not decide.
func agentsForCreate(planned []plannedAgent, joinBinding *BindingRecord) []plannedAgent {
	if joinBinding == nil {
		return planned
	}
	filtered := make([]plannedAgent, 0, len(planned))
	for _, agent := range planned {
		if _, bound := findBoundResource(*joinBinding, agent.plan.Handle); bound == 0 {
			filtered = append(filtered, agent)
		}
	}
	return filtered
}

// markJoinRows completes the rows of a join: a joining seat that resumes its
// conversation, and a kept seat without a saved conversation, which needs none
// while it runs.
func markJoinRows(binding BindingRecord, planned []plannedAgent, result *ReconcileResult) {
	for i := range result.Seats {
		seat := &result.Seats[i]
		for _, agent := range planned {
			if seat.Decision == SeatCreated && agent.plan.Handle == seat.Handle && result.Agents[agent.index].ConversationDisposition == DispositionResumed {
				seat.StartMode = StartModeResumed
			}
		}
	}
	for i := range result.Agents {
		row := &result.Agents[i]
		if _, kept := findBoundResource(binding, row.Handle); kept != 0 && (row.Reason == ReasonStaleConversation || row.Reason == ReasonNoSavedConversation) {
			row.Code = 0
		}
	}
}

// reconcileLiveSeats decides which seats a launch of a bound session keeps and
// which it creates. It decides nothing for a launch that names another
// launcher. A declared seat that this machine cannot plan and the layout does
// not hold takes no part.
func reconcileLiveSeats(request ReconcileRequest, binding BindingRecord, planned []plannedAgent) ([]SeatDisposition, bool, string) {
	anyKeep := false
	for _, policy := range request.OnLive {
		if policy == OnLiveKeep {
			anyKeep = true
			break
		}
	}
	launcher := strings.TrimSpace(request.Launcher)
	if !anyKeep || launcher != "" && launcher != LauncherAuto && launcher != binding.Backend {
		return nil, false, ""
	}
	backend := request.Backends[binding.Backend]
	if backend == nil {
		return nil, false, ReasonLiveParticipantRefused
	}
	inspection, err := backend.Inspect(InspectRequest{Binding: binding, Root: request.Root})
	if err != nil {
		return nil, false, ReasonLiveParticipantRefused
	}
	detect := backend.Detect()
	currentHost := detect.hostIdentity()
	bindingForeign := compareHostIdentity(binding.HostIdentity, currentHost) != identityMatch
	requestForeign := request.HostIdentity != "" && compareHostIdentity(request.HostIdentity, currentHost) != identityMatch
	foreign := bindingForeign || requestForeign
	if detect.InstanceIdentity != "" && binding.InstanceIdentity != detect.InstanceIdentity {
		foreign = true
	}
	if inspection.Status == InspectAbsent && !foreign {
		if binding.Backend == LauncherGhostty {
			return nil, false, ReasonLiveParticipantRefused
		}
		// Nothing is live: the absent-binding path recreates the session. A
		// binding another host or instance owns inspects as absent here and
		// keeps the refusal.
		return nil, false, ""
	}
	participants := make([]PrepareParticipant, 0, len(request.Config.Agents))
	for _, cfg := range request.Config.Agents {
		_, bound := findBoundResource(binding, cfg.Handle)
		if bound == 0 && !slices.ContainsFunc(planned, func(agent plannedAgent) bool { return agent.plan.Handle == cfg.Handle }) {
			continue
		}
		participants = append(participants, PrepareParticipant{
			Handle: cfg.Handle, Runnable: true, OnLive: request.OnLive[cfg.Handle],
		})
	}
	seats := classifyLiveSeats(seatFactsFromBinding(participants, &binding, inspection.Status, detect.Profile.Identity(), foreign))
	kept, created := 0, 0
	reason := ""
	for _, seat := range seats {
		switch seat.Decision {
		case SeatRefused:
			if reason == "" {
				reason = seat.ReasonCode
			}
		case SeatKept:
			kept++
		case SeatCreated:
			created++
		}
	}
	if reason != "" {
		return seats, false, reason
	}
	if kept > 0 && created > 0 {
		if binding.Backend == LauncherGhostty {
			if created != 1 {
				return seats, false, PlacementUnsupportedReason
			}
			recoveryRequest := request
			recoveryRequest.Config.Agents = nil
			for _, agent := range request.Config.Agents {
				for _, resource := range binding.Resources.Resources {
					if resource.Agent == agent.Handle {
						recoveryRequest.Config.Agents = append(recoveryRequest.Config.Agents, agent)
					}
				}
			}
			if candidates := ghosttyPresentSeatCandidates(recoveryRequest, binding, nil); len(candidates) != 0 {
				return seats, false, "recover " + candidates[0].Handle + " first"
			}
		}
		if !omittedPlacementJoinSupported(backend, request.Placement) {
			return seats, false, PlacementUnsupportedReason
		}
		return seats, true, ""
	}
	return seats, false, ""
}

func seatFactsFromBinding(participants []PrepareParticipant, binding *BindingRecord, inspection InspectStatus, profile string, foreign bool) []SeatFacts {
	owned := map[string]bool{}
	if binding != nil {
		for _, resource := range binding.Resources.Resources {
			if resource.Agent != "" {
				owned[resource.Agent] = true
			}
		}
	}
	profileMatch := binding != nil && binding.Profile == profile
	facts := make([]SeatFacts, 0, len(participants))
	for _, participant := range participants {
		if !participant.Runnable {
			continue
		}
		hasResource := owned[participant.Handle]
		row := SeatFacts{
			Handle: participant.Handle, Managed: true, OnLive: participant.OnLive,
			ProfileMatch: profileMatch, Foreign: foreign,
		}
		if !hasResource {
			row.Missing = true
			row.Inspect = InspectAbsent
			facts = append(facts, row)
			continue
		}
		row.Owned = true
		row.Inspect = inspection
		row.Stale = inspection == InspectUnknown
		row.Attached = inspection == InspectPresent
		row.Live = inspection == InspectPresent
		facts = append(facts, row)
	}
	return facts
}
