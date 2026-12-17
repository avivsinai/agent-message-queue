package launch

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

func (b *TmuxBackend) sessionNonce(ctx context.Context, name string) (string, error) {
	out, err := b.run(ctx, b.args("show-environment", "-t", "="+name, tmuxNonceEnvironment)...)
	if err != nil {
		return "", fmt.Errorf("read tmux launch nonce: %w", err)
	}
	key, value, ok := strings.Cut(strings.TrimSpace(out), "=")
	if !ok || key != tmuxNonceEnvironment || value == "" {
		return "", fmt.Errorf("tmux launch nonce marker is missing")
	}
	return value, nil
}

// sessionIDsWithNonce lists only sessions carrying this launch generation's
// environment marker. Display names are user-mutable and not ownership evidence.
func (b *TmuxBackend) sessionIDsWithNonce(ctx context.Context, nonce string) ([]string, error) {
	out, err := b.run(ctx, b.args("list-sessions", "-F", tmuxFormat("session_id", "AMQ_LAUNCH_NONCE"))...)
	if err != nil {
		if tmuxNoServer(out, b.socketPath(), err) {
			return nil, nil
		}
		return nil, err
	}
	ids := make([]string, 0)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, tmuxFieldSeparator)
		if len(fields) != 2 || fields[0] == "" {
			return nil, fmt.Errorf("invalid tmux session marker inventory line %q", line)
		}
		if fields[1] == nonce {
			ids = append(ids, fields[0])
		}
	}
	return ids, nil
}

// tmuxNoServer accepts only a complete raw tmux diagnostic for this exact
// socket. Searching the wrapped error could find these words in argv instead.
func tmuxNoServer(out, socket string, err error) bool {
	if code, ok := commandExitCode(err); !ok || code != 1 {
		return false
	}
	out = strings.TrimRight(out, "\r\n")
	return out == "error connecting to "+socket+" (No such file or directory)" ||
		out == "no server running" ||
		out == "no server running on "+socket
}

func (b *TmuxBackend) markWindow(ctx context.Context, windowID, handle string) error {
	if _, err := b.run(ctx, b.args("set-option", "-w", "-t", windowID, "@amq_agent", handle)...); err != nil {
		return fmt.Errorf("mark tmux window for %s: %w", handle, err)
	}
	return nil
}

// protectWindowTitles is best effort, only after the caller has finished the
// required tmux operations. All of this layout's titles share one short budget.
func (b *TmuxBackend) protectWindowTitles(parent context.Context, windowIDs ...string) {
	if len(windowIDs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 250*time.Millisecond)
	defer cancel()
	for _, windowID := range windowIDs {
		for _, option := range []string{"automatic-rename", "allow-rename"} {
			if ctx.Err() != nil {
				return
			}
			if _, err := b.run(ctx, b.args("set-option", "-w", "-t", windowID, option, "off")...); err != nil {
				log.Printf("tmux %s off failed for new window %s; title may change: %v", option, windowID, err)
			}
		}
	}
}

func (b *TmuxBackend) markOwnedWindow(ctx context.Context, windowID, nonce string) error {
	if _, err := b.run(ctx, b.args("set-option", "-w", "-t", windowID, tmuxPaneNonceOption, nonce)...); err != nil {
		return fmt.Errorf("mark tmux owned window nonce: %w", err)
	}
	return nil
}

func (b *TmuxBackend) paneWindowID(ctx context.Context, paneID string) (string, error) {
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", paneID, "#{window_id}")...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if id == "" {
		return "", fmt.Errorf("pane %s has no window identity", paneID)
	}
	return id, nil
}

func (b *TmuxBackend) windowsWithNonce(ctx context.Context, nonce string) ([]string, error) {
	out, err := b.run(ctx, b.args("list-windows", "-a", "-F", tmuxFormat("window_id", "@amq_launch_nonce"))...)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, tmuxFieldSeparator)
		if len(fields) != 2 {
			return nil, fmt.Errorf("invalid tmux window inventory line %q", line)
		}
		if fields[1] == nonce && fields[0] != "" {
			ids = append(ids, fields[0])
		}
	}
	return ids, nil
}

func (b *TmuxBackend) markPane(ctx context.Context, paneID string, agent AgentPlan, nonce string, recoverExited bool) error {
	handle := agent.Handle
	if _, err := b.run(ctx, b.args("set-option", "-p", "-t", paneID, "@amq_pane_agent", handle)...); err != nil {
		return fmt.Errorf("mark tmux pane for %s: %w", handle, err)
	}
	if _, err := b.run(ctx, b.args("set-option", "-p", "-t", paneID, tmuxPaneNonceOption, nonce)...); err != nil {
		return fmt.Errorf("mark tmux pane nonce for %s: %w", handle, err)
	}
	if recoverExited {
		if _, err := b.run(ctx, b.args("set-option", "-p", "-t", paneID, "remain-on-exit", "on", ";", "set-option", "-p", "-t", paneID, tmuxSeatGenerationOption, agent.LaunchNonce, ";", "set-option", "-pF", "-t", paneID, tmuxSeatCommandOption, "#{pane_start_command}")...); err != nil {
			return fmt.Errorf("retain tmux pane for %s: %w", handle, err)
		}
	}
	return nil
}

