package launch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const ExecutionOutcomeDeadline = 30 * time.Second

// secondLookDelay is how long after its first sight launch looks once more at a
// started program.
const secondLookDelay = time.Second

var executionOutcomePollInterval = 100 * time.Millisecond

// ExecutionSeat identifies the child generation and pane opened by one run.
// It is in-memory reporting state; the committed binding stays authoritative.
type ExecutionSeat struct {
	Handle, Nonce, Layout, Resource string
	settled, reread                 bool
	// saved is set when the program was to resume a saved conversation, and
	// notExecuted when its ticket says that the provider never ran.
	saved, notExecuted bool
	// ended says how the program in the pane ended, once the backend proves it.
	ended programEnd
	// program is the process that was seen to run the provider. A set
	// secondLookAt means that launch must look at it once more.
	program      HolderIdentity
	secondLookAt time.Time
	endedEarly   bool
}

// programEnd is the proof of a backend that the program in a pane ended.
type programEnd struct {
	cause string
	// paneOpen is set when the terminal still shows the dead pane.
	paneOpen bool
}

// ExecutionReport records the exact create/join set for post-lease reporting.
type ExecutionReport struct {
	Seats []ExecutionSeat
	// endedPrograms is nil when the backend cannot observe an ended program.
	endedPrograms func(ctx context.Context, resources []string) map[string]programEnd
	restartEnded  func(ended []ExecutionSeat) SeatRestart
}

// SeatRestart names the command that starts ended seats again. Advice says what
// to do before it, and the command completes its sentence.
type SeatRestart struct{ Advice, Command string }

// observeWith makes the report ask observer about the seats of binding.
func (r *ExecutionReport) observeWith(observer BackendExitObserver, request ReconcileRequest, binding BindingRecord) {
	r.endedPrograms = func(ctx context.Context, resources []string) map[string]programEnd {
		return observer.endedPrograms(ctx, binding, resources)
	}
	r.restartEnded = func(ended []ExecutionSeat) SeatRestart { return restartEndedSeats(request, binding, ended) }
}

// restart is nil when the backend proved no end.
func (r *ExecutionReport) restart() *SeatRestart {
	ended := slices.DeleteFunc(slices.Clone(r.Seats), func(seat ExecutionSeat) bool { return seat.ended.cause == "" })
	if len(ended) == 0 || r.restartEnded == nil {
		return nil
	}
	restart := r.restartEnded(ended)
	return &restart
}

// ReportExecutionOutcomes reads the outcomes persisted by newly opened pane
// children. Reconcile has released its lease before this runs; reporting never
// changes a ticket, binding, journal, or pane. Recovered tmux panes already
// wait for acknowledgement in their recovery path and omit ExecutionReport.
//
// When the backend can observe an ended program, each started program gets a
// second look secondLookDelay after its first sight. The delays of the seats
// overlap, so they add at most one secondLookDelay to a launch.
func ReportExecutionOutcomes(ctx context.Context, root *fsq.DeliveryRoot, result *ReconcileResult, deadline time.Duration) {
	awaitExecutionOutcomes(ctx, root, result, deadline, true)
}

// ReportExecutionStarts is ReportExecutionOutcomes without the second look. It
// is for a caller that reports many sessions one after the other, where the
// delays would add up.
func ReportExecutionStarts(ctx context.Context, root *fsq.DeliveryRoot, result *ReconcileResult, deadline time.Duration) {
	awaitExecutionOutcomes(ctx, root, result, deadline, false)
}

func awaitExecutionOutcomes(ctx context.Context, root *fsq.DeliveryRoot, result *ReconcileResult, deadline time.Duration, secondLook bool) {
	if result == nil || result.Outcome != OutcomeCreated || result.ExecutionReport == nil || root == nil {
		return
	}
	seats := result.ExecutionReport.Seats
	if len(seats) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	secondLook = secondLook && result.ExecutionReport.endedPrograms != nil
	deadlineAt := time.Now().Add(deadline)
	for {
		lookAgain(seats, time.Now())
		allDone := true
		for i := range seats {
			seat := &seats[i]
			if executionOutcomeSettled(*result, *seat) {
				continue
			}
			done := readExecutionOutcome(root, result, seat)
			if done && !seat.settled && !seat.reread {
				seat.reread = true
				done = readExecutionOutcome(root, result, seat)
			}
			if secondLook && seat.settled && (seat.program.PID != 0 || seat.notExecuted) {
				seat.secondLookAt = time.Now().Add(secondLookDelay)
			}
			allDone = allDone && (done || seat.ended.cause != "")
		}
		if !time.Now().Before(deadlineAt) {
			break
		}
		// A child can write its ticket and then end. While a ticket can still
		// confirm its seat, the answer counts only after the next ticket read. A
		// ticket that cannot confirm any more leaves only the cause to ask for.
		observeEndedPrograms(ctx, result.ExecutionReport, *result, deadlineAt)
		if allDone {
			break
		}
		timer := time.NewTimer(executionOutcomePollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			deadlineAt = time.Time{}
		case <-timer.C:
		}
	}
	finishSecondLooks(ctx, result, seats)
	markUnconfirmedExecutions(result, seats)
	result.Restart = result.ExecutionReport.restart()
}

