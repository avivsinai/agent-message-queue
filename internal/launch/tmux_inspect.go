package launch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

// tmuxEndedPaneLines is how many of the last text lines of an ended pane a
// launch result repeats. permlearn.Redact bounds each line.
const tmuxEndedPaneLines = 5

func tmuxResourceForAgent(resources []ResourceIdentity, handle string) *ResourceIdentity {
	for i := range resources {
		if resources[i].Agent == handle {
			resource := resources[i]
			return &resource
		}
	}
	return nil
}

func (b *TmuxBackend) inspect(ctx context.Context, binding BindingRecord, root *fsq.DeliveryRoot) (InspectResult, error) {
	if err := binding.Validate(); err != nil {
		return InspectResult{}, err
	}
	if err := b.validateBindingContext(binding); err != nil {
		return InspectResult{}, err
	}
	if _, _, err := parseTmuxSessionResource(binding); err != nil {
		return b.inspectOwnedLayout(ctx, binding, root)
	}
	sessionID, name, err := parseTmuxSessionResource(binding)
	if err != nil {
		return InspectResult{}, err
	}
	present, err := b.hasSession(ctx, name)
	if err != nil {
		return InspectResult{}, err
	}
	if !present {
		ids, err := b.sessionIDsWithNonce(ctx, binding.LaunchNonce)
		if err != nil {
			return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true}, nil
		}
		if len(ids) == 0 {
			return InspectResult{Status: InspectAbsent, Evidence: "tmux session is absent"}, nil
		}
		if err := b.checkBindingEpoch(ctx, binding); err != nil {
			return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true}, nil
		}
		if slices.Contains(ids, sessionID) {
			return InspectResult{Status: InspectUnknown, Evidence: fmt.Sprintf("tmux session %s carries this launch under another name; rename it back to %s or close it", sessionID, name), ActionRequired: true}, nil
		}
		return InspectResult{Status: InspectUnknown, Evidence: "tmux session identity is unresolved; marker inventory does not contain the bound session ID", ActionRequired: true}, nil
	}
	nonce, err := b.sessionNonce(ctx, name)
	if (err != nil || nonce != binding.LaunchNonce) && errors.Is(b.checkBindingEpoch(ctx, binding), errTmuxServerEpochMismatch) {
		return InspectResult{Status: InspectUnknown, Evidence: serverChangeRemedy(binding, ", and a session of the new server has the name of the team; "+b.renameTmuxSession(name)), ActionRequired: true}, nil
	}
	if err != nil {
		return InspectResult{}, err
	}
	if nonce != binding.LaunchNonce {
		return InspectResult{Status: InspectUnknown, Evidence: "tmux session nonce differs from binding", ActionRequired: true}, nil
	}
	if err := b.checkBindingEpoch(ctx, binding); err != nil {
		return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true}, nil
	}
	resources, err := b.liveResources(ctx, name)
	if err != nil {
		return InspectResult{}, err
	}
	want := withoutTmuxEpoch(binding.Resources.Resources)
	if len(resources) != len(want) {
		return InspectResult{Status: InspectUnknown, Evidence: "tmux resource inventory differs from binding", ActionRequired: true}, nil
	}
	live := make(map[string]string, len(resources))
	for _, resource := range resources {
		live[resource.OpaqueID] = resource.Agent
	}
	for _, expected := range want {
		if live[expected.OpaqueID] != expected.Agent {
			return InspectResult{Status: InspectUnknown, Evidence: "tmux resource identity differs from binding", ActionRequired: true}, nil
		}
	}
	if resources[0].OpaqueID != tmuxSessionResource(sessionID, name) {
		return InspectResult{Status: InspectUnknown, Evidence: "tmux session identity differs from binding", ActionRequired: true}, nil
	}
	return InspectResult{Status: InspectPresent, Evidence: "tmux session nonce and resource inventory match"}, nil
}

