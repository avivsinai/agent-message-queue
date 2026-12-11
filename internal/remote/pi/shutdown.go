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

// Shutdown conditionally stops the live bridge generation. The bridge writes
// terminal evidence before it invokes pi's native shutdown. An absent or
// unreadable terminal record is indeterminate, never a reason to close.
func Shutdown(ctx context.Context, root, handle string, deadline time.Time) ShutdownResult {
	dir := bridgeDir{dir: bridgePath(root, handle, piWire), names: piWire}
	live := dir.liveness(time.Now())
	if !live.live {
		return ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("pi bridge for %s is not live (%s)", handle, live.reason)}
	}
	if live.revision < ShutdownBridgeRevision {
		return ShutdownResult{Reason: "stop_preconditions_unproven", Err: fmt.Errorf("pi bridge for %s is revision %d; conditional shutdown needs revision %d", handle, live.revision, ShutdownBridgeRevision)}
	}
	if !validGeneration(live.gen) {
		return ShutdownResult{Reason: "stop_indeterminate", Err: fmt.Errorf("pi bridge for %s has no valid session generation", handle)}
	}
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
	if err := writeAtomicNew(bridgeRequestPath(dir.dir, ref), payload); err != nil {
		return ShutdownResult{Reason: "stop_indeterminate", Err: err}
	}
	for {
		result := readShutdown(dir.dir, ref, live.gen)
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
