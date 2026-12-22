package pi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

const ShutdownBridgeRevision = 11

type ShutdownResult struct {
	Reason string
	Err    error
	Done   bool
}

type shutdownRequest struct {
	Protocol          string `json:"protocol"`
	Ref               string `json:"ref"`
	Kind              string `json:"kind"`
	BridgeRevision    int    `json:"bridge_revision"`
	SessionGeneration string `json:"session_generation"`
	CreatedAt         string `json:"created_at"`
	NotAfter          string `json:"not_after"`
}

type shutdownEvent struct {
	Protocol          string `json:"protocol"`
	Ref               string `json:"ref"`
	Event             string `json:"event"`
	Reason            string `json:"reason"`
	Error             string `json:"error"`
	Kind              string `json:"kind"`
	SessionGeneration string `json:"session_generation"`
}

// ShutdownPreflight reports the refusals that the bridge's heartbeat already
// shows, without sending a request, and the bridge process that would answer.
// A busy turn and an editor draft are not in the heartbeat; only the bridge
// can refuse those, at dispatch.
func ShutdownPreflight(root, handle string) (int, ShutdownResult) {
	live, result := shutdownBridge(root, handle)
	if result.Reason != "" {
		return 0, result
	}
	if live.surface != "tui" {
		return 0, ShutdownResult{Reason: "stop_preconditions_unproven", Err: fmt.Errorf("pi for %s has no terminal session; conditional shutdown needs the pi TUI", handle)}
	}
	if live.openPrompts != 0 {
		return 0, ShutdownResult{Reason: "seat_waits_on_dialog", Err: fmt.Errorf("an extension prompt is open in the pi seat %s", handle)}
	}
	return live.pid, ShutdownResult{}
}

// shutdownBridge returns the live bridge that can take a conditional shutdown.
func shutdownBridge(root, handle string) (livenessState, ShutdownResult) {
	live := liveBridgeForHandle(root, handle, time.Now())
	if !live.live {
		return live, ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("pi bridge for %s is not live (%s)", handle, live.reason)}
	}
	if live.revision < ShutdownBridgeRevision {
		return live, ShutdownResult{Reason: "stop_preconditions_unproven", Err: fmt.Errorf("pi bridge for %s is revision %d; conditional shutdown needs revision %d", handle, live.revision, ShutdownBridgeRevision)}
	}
	if !validGeneration(live.gen) {
		return live, ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("pi bridge for %s has no valid session generation", handle)}
	}
	return live, ShutdownResult{}
}

// Shutdown conditionally stops the live generation of the bridge process pid,
// which the caller proved to be the seat's. Another process that took over the
// bridge since then gets no request. The bridge writes
// terminal evidence before it invokes pi's native shutdown. An absent or
// unreadable terminal record is indeterminate, never a reason to close.
func Shutdown(ctx context.Context, root, handle string, pid int, deadline time.Time) ShutdownResult {
	live, result := shutdownBridge(root, handle)
	if result.Reason != "" {
		return result
	}
	if live.pid != pid {
		return ShutdownResult{Reason: "stale_epoch", Err: fmt.Errorf("the live pi bridge for %s is now process %d, not the verified process %d; retry", handle, live.pid, pid)}
	}
	dir := bridgePath(root, handle, piWire)
	ref, err := newShutdownRef()
	if err != nil {
		return ShutdownResult{Reason: "stop_indeterminate", Err: err}
	}
	now := time.Now().UTC()
	req := shutdownRequest{Protocol: piWire.protocol, Ref: ref, Kind: "shutdown", BridgeRevision: ShutdownBridgeRevision, SessionGeneration: live.gen, CreatedAt: now.Format(time.RFC3339Nano), NotAfter: deadline.UTC().Format(time.RFC3339Nano)}
	payload, err := json.Marshal(req)
	if err != nil {
		return ShutdownResult{Reason: "stop_indeterminate", Err: err}
	}
	if err := writeAtomicNew(bridgeRequestPath(dir, ref), payload); err != nil {
		return ShutdownResult{Reason: "stop_indeterminate", Err: err}
	}
	for {
		result := readShutdown(dir, ref, live.gen)
		if result.Done || result.Reason != "" {
			return result
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return ShutdownResult{Reason: "stop_timed_out", Err: fmt.Errorf("conditional shutdown for %s did not finish before the stop deadline", handle)}
		}
		select {
		case <-ctx.Done():
			return ShutdownResult{Reason: "stop_timed_out", Err: ctx.Err()}
		case <-time.After(submitPollStep):
		}
	}
}

func readShutdown(dir, ref, generation string) ShutdownResult {
	data, err := readEventLines(dir, ref)
	if err != nil {
		return ShutdownResult{Reason: "stop_indeterminate", Err: err}
	}
	for _, line := range data {
		var ev shutdownEvent
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Protocol != piWire.protocol || ev.Ref != ref {
			continue
		}
		switch ev.Event {
		case "completed":
			if ev.Kind == "shutdown" && ev.SessionGeneration == generation {
				return ShutdownResult{Done: true}
			}
			return ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("shutdown terminal event does not match generation %s", generation)}
		case "refused":
			reason := map[string]string{"busy": "seat_busy_in_turn", "dirty_editor": "seat_dirty_editor", "dialog_open": "seat_waits_on_dialog", "generation": "stale_epoch", "expired": "stop_timed_out", "revision": "stop_preconditions_unproven", "unsupported": "stop_preconditions_unproven"}[ev.Reason]
			if reason == "" {
				reason = "stop_preconditions_unproven"
			}
			return ShutdownResult{Reason: reason, Err: fmt.Errorf("pi bridge refused shutdown (%s): %s", ev.Reason, ev.Error)}
		case "failed", "cancelled", "uncertain":
			return ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("pi bridge published unexpected shutdown terminal %q", ev.Event)}
		}
	}
	return ShutdownResult{}
}

func bridgeRequestPath(dir, ref string) string {
	return filepath.Join(dir, "requests", refSanitize(ref)+".json")
}

func readEventLines(dir, ref string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "events", refSanitize(ref)+".jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\n"), nil
}

func newShutdownRef() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	uuid := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
	return protocol.EncodeRef("amq-launch", "pi-shutdown", uuid), nil
}