// endedPrograms reads one inventory of the server. Two answers prove that a
// pane is dead or gone: an inventory from the server generation of the binding,
// or the tmux diagnostic that no server runs on this socket.
func (b *TmuxBackend) endedPrograms(ctx context.Context, binding BindingRecord, resources []string) map[string]programEnd {
	epoch, started := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(epoch) || !positiveTmuxNumber(started) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
	defer cancel()
	panes := map[string][]string{}
	out, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id", "pane_dead", "pane_dead_status", "pane_dead_signal"))...)
	if err != nil {
		// tmux ends its server with the last pane.
		if !tmuxNoServer(out, b.socketPath(), err) {
			return nil
		}
	} else {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(line, tmuxFieldSeparator)
			if len(f) != 6 || f[0] != epoch || f[1] != started || !tmuxPaneID(f[2]) {
				return nil
			}
			panes[f[2]] = f[3:]
		}
	}
	ended := map[string]programEnd{}
	for _, resource := range resources {
		pane, ok := parseTmuxPaneResource(resource)
		if !ok {
			continue
		}
		state, present := panes[pane]
		if !present {
			ended[resource] = programEnd{cause: fmt.Sprintf("pane %s is gone: its program ended, or the pane was closed; tmux kept no exit status or text", pane)}
			continue
		}
		if state[0] != "1" {
			continue
		}
		cause := "the program in pane " + pane + " ended"
		if state[2] != "" {
			cause += " by signal " + permlearn.Redact(state[2])
		} else if state[1] != "" {
			cause += " with exit status " + permlearn.Redact(state[1])
		}
		if text := b.lastPaneText(ctx, pane); text != "" {
			cause += "; last lines: " + text
		}
		ended[resource] = programEnd{cause: cause, paneOpen: true}
	}
	return ended
}

// restartEndedSeats names the command that starts ended seats again. Next to a
// living seat only a replacement works, and it refuses a dead pane that only the
// tmux options of the user keep open. It starts a new conversation, so the advice
// says how to keep a saved one. Without a living seat, or in a layout placed
// inside a session of the user, the layout is closed and launched again.
func restartEndedSeats(request ReconcileRequest, binding BindingRecord, ended []ExecutionSeat) SeatRestart {
	const cause, endOthers = "correct the cause", "end the other agents of the session"
	project := "cd " + shellQuote(request.ProjectRoot) + " && "
	launch := commandLine("", nil, []string{"amq", "launch", "--session", request.Session, "--launcher", LauncherTMux})
	closeFirst := project + commandLine("", nil, []string{"amq", "launch", "close", "--session", request.Session}) + " && " + launch
	living := false
	for _, handle := range tmuxPersistedPaneHandles(binding) {
		living = living || !slices.ContainsFunc(ended, func(seat ExecutionSeat) bool { return seat.Handle == handle })
	}
	if _, _, err := parseTmuxSessionResource(binding); !living {
		return SeatRestart{cause + ", then", closeFirst}
	} else if err != nil {
		return SeatRestart{cause + ", " + endOthers + ", then", closeFirst}
	}
	if request.Config.RecoverExitedSeats && !slices.ContainsFunc(ended, func(seat ExecutionSeat) bool { return !seat.saved || seat.notExecuted }) {
		return SeatRestart{cause + ", then", project + launch}
	}
	var steps, saved []string
	for _, seat := range ended {
		if pane, ok := parseTmuxPaneResource(seat.Resource); ok && seat.ended.paneOpen && !request.Config.RecoverExitedSeats {
			steps = append(steps, "tmux -S "+tmuxRemedyArg(strings.TrimPrefix(binding.InstanceIdentity, "tmux-socket:"))+" kill-pane -t "+pane)
		}
		steps = append(steps, seatReplaceRecoveryRemedy(request.Session, seat.Handle))
		if seat.saved {
			saved = append(saved, seat.Handle)
		}
	}
	advice := cause + ", then"
	if len(saved) > 0 {
		advice = cause + "; to keep the saved conversation of " + strings.Join(saved, ", ") + ", " + endOthers + " and run " + closeFirst +
			"; to start a new conversation instead,"
	}
	return SeatRestart{advice, strings.Join(steps, " && ")}
}

// lastPaneText returns the last text lines of a dead pane on one line, or
// nothing when they cannot be read. The history is part of the request: tmux
// scrolls the screen by one line to write its own notice.
func (b *TmuxBackend) lastPaneText(ctx context.Context, pane string) string {
	out, err := b.run(ctx, b.args("capture-pane", "-p", "-J", "-S", fmt.Sprintf("-%d", tmuxEndedPaneLines), "-t", pane)...)
	if err != nil {
		return ""
	}
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		// tmux writes "Pane is dead (status, time)" into the pane.
		if line = strings.TrimSpace(permlearn.Redact(line)); line != "" && !strings.HasPrefix(line, "Pane is dead (") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines[max(0, len(lines)-tmuxEndedPaneLines):], " | ")
}

