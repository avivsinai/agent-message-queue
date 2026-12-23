package board

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
)

// ToolApprovalQueueRoot binds one authorized queue source to its published
// roster seats and harness conversations. Path and Scope are verified by the
// caller's opened root and actiongate.NewStore, not by tool input.
type ToolApprovalQueueRoot struct {
	Path            string
	Session         string
	Scope           actiongate.RootScope
	seats           map[string]bool
	identities      map[[3]string]bool
	readyIdentities map[[3]string]bool
}

// ToolApprovalQueueRoots derives queue sources only from published session
// relations. A worktree, repository, native home, or request field cannot
// establish membership.
func ToolApprovalQueueRoots(m *Model) ([]ToolApprovalQueueRoot, error) {
	if m == nil || m.queueMembership == nil {
		return nil, fmt.Errorf("queue membership is unavailable")
	}
	boardScope, err := actiongate.QueueRootScope(m.BaseRoot, "")
	if err != nil {
		return nil, err
	}
	sourceScope, err := actiongate.QueueRootScope(m.queueMembership.BaseRoot, "")
	if err != nil || sourceScope.BaseRoot != boardScope.BaseRoot {
		return nil, fmt.Errorf("approval source differs from the board's authorized root")
	}
	return toolApprovalQueueRoots(m.queueMembership, m.Roster)
}

func toolApprovalQueueRoots(amq *AMQContext, roster []RosterSession) ([]ToolApprovalQueueRoot, error) {
	known := make(map[string]bool)
	for _, session := range amq.Sessions {
		if known[session.Name] {
			return nil, fmt.Errorf("duplicate queue scope in board roster")
		}
		known[session.Name] = true
	}
	knownSeats := make(map[[2]string]bool)
	for _, group := range roster {
		for _, agent := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			if !agent.Human && agent.ValidHandle && agent.Handle != "" {
				knownSeats[[2]string{group.Session, agent.Handle}] = true
			}
		}
	}
	identities := make(map[[4]string]bool, len(amq.Conversations))
	ready := make(map[[4]string]bool, len(amq.Conversations))
	for _, c := range amq.Conversations {
		if (c.State != "ready" && c.State != "revoked") || c.ID == "" || c.Provider == "" {
			continue
		}
		if knownSeats[[2]string{c.Session, c.Handle}] {
			identity := [4]string{c.Session, c.Handle, c.Provider, c.ID}
			identities[identity] = true
			if c.State == "ready" {
				ready[identity] = true
			}
		}
	}
	out := make([]ToolApprovalQueueRoot, 0, len(amq.Sessions))
	for _, session := range amq.Sessions {
		if session.Path == "" || amq.BaseRoot == "" {
			return nil, fmt.Errorf("invalid queue scope in board roster")
		}
		scope, err := actiongate.QueueRootScope(amq.BaseRoot, session.Name)
		if err != nil {
			return nil, err
		}
		seats := make(map[string]bool)
		bindings := make(map[[3]string]bool)
		readyBindings := make(map[[3]string]bool)
		for _, group := range roster {
			if group.Session != session.Name {
				continue
			}
			for _, agent := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
				if !agent.Human && agent.ValidHandle && agent.Handle != "" {
					seats[agent.Handle] = true
				}
			}
		}
		for identity := range identities {
			if identity[0] == session.Name {
				key := [3]string{identity[1], identity[2], identity[3]}
				bindings[key] = true
				if ready[identity] {
					readyBindings[key] = true
				}
			}
		}
		out = append(out, ToolApprovalQueueRoot{Path: session.Path, Session: session.Name, Scope: scope, seats: seats, identities: bindings, readyIdentities: readyBindings})
	}
	return out, nil
}

func allowedQueueToolApproval(record actiongate.Request, source ToolApprovalQueueRoot) bool {
	identity := [3]string{record.Actor, record.Harness, record.HarnessSession}
	return record.Actor != "" && record.Actor != actiongate.NativeActor &&
		record.Harness != "" && record.HarnessSession != "" &&
		record.BaseRoot == source.Scope.BaseRoot && record.QueueSession == source.Scope.QueueSession &&
		source.seats[record.Actor] && source.identities[identity] &&
		(record.Status != actiongate.Pending || source.readyIdentities[identity])
}

// AdmittedQueueToolApprovals hides records with no exact roster/conversation
// membership. The count deliberately contains no foreign labels or bindings.
func AdmittedQueueToolApprovals(records []actiongate.Request, source ToolApprovalQueueRoot) (visible []actiongate.Request, outside int) {
	for _, record := range records {
		if !allowedQueueToolApproval(record, source) {
			outside++
			continue
		}
		visible = append(visible, record)
	}
	return visible, outside
}