// lookAgain takes the second look at each program whose time has come. Only
// proof that the process ended withdraws its start: a process that cannot be
// inspected any more stays started. AMQ itself ends after a provider that it
// could not execute.
func lookAgain(seats []ExecutionSeat, now time.Time) {
	for i := range seats {
		seat := &seats[i]
		if seat.secondLookAt.IsZero() || now.Before(seat.secondLookAt) {
			continue
		}
		seat.secondLookAt = time.Time{}
		if seat.notExecuted {
			seat.endedEarly = true
			continue
		}
		if state, _ := InspectHolder(seat.program); state == LeaseStale {
			seat.settled, seat.endedEarly = false, true
		}
	}
}

// finishSecondLooks waits for each open second look at its own time, which can
// come after the deadline of the launch. A canceled launch looks at once.
func finishSecondLooks(ctx context.Context, result *ReconcileResult, seats []ExecutionSeat) {
	for {
		var next time.Time
		for _, seat := range seats {
			if !seat.secondLookAt.IsZero() && (next.IsZero() || seat.secondLookAt.Before(next)) {
				next = seat.secondLookAt
			}
		}
		if next.IsZero() {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(next)):
		}
		lookAgain(seats, next)
	}
	if slices.ContainsFunc(seats, func(seat ExecutionSeat) bool { return seat.endedEarly && seat.ended.cause == "" }) {
		observeEndedPrograms(ctx, result.ExecutionReport, *result, time.Now().Add(backendCommandTimeout))
	}
}

// observeEndedPrograms asks once per poll, for all open seats together. An
// ended program stops the wait for its seat; it does not prove what ran.
func observeEndedPrograms(ctx context.Context, report *ExecutionReport, result ReconcileResult, deadlineAt time.Time) {
	if report.endedPrograms == nil || !time.Now().Before(deadlineAt) {
		return
	}
	var open []string
	for _, seat := range report.Seats {
		if seat.ended.cause == "" && (seat.endedEarly || !executionOutcomeSettled(result, seat)) {
			open = append(open, seat.Resource)
		}
	}
	if len(open) == 0 {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadlineAt)
	defer cancel()
	ended := report.endedPrograms(ctx, open)
	for i := range report.Seats {
		if end := ended[report.Seats[i].Resource]; end.cause != "" {
			report.Seats[i].ended = end
		}
	}
}

func executionOutcomeSettled(result ReconcileResult, seat ExecutionSeat) bool {
	if seat.settled {
		return true
	}
	for _, agent := range result.Agents {
		if agent.Handle == seat.Handle {
			return agent.Code != 0
		}
	}
	return true
}

func readExecutionOutcome(root *fsq.DeliveryRoot, result *ReconcileResult, seat *ExecutionSeat) bool {
	ticket, err := LoadExecutionTicket(root, seat.Handle)
	if err != nil {
		// Only a valid ticket can settle the row. Missing or unreadable state
		// becomes execution_unconfirmed at the whole-set deadline.
		return false
	}
	if ticket.LaunchNonce != seat.Nonce || !executionTicketMatchesBinding(ticket, result.Backend, *seat) {
		return false
	}
	for i := range result.Agents {
		agent := &result.Agents[i]
		if agent.Handle != seat.Handle {
			continue
		}
		switch {
		case ticket.State == ExecutionSpawnAttempted && ticket.Reason == "spawn_failed":
			agent.Code, agent.Reason, agent.ConversationDisposition = 6, "execution_unconfirmed", DispositionDegraded
			seat.settled, seat.notExecuted = true, true
			agent.DebugDetail = fmt.Sprintf("pane %s reported that the provider could not execute; inspect that pane for the cause", seat.Resource)
			return true
		case ticket.State == ExecutionAcknowledged:
			seat.settled = providerExecConfirmed(ticket)
			if seat.settled {
				seat.program = *ticket.ExecutionProcess
				return true
			}
			// A terminal process mismatch or an old ticket cannot become proof by
			// waiting. Reread the ticket once before settling indeterminate.
			return executionProofCannotSettle(ticket)
		case ticket.State == ExecutionSpawnAttempted && ticket.Mode == AdapterModeMint:
			seat.settled = providerExecConfirmed(ticket)
			if seat.settled {
				seat.program = *ticket.ExecutionProcess
				return true
			}
			return executionProofCannotSettle(ticket)
		case ticket.State == ExecutionSpawnAttempted && ticket.Mode == AdapterModeCapture && !ticket.PreSpawnAcquire:
			seat.settled = captureProviderExecConfirmed(ticket)
			if seat.settled {
				seat.program = *ticket.ProviderProcess
				return true
			}
			return captureExecutionProofCannotSettle(ticket)
		case ticket.State == ExecutionPending && ticket.Reason == "spawn_failed":
			agent.Code, agent.Reason, agent.ConversationDisposition = 1, "spawn_failed", DispositionDegraded
			seat.settled, seat.notExecuted = true, true
			agent.DebugDetail = fmt.Sprintf("pane %s reported that the provider could not execute; inspect that pane for the cause", seat.Resource)
			return true
		}
		return false
	}
	return true
}