func (b *TmuxBackend) validateBindingContext(binding BindingRecord) error {
	return checkBindingContext(binding, LauncherTMux, TmuxProfile(), b.hostname,
		func() string { return "tmux-socket:" + b.socketPath() }, "")
}

func (b *TmuxBackend) liveResources(ctx context.Context, name string) ([]ResourceIdentity, error) {
	paneOut, paneErr := b.run(ctx, b.args("list-panes", "-s", "-t", "="+name, "-F", tmuxFormat("session_id", "session_name", "pane_id", "@amq_pane_agent"))...)
	if paneErr == nil {
		paneResources, parseErr := parseTmuxPaneInventory(strings.TrimSpace(paneOut), name)
		if parseErr == nil && boundAgentCount(paneResources) > 0 {
			return paneResources, nil
		}
	}
	out, err := b.run(ctx, b.args("list-windows", "-t", "="+name, "-F", tmuxFormat("session_id", "session_name", "window_id", "@amq_agent"))...)
	if err != nil {
		return nil, fmt.Errorf("inspect tmux windows: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, fmt.Errorf("tmux session has no windows")
	}
	resources := make([]ResourceIdentity, 0, len(lines)+1)
	var sessionID string
	for i, line := range lines {
		fields := strings.Split(line, tmuxFieldSeparator)
		if len(fields) != 4 || fields[0] == "" || fields[1] != name || fields[2] == "" || fields[3] == "" {
			return nil, fmt.Errorf("invalid tmux resource inventory line %q", line)
		}
		if i == 0 {
			sessionID = fields[0]
			resources = append(resources, ResourceIdentity{OpaqueID: tmuxSessionResource(sessionID, name)})
		} else if fields[0] != sessionID {
			return nil, fmt.Errorf("tmux inventory crossed session identities")
		}
		resources = append(resources, ResourceIdentity{OpaqueID: tmuxWindowResource(fields[2]), Agent: fields[3]})
	}
	return resources, nil
}

func (b *TmuxBackend) inspectOwnedLayout(ctx context.Context, binding BindingRecord, root *fsq.DeliveryRoot) (InspectResult, error) {
	if err := b.checkBindingEpoch(ctx, binding); errors.Is(err, errTmuxServerEpochMismatch) {
		closeTeam := commandLine("", nil, []string{"amq", "launch", "close", "--session", filepath.Base(root.Base())})
		return InspectResult{Status: InspectUnknown, Evidence: serverChangeRemedy(binding, "; run: "+closeTeam+"; then run amq launch again"), ActionRequired: true}, nil
	} else if err != nil {
		return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true}, nil
	}
	for pane, handle := range tmuxPersistedPaneHandles(binding) {
		exists, err := b.paneExists(ctx, pane)
		if err != nil {
			return InspectResult{}, err
		}
		if !exists {
			continue
		}
		ok, err := b.paneAuthenticated(ctx, pane, handle, binding.LaunchNonce)
		if err != nil {
			return InspectResult{}, err
		}
		if !ok {
			return InspectResult{Status: InspectUnknown, Evidence: "persisted pane identity is not authenticated", ActionRequired: true}, nil
		}
	}
	panes := tmuxOwnedPaneIDs(binding)
	if len(panes) == 0 {
		return InspectResult{}, fmt.Errorf("binding has no valid tmux session identity")
	}
	if windowID, ok := parseTmuxWindowOwned(binding); ok {
		exists, err := b.windowExists(ctx, windowID)
		if err != nil {
			return InspectResult{}, err
		}
		if !exists {
			for _, pane := range panes {
				paneExists, paneErr := b.paneExists(ctx, pane)
				if paneErr != nil {
					return InspectResult{}, paneErr
				}
				if paneExists {
					return InspectResult{Status: InspectUnknown, Evidence: "owned window is absent while panes remain", ActionRequired: true}, nil
				}
			}
			return InspectResult{Status: InspectAbsent, Evidence: "tmux window is absent"}, nil
		}
		inWindow, err := b.paneIDsInWindow(ctx, windowID)
		if err != nil {
			return InspectResult{}, err
		}
		status, evidence := tmuxWindowInventoryStatus(inWindow, panes, nil)
		if status == InspectAbsent {
			if exists, existErr := b.anyOwnedPaneExists(ctx, panes); existErr != nil {
				return InspectResult{}, existErr
			} else if exists {
				return InspectResult{Status: InspectUnknown, Evidence: "owned pane is not in the bound window", ActionRequired: true}, nil
			}
		}
		if status != InspectPresent {
			return InspectResult{Status: status, Evidence: evidence, ActionRequired: status == InspectUnknown}, nil
		}
	} else {
		launcher := binding.Placement.Effective.LauncherPane
		if launcher == "" {
			return InspectResult{}, fmt.Errorf("binding has no launcher pane or owned window")
		}
		exists, err := b.paneExists(ctx, launcher)
		if err != nil {
			return InspectResult{}, err
		}
		if !exists {
			for _, pane := range panes {
				paneExists, paneErr := b.paneExists(ctx, pane)
				if paneErr != nil {
					return InspectResult{}, paneErr
				}
				if paneExists {
					return InspectResult{Status: InspectUnknown, Evidence: "launcher pane is absent while panes remain", ActionRequired: true}, nil
				}
			}
			return InspectResult{Status: InspectAbsent, Evidence: "tmux pane is absent"}, nil
		}
		launcherWindow, err := b.paneWindowID(ctx, launcher)
		if err != nil {
			return InspectResult{}, err
		}
		inWindow, err := b.paneIDsInWindow(ctx, launcherWindow)
		if err != nil {
			return InspectResult{}, err
		}
		status, evidence := tmuxWindowInventoryStatus(inWindow, panes, []string{launcher})
		if status == InspectAbsent {
			if exists, existErr := b.anyOwnedPaneExists(ctx, panes); existErr != nil {
				return InspectResult{}, existErr
			} else if exists {
				return InspectResult{Status: InspectUnknown, Evidence: "owned pane is not in the launcher window", ActionRequired: true}, nil
			}
		}
		if status != InspectPresent {
			return InspectResult{Status: status, Evidence: evidence, ActionRequired: status == InspectUnknown}, nil
		}
	}
	if launcher := binding.Placement.Effective.LauncherPane; launcher != "" {
		exists, err := b.paneExists(ctx, launcher)
		if err != nil {
			return InspectResult{}, err
		}
		if !exists {
			return InspectResult{Status: InspectUnknown, Evidence: "launcher pane is absent", ActionRequired: true}, nil
		}
	}
	return InspectResult{Status: InspectPresent, Evidence: "tmux owned panes match"}, nil
}

