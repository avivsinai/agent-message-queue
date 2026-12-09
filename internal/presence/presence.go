package presence

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// HookActivity is a harness-observed signal, separate from the agent's
// manually managed status and note. ObservedAt, not LastSeen, dates it.
type HookActivity struct {
	State            string `json:"state"`
	ObservedAt       string `json:"observed_at"`
	BackgroundActive bool   `json:"background_active"`
	SessionID        string `json:"session_id,omitempty"`
}

// Presence captures the current presence for an agent handle.
type Presence struct {
	Schema   int    `json:"schema"`
	Handle   string `json:"handle"`
	Status   string `json:"status"`
	LastSeen string `json:"last_seen"`
	Note     string `json:"note,omitempty"`
	// NoteAt is the note text's last change, not a wake's liveness Touch.
	// Absence means its age is unknown, not recently written.
	NoteAt           string        `json:"note_at,omitempty"`
	HookActivity     *HookActivity `json:"hook_activity,omitempty"`
	NotifierStatus   string        `json:"notifier_status,omitempty"`
	NotifierMode     string        `json:"notifier_mode,omitempty"`
	NotifierReason   string        `json:"notifier_reason,omitempty"`
	DoorbellParked   bool          `json:"doorbell_parked,omitempty"`
	DoorbellAttempts uint          `json:"doorbell_attempts,omitempty"`
}

func New(handle, status, note string, now time.Time) Presence {
	return Presence{
		Schema:   1,
		Handle:   handle,
		Status:   status,
		LastSeen: now.UTC().Format(time.RFC3339Nano),
		Note:     note,
		NoteAt:   noteAtNow(note, now),
	}
}

func marshal(p Presence) ([]byte, error) {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func Write(root string, p Presence) error {
	data, err := marshal(p)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(root, filepath.Join("agents", p.Handle, "presence.json"), data, 0o600)
	return err
}

// writeRefresh refreshes advisory last-seen state without an fsync. Its loss
// is treated like an absent beat; every other presence change stays durable.
func writeRefresh(root string, p Presence) error {
	data, err := marshal(p)
	if err != nil {
		return err
	}
	return fsq.WriteStateFileUnsynced(root, filepath.Join("agents", p.Handle, "presence.json"), data, 0o600)
}

// WriteDeliveryRoot writes presence through an already authorized root
// capability. Send/reply use this form so a path alias change cannot redirect a
// best-effort presence update outside the authorized tree.
func WriteDeliveryRoot(root *fsq.DeliveryRoot, p Presence) error {
	data, err := marshal(p)
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(filepath.Join("agents", p.Handle), "presence.json", data, 0o600)
	return err
}

func writeRefreshDeliveryRoot(root *fsq.DeliveryRoot, p Presence) error {
	data, err := marshal(p)
	if err != nil {
		return err
	}
	return root.WriteHeartbeatFile(filepath.Join("agents", p.Handle), "presence.json", data, 0o600)
}

// LockName is the file in an agent directory that every presence writer
// locks around its read-modify-write of presence.json, across processes.
const LockName = ".presence.lock"

// Update applies change to the stored presence, or to a default "active"
// presence when none exists, refreshes LastSeen, and writes the result under
// the presence lock. Each writer changes only the fields it owns, so the
// agent's status and note and the wake's notifier and doorbell state survive
// each other's writes.
func Update(root, handle string, change func(*Presence)) (Presence, error) {
	dir := filepath.Join(root, "agents", handle)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Presence{}, err
	}
	var p Presence
	err := lock.WithExclusiveFileLock(filepath.Join(dir, LockName), func() error {
		data, err := os.ReadFile(filepath.Join(dir, "presence.json"))
		if p, err = updated(handle, data, err, change); err != nil {
			return err
		}
		if change == nil {
			return writeRefresh(root, p)
		}
		return Write(root, p)
	})
	if err != nil {
		return Presence{}, err
	}
	return p, nil
}

// UpdateDeliveryRoot is Update through a pinned root capability.
func UpdateDeliveryRoot(root *fsq.DeliveryRoot, handle string, change func(*Presence)) (Presence, error) {
	dir := filepath.Join("agents", handle)
	f, err := root.OpenLockFile(dir, LockName, 0o600)
	if err != nil {
		return Presence{}, err
	}
	defer func() { _ = f.Close() }()
	if err := lock.Lock(f); err != nil {
		return Presence{}, err
	}
	defer func() { _ = lock.Unlock(f) }()
	data, err := root.ReadFile(filepath.Join(dir, "presence.json"))
	p, err := updated(handle, data, err, change)
	if err != nil {
		return Presence{}, err
	}
	if change == nil {
		return p, writeRefreshDeliveryRoot(root, p)
	}
	return p, WriteDeliveryRoot(root, p)
}

// Decode reads presence, mapping a cut JSON write to absence. Subpackages
// that read presence through a different capability use the same rule.
func Decode(data []byte, p *Presence) error {
	err := json.Unmarshal(data, p)
	if err == nil {
		return nil
	}
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return os.ErrNotExist
	}
	return err
}