var readProcessExecutable = ProcessExecutable

func captureExecutionProofCannotSettle(ticket ExecutionTicket) bool {
	return ticket.ProviderProcess == nil || holderCannotSettle(*ticket.ProviderProcess)
}

func holderCannotSettle(holder HolderIdentity) bool {
	state, _ := InspectHolder(holder)
	return state != LeaseValid
}

func captureProviderExecConfirmed(ticket ExecutionTicket) bool {
	if ticket.ProviderProcess == nil {
		return false
	}
	return processLeftAMQImage(*ticket.ProviderProcess, ticket.AMQExecutable, ticket.AMQExecutableIdentity, "")
}

func executionProofCannotSettle(ticket ExecutionTicket) bool {
	if ticket.State != ExecutionAcknowledged {
		return false
	}
	if executionProofIncomplete(ticket) {
		return true
	}
	return holderCannotSettle(*ticket.ExecutionProcess)
}

func executionProofIncomplete(ticket ExecutionTicket) bool {
	return ticket.ExecutionProcess == nil || ticket.LauncherExecutableIdentity == "" ||
		ticket.ProviderExecutableIdentity == "" ||
		(ticket.Wrapper != nil && ticket.WrapperExecutableIdentity == "")
}

// The wrapper can exec only its validated target. Any other image in the
// same PID/start token therefore proves AMQ execed the pinned target; later
// target execs are the target's own behavior.
func providerExecConfirmed(ticket ExecutionTicket) bool {
	if executionProofIncomplete(ticket) {
		return false
	}
	return processLeftAMQImage(*ticket.ExecutionProcess, ticket.AMQExecutable, ticket.AMQExecutableIdentity, ticket.LauncherExecutableIdentity)
}

func processLeftAMQImage(holder HolderIdentity, amqPath, amqIdentity, launcherIdentity string) bool {
	state, _ := InspectHolder(holder)
	if state != LeaseValid {
		return false
	}
	path, err := readProcessExecutable(holder.PID)
	if err != nil {
		return false
	}
	identity, err := probeExecutableIdentityJSON(path)
	if err != nil || identity == launcherIdentity {
		return false
	}
	canonPath, canonID, err := canonicalFile(path)
	if err != nil {
		return false
	}
	return (amqPath == "" || canonPath != amqPath) &&
		(amqIdentity == "" || canonID != amqIdentity)
}

func executionTicketMatchesBinding(ticket ExecutionTicket, backend string, seat ExecutionSeat) bool {
	// Ordinary capture tickets omit Backend. A provider mint ticket carries
	// the current backend; the fake process-style Apply fixture may omit it.
	if ticket.Backend != "" {
		if backend != ticket.Backend {
			return false
		}
	}
	switch backend {
	case LauncherTMux:
		if _, ok := parseTmuxPaneResource(seat.Resource); !ok {
			return false
		}
		// Ordinary capture tickets predate pane anchors. Their unique handle and
		// launch nonce still match this binding; a joined/replaced ticket also
		// records the layout and, when applicable, the replacement resource.
		if ticket.SeatLayoutNonce != "" {
			return ticket.SeatLayoutNonce == seat.Layout &&
				(ticket.SeatResource == "" || ticket.SeatResource == seat.Resource)
		}
		if ticket.TmuxPane == nil {
			// A fresh mint ticket can precede pane discovery. Its unique nonce
			// and binding backend are the available execution anchors.
			return true
		}
		return ticket.TmuxPane.LayoutNonce == seat.Layout &&
			ticket.TmuxPane.Pane == strings.TrimPrefix(seat.Resource, "tmux:v1:pane:")
	case LauncherRex:
		return ticket.RexSeat == nil || ticket.RexSeat.Layout == seat.Layout
	case LauncherCMux:
		return ticket.CmuxSeat == nil || ticket.CmuxSeat.Layout == seat.Layout
	case LauncherGhostty:
		return ticket.GhosttySeat == nil || ticket.GhosttySeat.Layout == seat.Layout
	default:
		return ticket.TmuxPane == nil && ticket.SeatLayoutNonce == "" && ticket.SeatResource == ""
	}
}

