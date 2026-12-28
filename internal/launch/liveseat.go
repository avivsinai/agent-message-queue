package launch

import (
	"fmt"
	"reflect"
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
	callerContextDiffersReason   = "caller_context_differs"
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
	Handle     string `json:"handle"`
	Decision   string `json:"decision"`
	ReasonCode string `json:"reason_code,omitempty"`
	StartMode  string `json:"start_mode,omitempty"`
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

// joinPlacementSupported reports whether new seats can join the bound layout
// as requested: anywhere in a tmux session or Ghostty window, and in the bound
// tab of Rex while the request does not ask for another target or layout.
func joinPlacementSupported(binding BindingRecord, placement *Placement) bool {
	if placement == nil {
		return binding.Backend == LauncherTMux || binding.Backend == LauncherRex || binding.Backend == LauncherGhostty
	}
	if binding.Backend != LauncherRex {
		return false
	}
	preview, err := ResolvePlacement(LauncherRex, placement)
	bound := binding.Placement.Effective
	return err == nil && preview.Effective.Target == bound.Target && preview.Effective.Layout == bound.Layout
}

// keptHandles names the declared seats that the request keeps when they are live.
func (r ReconcileRequest) keptHandles() []string {
	var handles []string
	for _, agent := range r.Config.Agents {
		if r.OnLive[agent.Handle] == OnLiveKeep {
			handles = append(handles, agent.Handle)
		}
	}
	return handles
}

// liveJoinRemedy names the command that opens the declared seats which a
// running layout lacks. It is empty when none is missing or the request already
// keeps live seats.
func liveJoinRemedy(request ReconcileRequest, binding BindingRecord) string {
	if !request.TrustDeclaration || len(request.keptHandles()) > 0 {
		return ""
	}
	var missing []string
	for _, agent := range request.Config.Agents {
		if _, bound := findBoundResource(binding, agent.Handle); bound == 0 {
			missing = append(missing, agent.Handle)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	if !joinPlacementSupported(binding, request.Placement) || binding.Backend == LauncherGhostty && len(missing) != 1 {
		return fmt.Sprintf("the running layout has no seat for %s and cannot open it next to its live seats; end the other agents of the session, then run amq launch close --session %s && amq launch --session %s --launcher %s",
			strings.Join(missing, ", "), request.Session, request.Session, binding.Backend)
	}
	return fmt.Sprintf("the running layout has no seat for %s; to keep its live seats and open the missing ones, run amq launch --session %s --on-live %s",
		strings.Join(missing, ", "), request.Session, OnLiveKeep)
}

// layoutLacksPlannedSeat reports whether a seat that this launch would start has
// no terminal in the bound layout. That seat does not run, so a launch that only
// attaches must not report success. A binding that names no agent does not tell.
func layoutLacksPlannedSeat(result *ReconcileResult, planned []plannedAgent, binding BindingRecord) bool {
	if boundAgentCount(binding.Resources.Resources) == 0 {
		return false
	}
	return slices.ContainsFunc(planned, func(agent plannedAgent) bool {
		_, bound := findBoundResource(binding, agent.plan.Handle)
		return bound == 0 && result.Agents[agent.index].Code == 0
	})
}

// joinRefusalRemedy says what to do when live seats cannot be joined.
func joinRefusalRemedy(reason, session, backend string, placement *Placement, refused int) string {
	if reason == PlacementUnsupportedReason && placement != nil && (backend == LauncherTMux || backend == LauncherGhostty && refused == 1) {
		name := "tmux"
		if backend == LauncherGhostty {
			name = "Ghostty"
		}
		if placement.ConsultantCount() > 0 {
			return "a " + name + " live join cannot add a seat to a layout with consultants; close with amq launch close --session " + shellQuote(session) + " and launch again"
		}
		return "a " + name + " live join cannot add a seat with an explicit or declared placement; remove --placement if you passed it, or layout.target and a main layout.type if .amq/launch.json declares them, or close with amq launch close --session " + shellQuote(session) + " and launch again"
	}
	if backend == LauncherGhostty && reason == PlacementUnsupportedReason {
		return "Ghostty adds one seat per launch; declare one new seat and run amq launch again"
	}
	if reason != callerContextDiffersReason {
		return ""
	}
	return fmt.Sprintf("the running layout was launched with another caller context; add the seat with the tool that launched it, or close the layout with amq launch close --session %s and launch again", session)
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
	return decideLiveSeats(participants, binding, inspection.Status, detect.Profile.Identity(), foreign, request.Placement, request.CallerContext)
}

// decideLiveSeats applies the live seat rules to a bound layout. Prepare shows
// this decision and Reconcile acts on it. It reports whether the launch joins
// the layout, or else the first refusal.
func decideLiveSeats(participants []PrepareParticipant, binding BindingRecord, inspection InspectStatus, profile string, foreign bool, placement *Placement, callerContext map[string]string) ([]SeatDisposition, bool, string) {
	seats := classifyLiveSeats(seatFactsFromBinding(participants, &binding, inspection, profile, foreign))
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
	if kept == 0 || created == 0 {
		return seats, false, ""
	}
	switch {
	case binding.Backend == LauncherGhostty && created != 1:
		reason = PlacementUnsupportedReason
	case !joinPlacementSupported(binding, placement):
		reason = PlacementUnsupportedReason
	case binding.Backend == LauncherRex && !reflect.DeepEqual(callerContext, binding.CallerContext):
		// The kept seats' tickets carry the context of their launch, and Rex
		// seat recovery requires the binding to match it.
		reason = callerContextDiffersReason
	default:
		return seats, true, ""
	}
	for i := range seats {
		if seats[i].Decision == SeatCreated {
			seats[i] = SeatDisposition{Handle: seats[i].Handle, Decision: SeatRefused, ReasonCode: reason}
		}
	}
	return seats, false, reason
}

// previewLiveSeats returns what a launch that keeps live seats does with each
// seat of an observed layout. Like Reconcile, it leaves out a seat that the
// layout lacks and this machine cannot plan.
func previewLiveSeats(request PrepareRequest, prepared []PreparedParticipant, plan Plan, binding BindingRecord, observed prepareBindingObservation, profile string) []SeatDisposition {
	if len(onLiveKeepHandles(request.Participants)) == 0 ||
		observed.Inspection == "backend_unavailable" || observed.Inspection == string(InspectAbsent) {
		return nil
	}
	participants := slices.DeleteFunc(slices.Clone(request.Participants), func(participant PrepareParticipant) bool {
		_, bound := findBoundResource(binding, participant.Handle)
		return bound == 0 && !slices.ContainsFunc(plan.Agents, func(agent AgentPlan) bool { return agent.Handle == participant.Handle })
	})
	seats, _, _ := decideLiveSeats(participants, binding, InspectStatus(observed.Inspection), profile, observed.Inspection == "foreign", request.Placement, request.CallerContext)
	for i := range seats {
		if seats[i].Decision == SeatCreated && slices.ContainsFunc(prepared, func(participant PreparedParticipant) bool {
			return participant.Handle == seats[i].Handle && participant.PlannedOutcome == "resume"
		}) {
			seats[i].StartMode = StartModeResumed
		}
	}
	return seats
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