func updated(handle string, data []byte, readErr error, change func(*Presence)) (Presence, error) {
	now := time.Now()
	p := New(handle, "active", "", now)
	switch {
	case readErr == nil:
		if err := Decode(data, &p); err == nil {
			if p.Status == "" {
				p.Status = "active"
			}
			p.LastSeen = now.UTC().Format(time.RFC3339Nano)
		} else if os.IsNotExist(err) {
			// A cut advisory write is a lost heartbeat, not partially decoded
			// status, note or wake state. The next writer resets defaults.
			p = New(handle, "active", "", now)
		} else {
			return Presence{}, err
		}
	case !os.IsNotExist(readErr):
		return Presence{}, readErr
	}
	if change != nil {
		change(&p)
	}
	return p, nil
}

// SetStatus records the agent's own status and note.
func SetStatus(root, handle, status, note string) (Presence, error) {
	return Update(root, handle, statusChange(status, note))
}

// ErrStaleServingGeneration means the caller no longer owns the pi bridge
// whose activity it tried to report.
var ErrStaleServingGeneration = errors.New("stale pi serving generation")

// SetHookActivity replaces observed state under the same lock as manual
// status, notes and wake state. It does not refresh LastSeen or create a
// default status. Prompt and start events replace the session; ending and
// notification events match it.
func SetHookActivity(root, handle, state, sessionID string, background *bool, replaceSession bool) (Presence, error) {
	return setHookActivity(root, handle, state, sessionID, background, replaceSession, "")
}

// SetHookActivityForServingGeneration also requires the current, live pi
// bridge record to name servingGeneration. The authority check happens
// inside the same lock as the presence commit.
func SetHookActivityForServingGeneration(root, handle, state, sessionID string, background *bool, replaceSession bool, servingGeneration string) (Presence, error) {
	return setHookActivity(root, handle, state, sessionID, background, replaceSession, servingGeneration)
}

func currentServingGeneration(dir, expected string) error {
	data, err := os.ReadFile(filepath.Join(dir, "extensions", "pi-bridge", "bridge.liveness"))
	if err != nil {
		return ErrStaleServingGeneration
	}
	var record struct {
		Protocol          string `json:"protocol"`
		Live              bool   `json:"live"`
		SessionGeneration string `json:"session_generation"`
	}
	if json.Unmarshal(data, &record) != nil || record.Protocol != "amq:pi-bridge:v1" || !record.Live || record.SessionGeneration != expected {
		return ErrStaleServingGeneration
	}
	return nil
}

func setHookActivity(root, handle, state, sessionID string, background *bool, replaceSession bool, servingGeneration string) (Presence, error) {
	switch state {
	case "", "running", "idle":
	default:
		return Presence{}, errors.New("hook activity state must be empty, running or idle")
	}
	dir := filepath.Join(root, "agents", handle)
	var p Presence
	err := lock.WithExclusiveFileLock(filepath.Join(dir, LockName), func() error {
		if servingGeneration != "" {
			if err := currentServingGeneration(dir, servingGeneration); err != nil {
				return err
			}
		}
		data, readErr := os.ReadFile(filepath.Join(dir, "presence.json"))
		switch {
		case readErr == nil:
			if err := Decode(data, &p); os.IsNotExist(err) {
				p = Presence{Schema: 1, Handle: handle}
			} else if err != nil {
				return err
			}
		case os.IsNotExist(readErr):
			p = Presence{Schema: 1, Handle: handle}
		default:
			return readErr
		}
		if p.HookActivity != nil && p.HookActivity.SessionID != "" && !replaceSession && p.HookActivity.SessionID != sessionID {
			return nil
		}
		activity := HookActivity{State: "idle"}
		if p.HookActivity != nil {
			activity = *p.HookActivity
		}
		if background != nil {
			activity.BackgroundActive = *background
		}
		// Absent background evidence cannot prove that work ended. Preserve
		// running rather than idling the foreground during background work.
		if (state == "" || state == "idle" && background == nil) && activity.BackgroundActive {
			if state == "" {
				return nil
			}
			state = "running"
		}
		if state == "" {
			state = "idle"
		}
		activity.State = state
		activity.SessionID = sessionID
		activity.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
		p.HookActivity = &activity
		return Write(root, p)
	})
	return p, err
}

// SetStatusDeliveryRoot is SetStatus through a pinned root capability.
func SetStatusDeliveryRoot(root *fsq.DeliveryRoot, handle, status, note string) (Presence, error) {
	return UpdateDeliveryRoot(root, handle, statusChange(status, note))
}

func noteAtNow(note string, now time.Time) string {
	if note == "" {
		return ""
	}
	return now.UTC().Format(time.RFC3339Nano)
}

func statusChange(status, note string) func(*Presence) {
	return func(p *Presence) {
		if p.Note != note {
			p.NoteAt = noteAtNow(note, time.Now())
		}
		p.Status = status
		p.Note = note
	}
}

// Touch updates the LastSeen timestamp for an agent's presence.
func Touch(root, handle string) error {
	_, err := Update(root, handle, nil)
	return err
}

// TouchDeliveryRoot updates presence through a pinned root capability.
func TouchDeliveryRoot(root *fsq.DeliveryRoot, handle string) error {
	_, err := UpdateDeliveryRoot(root, handle, nil)
	return err
}

func Read(root, handle string) (Presence, error) {
	path := filepath.Join(root, "agents", handle, "presence.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return Presence{}, err
	}
	var p Presence
	if err := Decode(data, &p); err != nil {
		return Presence{}, &os.PathError{Op: "read", Path: path, Err: err}
	}
	return p, nil
}