func (b *TmuxBackend) paneExists(ctx context.Context, paneID string) (bool, error) {
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", paneID, "#{pane_id}")...)
	if err != nil {
		if tmuxTargetMissing(err) {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(out) == paneID, nil
}

func (b *TmuxBackend) windowExists(ctx context.Context, windowID string) (bool, error) {
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", windowID, "#{window_id}")...)
	if err != nil {
		if tmuxTargetMissing(err) {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(out) == windowID, nil
}

func (b *TmuxBackend) paneIDsInWindow(ctx context.Context, windowID string) (map[string]bool, error) {
	out, err := b.run(ctx, b.args("list-panes", "-t", windowID, "-F", "#{pane_id}")...)
	if err != nil {
		return nil, err
	}
	return tmuxPaneIDSet(out), nil
}

func (b *TmuxBackend) paneMarkers(ctx context.Context, paneID string) (string, string, error) {
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", paneID, tmuxFormat("@amq_pane_agent", "@amq_launch_nonce"))...)
	if err != nil {
		return "", "", err
	}
	fields := strings.Split(strings.TrimSpace(out), tmuxFieldSeparator)
	if len(fields) != 2 {
		return "", "", fmt.Errorf("invalid tmux ownership markers for pane %s", paneID)
	}
	return fields[0], fields[1], nil
}

func (b *TmuxBackend) paneAuthenticated(ctx context.Context, paneID, expectedHandle, nonce string) (bool, error) {
	handle, liveNonce, err := b.paneMarkers(ctx, paneID)
	if err != nil {
		if tmuxTargetMissing(err) {
			return false, nil
		}
		return false, err
	}
	if handle == "" || liveNonce != nonce {
		return false, nil
	}
	if expectedHandle != "" && handle != expectedHandle {
		return false, nil
	}
	return true, nil
}

// The tmux server evaluates the generation and pane markers in the command
// queue that performs the kill, even if the socket was rebound since Inspect.
func (b *TmuxBackend) closeBoundPane(ctx context.Context, pane, handle, nonce, epoch, started string, placement tmuxClosePlacement) error {
	guard := "#{==:#{pane_id}," + pane + "}"
	for _, marker := range [][2]string{{"pid", epoch}, {"start_time", started}, {"@amq_pane_agent", handle}, {tmuxPaneNonceOption, nonce}} {
		guard = "#{&&:" + guard + ",#{==:#{" + marker[0] + "}," + marker[1] + "}}"
	}
	if placement.field != "" {
		guard = "#{&&:" + guard + ",#{pane_dead}}"
		guard = "#{&&:" + guard + ",#{==:#{" + placement.field + "}," + placement.id + "}}"
	}
	out, err := b.run(ctx, b.args("if-shell", "-F", "-t", pane, guard, "kill-pane -t "+pane+" ; display-message -p closed", "display-message -p refused")...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "closed" {
		return fmt.Errorf("%w: %s", errCloseRefused, ownedPaneIdentityUnavailable)
	}
	return nil
}

const tmuxStartPrefix = "tmux:v1:server-start:"

func tmuxServerStart(binding BindingRecord) string {
	for _, r := range binding.Resources.Resources {
		if v, ok := strings.CutPrefix(r.OpaqueID, tmuxStartPrefix); ok && r.Agent == "" {
			return v
		}
	}
	return ""
}
func positiveTmuxNumber(raw string) bool {
	v, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && v > 0
}

func (b *TmuxBackend) checkBindingEpoch(ctx context.Context, binding BindingRecord) error {
	want := parseTmuxEpoch(binding)
	if want == "" {
		return nil
	}
	got, err := b.serverEpoch(ctx)
	if err != nil {
		if tmuxTargetMissing(err) {
			return errTmuxServerEpochMismatch
		}
		return err
	}
	if got != want {
		return errTmuxServerEpochMismatch
	}
	return nil
}

func (b *TmuxBackend) serverEpoch(ctx context.Context) (string, error) {
	out, err := b.run(ctx, b.args("display-message", "-p", "#{pid}")...)
	if err != nil {
		out, err = b.run(ctx, b.args("list-sessions", "-F", "#{pid}")...)
		if err != nil {
			return "", err
		}
	}
	pid := strings.TrimSpace(out)
	if i := strings.IndexByte(pid, '\n'); i >= 0 {
		pid = strings.TrimSpace(pid[:i])
	}
	if pid == "" || pid == "0" {
		return "", fmt.Errorf("tmux server pid is missing")
	}
	return pid, nil
}

func (b *TmuxBackend) withServerEpoch(ctx context.Context, resources []ResourceIdentity) ([]ResourceIdentity, error) {
	if parseTmuxEpoch(BindingRecord{Resources: ResourceIdentitySet{Resources: resources}}) != "" {
		return resources, nil
	}
	out, err := b.run(ctx, b.args("display-message", "-p", tmuxFormat("pid", "start_time"))...)
	if err != nil {
		return nil, fmt.Errorf("persist tmux server epoch: %w", err)
	}
	fields := strings.Split(strings.TrimSpace(out), tmuxFieldSeparator)
	if len(fields) != 2 || !positiveTmuxNumber(fields[0]) || !positiveTmuxNumber(fields[1]) {
		return nil, fmt.Errorf("tmux server generation unavailable")
	}
	return append(append([]ResourceIdentity(nil), resources...), ResourceIdentity{OpaqueID: tmuxEpochPrefix + fields[0]}, ResourceIdentity{OpaqueID: tmuxStartPrefix + fields[1]}), nil
}

func parseTmuxEpoch(binding BindingRecord) string {
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" {
			continue
		}
		if id, ok := strings.CutPrefix(resource.OpaqueID, tmuxEpochPrefix); ok && id != "" {
			return id
		}
	}
	return ""
}

func withoutTmuxEpoch(resources []ResourceIdentity) []ResourceIdentity {
	out := make([]ResourceIdentity, 0, len(resources))
	for _, resource := range resources {
		if resource.Agent == "" && (strings.HasPrefix(resource.OpaqueID, tmuxEpochPrefix) || strings.HasPrefix(resource.OpaqueID, tmuxStartPrefix)) {
			continue
		}
		out = append(out, resource)
	}
	return out
}

type tmuxClosePlacement struct{ field, id string }

// vacantPaneInventory removes only panes proven absent across this server
// generation. Inspect authenticates the remaining layout. The placement ID
// also fences the native kill if a pane moves after inspection.
func (b *TmuxBackend) vacantPaneInventory(ctx context.Context, binding BindingRecord, vacant *vacantClose) (BindingRecord, tmuxClosePlacement, error) {
	var placement tmuxClosePlacement
	out, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id", "window_id", "session_id"))...)
	if err != nil {
		if !tmuxNoServer(out, b.socketPath(), err) || binding.Placement.Effective.LauncherPane != "" {
			return binding, placement, err
		}
		vacant.absent = tmuxOwnedPaneIDs(binding)
		return binding, placement, nil
	}
	type location struct{ window, session string }
	locations := map[string]location{}
	epoch, started := parseTmuxEpoch(binding), tmuxServerStart(binding)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, tmuxFieldSeparator)
		if len(f) != 5 || f[0] != epoch || f[1] != started || !tmuxPaneID(f[2]) || !tmuxObjectID(f[3], '@') || !tmuxObjectID(f[4], '$') {
			return binding, placement, errTmuxServerEpochMismatch
		}
		if _, seen := locations[f[2]]; seen {
			return binding, placement, errOwnedPaneIdentityUnavailable
		}
		locations[f[2]] = location{f[3], f[4]}
	}
	if window, ok := parseTmuxWindowOwned(binding); ok && tmuxObjectID(window, '@') {
		placement = tmuxClosePlacement{"window_id", window}
	} else if session, _, err := parseTmuxSessionResource(binding); err == nil && tmuxObjectID(session, '$') {
		placement = tmuxClosePlacement{"session_id", session}
	} else if launcher := binding.Placement.Effective.LauncherPane; tmuxPaneID(launcher) && locations[launcher].window != "" {
		placement = tmuxClosePlacement{"window_id", locations[launcher].window}
	}
	var remaining []ResourceIdentity
	for _, r := range binding.Resources.Resources {
		if r.Agent != "" {
			pane, ok := parseTmuxPaneResource(r.OpaqueID)
			if !ok {
				return binding, placement, errOwnedPaneIdentityUnavailable
			}
			where, live := locations[pane]
			if !live {
				vacant.absent = append(vacant.absent, pane)
				continue
			}
			if placement.field == "" || placement.field == "window_id" && where.window != placement.id || placement.field == "session_id" && where.session != placement.id {
				return binding, placement, errOwnedPaneIdentityUnavailable
			}
		}
		remaining = append(remaining, r)
	}
	binding.Resources.Resources = remaining
	return binding, placement, nil
}