func markUnconfirmedExecutions(result *ReconcileResult, seats []ExecutionSeat) {
	ended := false
	for _, seat := range seats {
		for i := range result.Agents {
			agent := &result.Agents[i]
			if agent.Handle != seat.Handle || agent.Code != 0 || seat.settled {
				continue
			}
			agent.Code, agent.Reason, agent.ConversationDisposition = 6, "execution_unconfirmed", DispositionDegraded
			agent.DebugDetail = fmt.Sprintf("pane %s has not confirmed provider execution; inspect that pane", seat.Resource)
			if seat.endedEarly {
				agent.DebugDetail = fmt.Sprintf("the program in pane %s ended right after its start; inspect that pane", strings.TrimPrefix(seat.Resource, "tmux:v1:pane:"))
				ended = true
			}
			if seat.ended.cause != "" {
				agent.DebugDetail = seat.ended.cause
				ended = true
			}
		}
	}
	result.AggregateCode = aggregateReconcileCode(result.Agents)
	if result.AggregateCode != 0 {
		result.Reason = firstReconcileReason(result.Agents, result.AggregateCode)
	}
	if ended && result.Reason == "execution_unconfirmed" {
		// Name each unconfirmed seat: another program can still be running.
		var causes []string
		for _, agent := range result.Agents {
			if agent.Reason == "execution_unconfirmed" && agent.DebugDetail != "" {
				causes = append(causes, "seat "+agent.Handle+": "+agent.DebugDetail)
			}
		}
		result.Detail = strings.Join(causes, "; ")
	}
}

// endedBoundSeats returns the planned seats of a present layout with the proof
// that their program ended, or nothing when no program ended.
func endedBoundSeats(request ReconcileRequest, backend Backend, planned []plannedAgent, binding BindingRecord, result *ReconcileResult) []ExecutionSeat {
	observer, ok := backend.(BackendExitObserver)
	if !ok {
		return nil
	}
	var seats []ExecutionSeat
	var resources []string
	for _, agent := range planned {
		row := result.Agents[agent.index]
		if resource, count := findBoundResource(binding, row.Handle); count == 1 {
			seats = append(seats, ExecutionSeat{Handle: row.Handle, Resource: resource.OpaqueID, saved: row.ConversationDisposition == DispositionResumed})
			resources = append(resources, resource.OpaqueID)
		}
	}
	ends := observer.endedPrograms(request.Context, binding, resources)
	for i := range seats {
		seats[i].ended = ends[seats[i].Resource]
	}
	return slices.DeleteFunc(seats, func(seat ExecutionSeat) bool { return seat.ended.cause == "" })
}

// refuseEndedSeats refuses to attach to a layout that still shows the pane of
// an ended program. It reports the cause and changes no pane.
func refuseEndedSeats(request ReconcileRequest, ended []ExecutionSeat, binding BindingRecord, result *ReconcileResult) {
	markUnconfirmedExecutions(result, ended)
	for i, seat := range result.Seats {
		if slices.ContainsFunc(ended, func(dead ExecutionSeat) bool { return dead.Handle == seat.Handle }) {
			result.Seats[i] = SeatDisposition{Handle: seat.Handle, Decision: SeatRefused, ReasonCode: "execution_unconfirmed"}
		}
	}
	result.Backend, result.Outcome, result.AggregateCode = binding.Backend, OutcomeActionRequired, 6
	restart := restartEndedSeats(request, binding, ended)
	result.Restart, result.Remedy = &restart, restart.Advice+" run "+restart.Command
}

func stampExecutionOutcomeObservations(observations []PrepareObservation, reconciled ReconcileResult) {
	byHandle := make(map[string]AgentReconcileResult, len(reconciled.Agents))
	for _, agent := range reconciled.Agents {
		if agent.Code != 0 {
			byHandle[agent.Handle] = agent
		}
	}
	for i := range observations {
		agent, found := byHandle[observations[i].Handle]
		if !found {
			continue
		}
		observations[i].ReasonCode = agent.Reason
		if seat, ok := executionSeatForHandle(reconciled, agent.Handle); ok {
			observations[i].Resource = seat.Resource
		}
	}
}

func executionSeatForHandle(result ReconcileResult, handle string) (ExecutionSeat, bool) {
	if result.ExecutionReport == nil {
		return ExecutionSeat{}, false
	}
	for _, seat := range result.ExecutionReport.Seats {
		if seat.Handle == handle {
			return seat, true
		}
	}
	return ExecutionSeat{}, false
}
