package launch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const ExecutionOutcomeDeadline = 30 * time.Second

var executionOutcomePollInterval = 100 * time.Millisecond

// ExecutionSeat identifies the child generation and pane opened by one run.
// It is in-memory reporting state; the committed binding stays authoritative.
type ExecutionSeat struct {
	Handle, Nonce, Layout, Resource string
	settled                         bool
}

// ExecutionReport records the exact create/join set for post-lease reporting.
type ExecutionReport struct {
	Seats []ExecutionSeat
}

// ReportExecutionOutcomes reads the outcomes persisted by newly opened pane
// children. Reconcile has released its lease before this runs; reporting never
// changes a ticket, binding, journal, or pane.
func ReportExecutionOutcomes(ctx context.Context, root *fsq.DeliveryRoot, result *ReconcileResult, deadline time.Duration) {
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
	deadlineAt := time.Now().Add(deadline)
	for {
		allDone := true
		for i := range seats {
			seat := &seats[i]
			if executionOutcomeSettled(*result, *seat) {
				continue
			}
			done := readExecutionOutcome(root, result, seat)
			allDone = allDone && done
		}
		if allDone || !time.Now().Before(deadlineAt) {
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
	markUnconfirmedExecutions(result, seats)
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
		case ticket.State == ExecutionAcknowledged:
			seat.settled = providerExecConfirmed(ticket)
			return seat.settled
		case ticket.State == ExecutionSpawnAttempted && ticket.Mode == AdapterModeCapture && !ticket.PreSpawnAcquire:
			seat.settled = true
			return true
		case ticket.State == ExecutionPending && ticket.Reason == "spawn_failed":
			agent.Code, agent.Reason, agent.ConversationDisposition = 1, "spawn_failed", DispositionDegraded
			seat.settled = true
			agent.DebugDetail = fmt.Sprintf("pane %s reported that the provider could not execute; inspect that pane for the cause", seat.Resource)
			return true
		}
		return false
	}
	return true
}

var readProcessExecutable = ProcessExecutable

// providerExecConfirmed distinguishes a pre-exec acknowledgement from the
// provider image that replaced it. Missing, changed, or unexpected process
// identity stays unsettled and becomes execution_unconfirmed at the deadline.
func providerExecConfirmed(ticket ExecutionTicket) bool {
	defer func() {
		if os.Getenv("AMQ_DEBUG_EXEC_PROOF") != "" && ticket.ExecutionProcess != nil {
			path, pathErr := ProcessExecutable(ticket.ExecutionProcess.PID)
			args, argsErr := ProcessArgs(ticket.ExecutionProcess.PID)
			fmt.Fprintf(os.Stderr, "exec proof pid=%d path=%q pathErr=%v args=%q argsErr=%v\n", ticket.ExecutionProcess.PID, path, pathErr, args, argsErr)
		}
	}()
	holder := ticket.ExecutionProcess
	if holder == nil || ticket.LauncherExecutableIdentity == "" || ticket.ProviderExecutableIdentity == "" {
		return false
	}
	state, _ := InspectHolder(*holder)
	if state != LeaseValid {
		return false
	}
	path, err := readProcessExecutable(holder.PID)
	if err != nil {
		return false
	}
	identity, err := probeExecutableIdentityJSON(path)
	if err != nil || identity == ticket.LauncherExecutableIdentity {
		return false
	}
	if identity == ticket.ProviderExecutableIdentity {
		return true
	}
	base := strings.ToLower(filepath.Base(path))
	if base != "sh" && base != "bash" && base != "zsh" && base != "dash" && base != "node" && base != "nodejs" {
		return false
	}
	args, err := ProcessArgs(holder.PID)
	if err != nil {
		return false
	}
	for _, arg := range args[1:] {
		if !filepath.IsAbs(arg) {
			continue
		}
		argID, statErr := probeExecutableIdentityJSON(arg)
		if statErr == nil && argID == ticket.ProviderExecutableIdentity {
			return true
		}
	}
	return false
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
	for _, seat := range seats {
		for i := range result.Agents {
			agent := &result.Agents[i]
			if agent.Handle != seat.Handle || agent.Code != 0 || seat.settled {
				continue
			}
			agent.Code, agent.Reason, agent.ConversationDisposition = 6, "execution_unconfirmed", DispositionDegraded
			agent.DebugDetail = fmt.Sprintf("pane %s has not confirmed provider execution; inspect that pane", seat.Resource)
		}
	}
	result.AggregateCode = aggregateReconcileCode(result.Agents)
	if result.AggregateCode != 0 {
		result.Reason = firstReconcileReason(result.Agents, result.AggregateCode)
	}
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
