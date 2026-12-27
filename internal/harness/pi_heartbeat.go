package harness

import (
	"encoding/json"
	"io"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	PiBridgeProtocol = "amq:pi-bridge:v1"
	// PiBridgeBusyRevision added queued follow-up delivery for a busy TUI.
	PiBridgeBusyRevision = 9
)

// PiHeartbeat holds the shared fields of the Pi bridge liveness record.
type PiHeartbeat struct {
	Protocol          string          `json:"protocol"`
	Live              bool            `json:"live"`
	PID               int             `json:"pid"`
	ProcessStart      string          `json:"process_start"`
	SessionGeneration string          `json:"session_generation"`
	Surface           string          `json:"surface"`
	Doorbell          bool            `json:"doorbell"`
	BridgeRevision    int             `json:"bridge_revision"`
	UrgentSteer       int             `json:"urgent_steer"`
	OpenPrompts       int             `json:"open_prompts"`
	Upgrade           json.RawMessage `json:"upgrade"`
	QueuedDoorbell    *struct {
		Attempt    string `json:"attempt"`
		EnqueuedAt string `json:"enqueued_at"`
	} `json:"queued_doorbell"`
}

// ServingGeneration identifies the owner of a Pi hook. A stale heartbeat
// alone does not displace a generation. Wake delivery also checks freshness.
func (h PiHeartbeat) ServingGeneration() string {
	if h.Protocol != PiBridgeProtocol || !h.Live || h.PID <= 0 || h.Surface != "tui" || (!h.Doorbell && h.BridgeRevision < PiBridgeBusyRevision) {
		return ""
	}
	return h.SessionGeneration
}

// ReadPiHeartbeat returns the file time even on a read or decode error so
// the wake can distinguish a recent unreadable record from an old one.
func ReadPiHeartbeat(root, handle string) (PiHeartbeat, time.Time, error) {
	var record PiHeartbeat
	file := filepath.Join(root, "agents", handle, "extensions", "pi-bridge", "bridge.liveness")
	// Match the Pi adapter's read limit. Keep the file time even if the
	// contents exceed it, so the wake still ages an unreadable record.
	const limit = 64 << 10
	f, st, err := fsq.OpenRegularNoFollowBounded(file, 0)
	if err != nil {
		return record, time.Time{}, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return record, st.ModTime(), fsq.ErrTooLarge
	}
	if err == nil {
		err = json.Unmarshal(data, &record)
	}
	return record, st.ModTime(), err
}
