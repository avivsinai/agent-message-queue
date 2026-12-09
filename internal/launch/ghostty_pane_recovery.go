package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// candidate discovery uses only the existing holder identity. Ticket, holder or
// terminal identity problems retain the ordinary reconciliation behavior.
// ghosttyPaneBusyError is raised before the intent only when no keys may be sent.
type ghosttyPaneBusyError struct {
	handle, terminal string
	foreground       int
	reason           error
}

func (e *ghosttyPaneBusyError) Error() string {
	return fmt.Sprintf("seat %s, terminal %s, foreground process %d: pane is not idle: %v",
		e.handle, e.terminal, e.foreground, e.reason)
}

func (e *ghosttyPaneBusyError) remedy() string {
	return "end the program in the pane of seat " + e.handle + ", or close that pane, then run `amq launch` again; a closed pane returns as a new pane of the same window with the conversation"
}

type terminalProcess struct {
	pid, ppid, pgid int
}

// ghosttyPaneForeground proves that one foreground process owns the tty and
// every other process on it belongs to that process's ancestry. Process names
// do not decide whether an idle process may receive a command line.
func ghosttyPaneForeground(raw string) (int, error) {
	processes := map[int]terminalProcess{}
	foreground := 0
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' }) {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			return foreground, errors.New("invalid terminal process row")
		}
		var ids [4]int
		for i, field := range fields {
			id, err := strconv.Atoi(field)
			if err != nil || id <= 0 && i != 1 {
				return foreground, errors.New("invalid terminal process id")
			}
			ids[i] = id
		}
		if _, duplicate := processes[ids[0]]; duplicate {
			return ids[0], errors.New("duplicate terminal process id")
		}
		processes[ids[0]] = terminalProcess{ids[0], ids[1], ids[2]}
		if ids[3] <= 0 {
			return ids[0], errors.New("foreground process group is unavailable")
		}
		if ids[2] == ids[3] {
			if foreground != 0 {
				return foreground, errors.New("multiple foreground processes")
			}
			foreground = ids[0]
		}
	}
	if foreground == 0 {
		return 0, errors.New("foreground process is absent")
	}
	seen := map[int]bool{}
	for pid := foreground; pid > 0; {
		if seen[pid] {
			return foreground, errors.New("terminal ancestry is cyclic")
		}
		p, present := processes[pid]
		if !present {
			break
		}
		seen[pid] = true
		pid = p.ppid
	}
	if len(seen) != len(processes) {
		return foreground, errors.New("another job or shell is active")
	}
	return foreground, nil
}

func (b *GhosttyBackend) verifyPaneIdle(ctx context.Context, handle, terminal string) error {
	tty, err := b.run(ctx, "terminal-tty", terminal)
	if err != nil || !strings.HasPrefix(tty, "/dev/") {
		return &ghosttyPaneBusyError{handle: handle, terminal: terminal, reason: errors.New("terminal tty unreadable")}
	}
	raw, err := b.run(ctx, "terminal-processes", strings.TrimPrefix(tty, "/dev/"))
	foreground := 0
	if err == nil {
		foreground, err = ghosttyPaneForeground(raw)
	}
	if err != nil {
		return &ghosttyPaneBusyError{handle: handle, terminal: terminal, foreground: foreground, reason: err}
	}
	return nil
}

func (r ReconcileRequest) ghosttyPaneIdle(handle, terminal string) error {
	backend, ok := r.Backends[LauncherGhostty].(*GhosttyBackend)
	if !ok {
		return &ghosttyPaneBusyError{handle: handle, terminal: terminal, reason: errors.New("ghostty backend unavailable")}
	}
	return backend.verifyPaneIdle(r.Context, handle, terminal)
}

func ghosttyRecoveryCandidates(config []ProjectAgentConfig, missing, present []GhosttySeatEvidence) []GhosttySeatEvidence {
	allowed := map[string]bool{}
	for _, cfg := range config {
		allowed[cfg.Handle] = true
	}
	var result []GhosttySeatEvidence
	for _, group := range [][]GhosttySeatEvidence{missing, present} {
		for _, seat := range group {
			if allowed[seat.Handle] && !slices.ContainsFunc(result, func(x GhosttySeatEvidence) bool { return x.Handle == seat.Handle }) {
				result = append(result, seat)
			}
		}
	}
	return result
}

func ghosttyPresentSeatCandidates(r ReconcileRequest, binding BindingRecord, missing []GhosttySeatEvidence) []GhosttySeatEvidence {
	targets := slices.Clone(missing)
	backend, ok := r.Backends[LauncherGhostty].(*GhosttyBackend)
	if !ok || !r.Config.RecoverExitedSeats || r.Rebind || r.HeldLease != nil || binding.Backend != LauncherGhostty || !ghosttyRosterMatches(r.Config.Agents, binding, nil) {
		return targets
	}
	window, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		return targets
	}
	terminals, err := backend.windowTerminals(r.Context, window)
	if err != nil {
		return targets
	}
	for _, cfg := range r.Config.Agents {
		if slices.ContainsFunc(targets, func(s GhosttySeatEvidence) bool { return s.Handle == cfg.Handle }) {
			continue
		}
		_, terminal, indexErr := ghosttySeatIndex(binding, cfg.Handle)
		if indexErr != nil || !slices.Contains(terminals, terminal) {
			continue
		}
		ticket, err := LoadExecutionTicket(r.Root, cfg.Handle)
		if err != nil || ticket.GhosttySeat == nil || ticket.GhosttySeat.Holder == nil {
			continue
		}
		if state, _ := InspectHolder(*ticket.GhosttySeat.Holder); state == LeaseStale {
			targets = append(targets, GhosttySeatEvidence{Handle: cfg.Handle})
		}
	}
	return targets
}
