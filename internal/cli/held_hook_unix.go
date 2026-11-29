//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The wake alone offers and withdraws files. A main-session hook reserves a
// physical inbox entry before returning its doorbell to the harness. The
// lifecycle guard orders that reservation against withdrawal and restart.
const heldHookFile = ".held-hook.json"

type heldHookRecord struct {
	Schema          int                         `json:"schema"`
	Generation      string                      `json:"generation"`
	Session         string                      `json:"session,omitempty"`
	Host            *launch.HolderIdentity      `json:"host,omitempty"`
	Offer           map[string]wakeFileIdentity `json:"offer,omitempty"`
	PrimaryInFlight bool                        `json:"primary_in_flight,omitempty"`
	Submitted       map[string]wakeFileIdentity `json:"possibly_submitted,omitempty"`
}

func readHeldHookAt(fd int, dir *wakeAgentDir) (heldHookRecord, error) {
	path := filepath.Join(dir.path, heldHookFile)
	raw, _, exists, err := readWakeRepairMetadataAt(fd, heldHookFile, "held hook delivery", path, maxWakeMetadataFileBytes)
	if err != nil || !exists {
		return heldHookRecord{Schema: 1}, err
	}
	var r heldHookRecord
	if err := json.Unmarshal(raw, &r); err != nil || r.Schema != 1 {
		return r, fmt.Errorf("invalid held hook delivery record")
	}
	return r, nil
}

func readHeldHook(root, me string) (heldHookRecord, error) {
	if _, err := os.Lstat(filepath.Join(fsq.AgentBase(root, me), heldHookFile)); err != nil {
		return heldHookRecord{}, err
	}
	dir, err := openExistingWakeAgentDir(root, me)
	if err != nil {
		return heldHookRecord{}, err
	}
	defer func() { _ = dir.Close() }()
	var r heldHookRecord
	err = dir.withFD(func(fd int) error {
		var readErr error
		r, readErr = readHeldHookAt(fd, dir)
		return readErr
	})
	return r, err
}

