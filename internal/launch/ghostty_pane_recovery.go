package launch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	comm            string
}

// ghosttyLoginShell reports whether a ps comm value (argv[0]) carries the
// single leading "-" convention of a login shell (e.g. "-/bin/zsh" under
// /usr/bin/login or "-zsh" direct). Programs started via exec (such as
// "/bin/zsh -f job.zsh" or "/bin/sleep") have no leading "-" and refuse.
func ghosttyLoginShell(comm string) bool {
	rest, ok := strings.CutPrefix(comm, "-")
	return ok && rest != "" && !strings.HasPrefix(rest, "-") && !strings.HasSuffix(rest, "/")
}

// ghosttyPaneForeground proves that the pane's top-level login shell is the
// sole foreground process on the tty and owns no active jobs or child shells.
// Detached non-foreground subtrees whose ancestry exits the tty without
// reaching the login shell (such as prompt helpers reparented to pid 1) are
// tolerated without a daemon-name allowlist.
func ghosttyPaneForeground(raw string) (int, error) {
	processes := map[int]terminalProcess{}
	foreground := 0
	tpgid := 0
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' }) {
		rest := strings.TrimSpace(line)
		if rest == "" {
			continue
		}
		var ids [4]int
		for i := range ids {
			sp := strings.IndexAny(rest, " \t")
			if sp < 0 {
				return foreground, errors.New("invalid terminal process row")
			}
			id, err := strconv.Atoi(rest[:sp])
			if err != nil || id <= 0 && i != 1 {
				return foreground, errors.New("invalid terminal process id")
			}
			ids[i] = id
			rest = strings.TrimLeft(rest[sp:], " \t")
		}
		comm := strings.TrimSpace(rest)
		if comm == "" {
			return foreground, errors.New("invalid terminal process row")
		}
		if _, duplicate := processes[ids[0]]; duplicate {
			return ids[0], errors.New("duplicate terminal process id")
		}
		processes[ids[0]] = terminalProcess{ids[0], ids[1], ids[2], comm}
		if ids[3] <= 0 {
			return ids[0], errors.New("foreground process group is unavailable")
		}
		if tpgid == 0 {
			tpgid = ids[3]
		} else if ids[3] != tpgid {
			return foreground, errors.New("foreground process group changed")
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
	ancestry := map[int]bool{}
	root := 0
	for pid := foreground; pid > 0; {
		if ancestry[pid] {
			return foreground, errors.New("terminal ancestry is cyclic")
		}
		p, present := processes[pid]
		if !present {
			break
		}
		ancestry[pid] = true
		root = pid
		pid = p.ppid
	}
	switch len(ancestry) {
	case 1:
	case 2:
		if filepath.Base(processes[root].comm) != "login" {
			return foreground, errors.New("foreground job is active")
		}
	default:
		return foreground, errors.New("foreground job is active")
	}
	if !ghosttyLoginShell(processes[foreground].comm) {
		return foreground, errors.New("foreground process is not a login shell")
	}
	for pid, proc := range processes {
		if ancestry[pid] {
			continue
		}
		visited := map[int]bool{pid: true}
		for parent := proc.ppid; parent > 0; {
			if ancestry[parent] {
				return foreground, errors.New("another job or shell is active")
			}
			if visited[parent] {
				return foreground, errors.New("terminal ancestry is cyclic")
			}
			next, present := processes[parent]
			if !present {
				break
			}
			visited[parent] = true
			parent = next.ppid
		}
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