func (b *TmuxBackend) anyOwnedPaneExists(ctx context.Context, panes []string) (bool, error) {
	for _, pane := range panes {
		exists, err := b.paneExists(ctx, pane)
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

func tmuxPaneSetExtra(live map[string]bool, expected []string) (extra []string) {
	want := make(map[string]bool, len(expected))
	for _, id := range expected {
		if id == "" {
			continue
		}
		want[id] = true
	}
	for id := range live {
		if !want[id] {
			extra = append(extra, id)
		}
	}
	return extra
}

func tmuxWindowInventoryStatus(live map[string]bool, owned, extras []string) (InspectStatus, string) {
	expected := make([]string, 0, len(owned)+len(extras))
	expected = append(expected, owned...)
	expected = append(expected, extras...)
	extra := tmuxPaneSetExtra(live, expected)
	if len(extra) > 0 {
		return InspectUnknown, "unowned pane is in the owned window"
	}
	ownedLive := 0
	for _, id := range owned {
		if live[id] {
			ownedLive++
		}
	}
	if ownedLive == len(owned) {
		return InspectPresent, "tmux owned panes match"
	}
	if ownedLive == 0 {
		return InspectAbsent, "tmux pane is absent"
	}
	return InspectUnknown, "owned window pane inventory is incomplete"
}

func tmuxAgentInventoryIssues(resources []ResourceIdentity, plan Plan, containers int) []string {
	expected := make(map[string]bool, len(plan.Agents))
	for _, agent := range plan.Agents {
		expected[agent.Handle] = true
	}
	live := make(map[string]int, len(resources))
	issues := make([]string, 0)
	for _, resource := range resources {
		if resource.Agent != "" {
			live[resource.Agent]++
			if !expected[resource.Agent] {
				issues = append(issues, "unexpected:"+resource.Agent)
			}
		}
	}
	for _, agent := range plan.Agents {
		switch live[agent.Handle] {
		case 0:
			issues = append(issues, "missing:"+agent.Handle)
		case 1:
		default:
			issues = append(issues, "duplicate:"+agent.Handle)
		}
	}
	if len(resources) != len(plan.Agents)+containers {
		issues = append(issues, fmt.Sprintf("resource_count:%d", len(resources)))
	}
	return issues
}