func withHeldHookRecord(root, me, generation string, edit func(*heldHookRecord, *wakeAgentDir, wakeSettingsAppliedFile) (bool, error)) error {
	dir, err := openExistingWakeAgentDir(root, me)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return withWakeLifecycleGuardInDir(dir, wakeGuardOptions{noWait: true}, func(fd int) error {
		live := inspectWakeLockAt(fd, dir, root, me)
		if live.Status != wakeLockValid || !live.IdentityConfirmed || !live.Process.Running || generation == "" || live.Lock.Generation != generation {
			return fmt.Errorf("held doorbell wake generation changed")
		}
		rec, err := readHeldHookAt(fd, dir)
		if err != nil {
			return err
		}
		applied, _ := readWakeSettingsAppliedAt(fd, dir, live)
		changed, err := edit(&rec, dir, applied)
		if err != nil || !changed {
			return err
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		return writeWakeRepairMetadataAt(fd, dir, heldHookFile, "held hook delivery", data, maxWakeMetadataFileBytes)
	})
}

func (cfg *wakeConfig) offerHeldHook(cause wakeDialogHoldCause, pending map[string]os.FileInfo) error {
	// A retry charged to this hold did not type. Before an offer exists,
	// an earlier attempt with no conclusive outcome still belongs to the wake.
	previousAttempt := cfg.heldHookSession == "" && cfg.doorbell.attempts != 0
	terminalUsed := cfg.inputDelivery.pending() || cfg.inputDelivery.acceptanceUncertain ||
		cfg.doorbell.presentationConfirmed || cfg.doorbell.phase == wakeDoorbellAnnounced
	if cause.session == "" || cause.host == nil || cfg.terminalGeneration == "" ||
		cfg.settings.attended || previousAttempt || terminalUsed {
		if cfg.heldHookSession != "" {
			return cfg.finishHeldHook()
		}
		return nil
	}
	if cfg.heldHookSession != "" && cfg.heldHookSession != cause.session {
		if err := cfg.finishHeldHook(); err != nil {
			return err
		}
	}
	files := make(map[string]wakeFileIdentity, len(pending))
	for name, info := range pending {
		if info == nil {
			return nil
		}
		id, ok := captureWakeFileIdentity(info)
		if !ok {
			return nil
		}
		files[name] = id
	}
	if len(files) == 0 {
		return nil
	}
	primary := cfg.publishedChannel == wakeChannelHook && coopWaitRuns(cfg.root, cfg.me)
	err := withHeldHookRecord(cfg.root, cfg.me, cfg.terminalGeneration, func(r *heldHookRecord, _ *wakeAgentDir, _ wakeSettingsAppliedFile) (bool, error) {
		if r.Generation == cfg.terminalGeneration && r.Session == cause.session && r.Host != nil && *r.Host == *cause.host && (!primary || r.PrimaryInFlight) && maps.Equal(r.Offer, files) {
			return false, nil
		}
		r.PrimaryInFlight = r.PrimaryInFlight || primary
		for name, id := range r.Submitted {
			if files[name] == id {
				continue
			}
			current, err := heldHookFileStillPending(cfg.root, cfg.me, name, id)
			if err != nil {
				return false, err
			}
			if !current {
				delete(r.Submitted, name)
			}
		}
		r.Generation, r.Session, r.Host, r.Offer = cfg.terminalGeneration, cause.session, cause.host, files
		return true, nil
	})
	if err == nil && cfg.heldHookSession != cause.session {
		cfg.heldHookSession = cause.session
		noteWakeSettingsApplied(cfg, cfg.settingsLayers.appliedStatus(cfg.settingsObserved, cfg.machineSettingsObserved))
	}
	return err
}

// A primary waiter may have read its ordinary channel just before the offer.
func (r *heldHookRecord) reservePrimary(root, me string, includeInFlight bool) error {
	if r.Submitted == nil {
		r.Submitted = make(map[string]wakeFileIdentity)
	}
	if includeInFlight {
		// An older primary waiter can still be between reading its ordinary
		// channel and recording the ring. Its output cannot be ruled out.
		maps.Copy(r.Submitted, r.Offer)
	} else {
		// A primary waiter records before returning its ring. Once it exits,
		// only a recorded announcement can have reached the session.
		seen := coopAnnounced(fsq.AgentBase(root, me), r.Session, false)
		pending, err := coopStopPending(root, me)
		if err != nil {
			return err
		}
		for _, msg := range pending {
			if msg.File == nil {
				continue
			}
			id, ok := r.Offer[msg.File.Name()]
			at, announced := seen.ids[msg.ID]
			if ok && announced && !at.Before(msg.File.ModTime()) && matchesWakeFileIdentity(id, msg.File) {
				r.Submitted[msg.File.Name()] = id
			}
		}
	}
	r.PrimaryInFlight = false
	return nil
}

// finishHeldHook withdraws before the next scan can attempt terminal input.
// A matched file is excluded even when the hook exited after reservation.
func (cfg *wakeConfig) finishHeldHook() error {
	if err := withHeldHookRecord(cfg.root, cfg.me, cfg.terminalGeneration, func(r *heldHookRecord, _ *wakeAgentDir, _ wakeSettingsAppliedFile) (bool, error) {
		if r.PrimaryInFlight {
			if err := r.reservePrimary(cfg.root, cfg.me, cfg.heldHookSession == "" || r.Generation != cfg.terminalGeneration || coopWaitRuns(cfg.root, cfg.me)); err != nil {
				return false, err
			}
		}
		if cfg.heldHookSubmitted == nil {
			cfg.heldHookSubmitted = make(map[string]wakeFileIdentity)
		}
		for name, id := range r.Submitted {
			pending, err := heldHookFileStillPending(cfg.root, cfg.me, name, id)
			if err != nil {
				return false, err
			}
			if pending {
				cfg.heldHookSubmitted[name] = id
			} else {
				delete(r.Submitted, name)
			}
		}
		r.Offer, r.Host, r.Session = nil, nil, ""
		return true, nil
	}); err != nil {
		return err
	}
	cfg.heldHookSession = ""
	noteWakeSettingsApplied(cfg, cfg.settingsLayers.appliedStatus(cfg.settingsObserved, cfg.machineSettingsObserved))
	return nil
}

func heldHookFileStillPending(root, me, name string, id wakeFileIdentity) (bool, error) {
	if filepath.Base(name) != name || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
		return false, fmt.Errorf("invalid held doorbell filename")
	}
	st, err := os.Lstat(filepath.Join(fsq.AgentInboxNew(root, me), name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return matchesWakeFileIdentity(id, st), nil
}

// Normal ringing resumes after withdrawal, except for physical entries
// whose earlier held-hook attempt has an outstanding outcome.
func withoutSubmittedHeldMail(root, me string, pending []coopStopMessage) []coopStopMessage {
	r, err := readHeldHook(root, me)
	if err != nil {
		return nil
	}
	kept := make([]coopStopMessage, 0, len(pending))
	for _, msg := range pending {
		if msg.File == nil {
			continue
		}
		if id, ok := r.Submitted[msg.File.Name()]; ok && matchesWakeFileIdentity(id, msg.File) {
			continue
		}
		kept = append(kept, msg)
	}
	return kept
}

// Only a still-unread incarnation can have outstanding proof.
func heldHookUncertainty(root, me string) string {
	state, err := readHeldHook(root, me)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err == nil && state.PrimaryInFlight {
		// The primary waiter can publish its ordinary ring between the wake's
		// offer and the publication of that offer in the applied status.
		err = state.reservePrimary(root, me, false)
	}
	if err != nil {
		return "Cannot establish the outcome of held hook delivery for " + me + "."
	}
	for name, id := range state.Submitted {
		pending, err := heldHookFileStillPending(root, me, name, id)
		if err != nil || pending {
			return "The hook may have announced unread mail for " + me + ". Terminal delivery is suppressed for that mail. To read it: amq drain --me " + me + " --for-turn."
		}
	}
	return ""
}

// claimHeldHook is shared by Stop and the already armed waiter. A failed
// write can be uncertain, so neither hook emits output on an error.
func claimHeldHook(root, me string, wake seatWake, session string, host launch.HolderIdentity, needsOptIn bool, pending []coopStopMessage, due []string) (bool, error) {
	if !wake.live || wake.attended || session == "" || session != wake.heldSession || len(due) == 0 {
		return false, nil
	}
	var claimedIDs []string
	err := withHeldHookRecord(root, me, wake.generation, func(r *heldHookRecord, dir *wakeAgentDir, applied wakeSettingsAppliedFile) (bool, error) {
		if (needsOptIn && !applied.HeldHookOptIn) || applied.HeldSession != session || applied.Attended || !claudeBindingStillHeld() || r.Generation != wake.generation || r.Session != session || r.Host == nil || *r.Host != host {
			return false, nil
		}
		cause := wakeDialogHoldReasonInDir(dir)(time.Now())
		if cause.session != session || cause.host == nil || *cause.host != host {
			return false, nil
		}
		current, err := launch.HolderOf(host.PID)
		if err != nil || current != host {
			return false, nil
		}
		if r.Submitted == nil {
			r.Submitted = make(map[string]wakeFileIdentity)
		}
		ids := coopIDSet(due)
		files := make(map[string]os.FileInfo)
		for _, msg := range pending {
			if msg.Passive || !ids[msg.ID] || msg.File == nil {
				continue
			}
			name := msg.File.Name()
			id, ok := r.Offer[name]
			if !ok || !matchesWakeFileIdentity(id, msg.File) {
				continue
			}
			if old, ok := r.Submitted[name]; ok && old == id {
				continue
			}
			claimedIDs = append(claimedIDs, msg.ID)
			files[name] = msg.File
			r.Submitted[name] = id
		}
		if len(files) == 0 {
			return false, nil
		}
		if err := checkDoorbellFiles(fsq.AgentInboxNew(root, me), nil, files); err != nil {
			return false, err
		}
		// Publish the normal hook announcement before a possible output. A
		// withdrawal or a different waiter must not get between these writes.
		agent := fsq.AgentBase(root, me)
		seen := coopAnnounced(agent, session, false)
		state := nextCoopWaitState(seen.rang, pending, claimedIDs)
		if err := writeCoopHookState(filepath.Join(agent, coopWaitStateFile), state); err != nil {
			return false, err
		}
		return true, nil
	})
	return err == nil && len(claimedIDs) > 0, err
}

func claimMainStopMail(root, me, expected string, pending []coopStopMessage) bool {
	session, dir, ok := claudeSessionID()
	if !ok || session != expected {
		return false
	}
	_, host, ok := ancestorClaudeSession(dir, session)
	if !ok {
		return false
	}
	wake := observeSeatWake(root, me)
	settings, _ := coopWaitSettings(root, me, wakeSettingsLayers{})
	if settings.attended || coopWaitRuns(root, me) {
		return false
	}
	seen := coopAnnounced(fsq.AgentBase(root, me), session, false)
	due, _, _ := decideCoopWait(pending, seen.ids, settings.holdPolicy(), time.Now())
	claimed, _ := claimHeldHook(root, me, wake, session, host, false, pending, due)
	return claimed
}
