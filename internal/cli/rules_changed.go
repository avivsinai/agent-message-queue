package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/semver"
	"github.com/avivsinai/agent-message-queue/internal/update"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	rulesChangeStateFile   = ".rules-change.json"
	rulesChangePendingFile = ".rules-change-pending.json"
	rulesChangeLockFile    = ".rules-change.lock"
)

type rulesChangeState struct {
	Schema  int    `json:"schema"`
	Version string `json:"version"`
}

// finishUpgrade reports wake follow-up and tells live seats about the new
// rules. Notice failures do not turn a completed binary upgrade into a failed
// upgrade; the next upgrade or SessionStart retries any unrecorded seat.
func finishUpgrade(version string, changed bool) error {
	if err := reportStaleWakesAfterUpgrade(); err != nil {
		return err
	}
	if err := notifyRulesChangedAfterUpgrade(version, changed); err != nil {
		_ = writeStderr("warning: rules-change notices: %v\n", err)
	}
	return nil
}

func notifyRulesChangedAfterUpgrade(version string, changed bool) error {
	root, err := resolveUpgradeDiagnosticRoot()
	if err != nil || strings.TrimSpace(root) == "" {
		return err
	}
	version = currentRulesVersion(version)
	if version == "" {
		return nil
	}
	var errs []error
	for _, candidate := range upgradeDiagnosticRoots(root) {
		// Every candidate is in the authenticated root's own session tree.
		if err := notifyLiveSeatsRulesChanged(candidate, "", version, true, changed); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func notifyRulesChangedAtSessionStart(root, me string) {
	version := currentRulesVersion(cliVersion)
	if version == "" {
		return
	}
	if err := notifyLiveSeatsRulesChanged(root, me, version, false, false); err != nil {
		_ = writeStderr("warning: rules-change notices: %v\n", err)
	}
}

// currentRulesVersion uses the newest installed rule bundle. A development
// binary does not announce versions found in the developer's real home.
func currentRulesVersion(binaryVersion string) string {
	version := releaseRulesVersion(binaryVersion)
	if version == "" {
		return ""
	}
	for _, agent := range []string{"claude", "codex", "grok", "agy"} {
		candidate := releaseRulesVersion(installedSkillVersion(agent))
		if candidate == "" {
			continue
		}
		if cmp, ok := semver.Compare(version, candidate); ok && cmp < 0 {
			version = candidate
		}
	}
	return version
}

func releaseRulesVersion(version string) string {
	version = semver.Normalize(version)
	if version == "" || update.IsUnpublishedTestVersion(version) || strings.ContainsAny(version, "-+") {
		return ""
	}
	if _, ok := semver.Compare(version, version); !ok {
		return ""
	}
	return version
}

// notifyLiveSeatsRulesChanged sends at most one notice per seat per version.
// include names the session running SessionStart; its hook is live evidence
// even when its first presence heartbeat has not landed yet. A false
// notifyOnFirstSighting seeds a missing baseline instead of sending.
func notifyLiveSeatsRulesChanged(root, include, version string, ignoreSessionPin, notifyOnFirstSighting bool) error {
	version = releaseRulesVersion(version)
	if version == "" {
		return nil
	}
	seats, err := liveRulesChangeSeats(root, include)
	if err != nil {
		return err
	}
	var errs []error
	for _, seat := range seats {
		if err := notifyRulesChangeSeat(root, seat, version, ignoreSessionPin, notifyOnFirstSighting); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", seat, err))
		}
	}
	return errors.Join(errs...)
}

func liveRulesChangeSeats(root, include string) ([]string, error) {
	agents, err := fsq.ListAgents(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(agents)+1)
	seats := make([]string, 0, len(agents)+1)
	add := func(handle string, live bool) {
		if !live || handle == reservedHumanHandle || seen[handle] || fsq.ValidateHandle(handle) != nil {
			return
		}
		seen[handle] = true
		seats = append(seats, handle)
	}
	for _, handle := range agents {
		p, readErr := presence.Read(root, handle)
		recent := readErr == nil && recentPresence(p.LastSeen)
		add(handle, resolvePresenceSource(root, handle, recent) != "")
	}
	add(include, true)
	return seats, nil
}

// A current record needs no write. Recheck it under the seat lock after
// admission because another trigger can deliver the notice in between.
func rulesChangeStatus(root, seat, version string) (recorded, current bool, err error) {
	state, recorded, err := readRulesChangeState(root, seat)
	if err != nil || !recorded {
		return recorded, false, err
	}
	cmp, ok := semver.Compare(state.Version, version)
	if !ok {
		return true, false, fmt.Errorf("invalid rules-change record version %q in %s", state.Version, filepath.Join(fsq.AgentBase(root, seat), rulesChangeStateFile))
	}
	return true, cmp >= 0, nil
}

func notifyRulesChangeSeat(root, seat, version string, ignoreSessionPin, notifyOnFirstSighting bool) error {
	recorded, current, err := rulesChangeStatus(root, seat, version)
	if err != nil || current {
		return err
	}
	admission, err := admitZapGate(root)
	if err != nil {
		// A missing baseline can wait for resume without warning the seat.
		var paused *zapgate.Refusal
		if !recorded && !notifyOnFirstSighting && errors.As(err, &paused) {
			return nil
		}
		return err
	}
	defer admission.Release()
	return lock.WithExclusiveFileLock(filepath.Join(fsq.AgentBase(root, seat), rulesChangeLockFile), func() error {
		recorded, current, err := rulesChangeStatus(root, seat, version)
		if err != nil || current {
			return err
		}
		if !recorded && !notifyOnFirstSighting {
			pending, pendingErr := readRulesChangePending(root, seat, version)
			if pendingErr != nil {
				return pendingErr
			}
			if !pending {
				// A first sighting is a baseline, not evidence of a change.
				return writeRulesChangeState(root, seat, version)
			}
		}
		delivered := false
		sendErr := sendRulesChangeNotice(admission, root, seat, version, &delivered, ignoreSessionPin)
		if !delivered {
			var peerErr *config.SendPeerError
			if errors.As(sendErr, &peerErr) {
				if notifyOnFirstSighting {
					return writeRulesChangePending(root, seat, version)
				}
				return nil
			}
			return sendErr
		}
		// An outbox error does not undo inbox delivery. Record that delivery
		// while returning the error, so the next run does not send a duplicate.
		return errors.Join(sendErr, writeRulesChangeState(root, seat, version))
	})
}

func readRulesChangeState(root, seat string) (rulesChangeState, bool, error) {
	return readRulesChangeVersion(root, seat, rulesChangeStateFile)
}

func readRulesChangePending(root, seat, version string) (bool, error) {
	state, recorded, err := readRulesChangeVersion(root, seat, rulesChangePendingFile)
	if !recorded || err != nil {
		return false, err
	}
	cmp, ok := semver.Compare(state.Version, version)
	if !ok {
		return false, fmt.Errorf("invalid pending rules-change version %q in %s", state.Version, filepath.Join(fsq.AgentBase(root, seat), rulesChangePendingFile))
	}
	return cmp <= 0, nil
}

func readRulesChangeVersion(root, seat, name string) (rulesChangeState, bool, error) {
	path := filepath.Join(fsq.AgentBase(root, seat), name)
	data, err := fsq.ReadRegularNoFollowBounded(path, 4096)
	if errors.Is(err, os.ErrNotExist) {
		return rulesChangeState{}, false, nil
	}
	if err != nil {
		return rulesChangeState{}, false, err
	}
	var state rulesChangeState
	if err := json.Unmarshal(data, &state); err != nil {
		return rulesChangeState{}, false, fmt.Errorf("invalid rules-change record %s: %w", path, err)
	}
	if state.Schema != 1 {
		return rulesChangeState{}, false, fmt.Errorf("invalid rules-change record schema %d in %s", state.Schema, path)
	}
	return state, true, nil
}

func writeRulesChangePending(root, seat, version string) error {
	return writeRulesChangeVersion(root, seat, rulesChangePendingFile, version)
}

func writeRulesChangeState(root, seat, version string) error {
	if err := writeRulesChangeVersion(root, seat, rulesChangeStateFile, version); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(fsq.AgentBase(root, seat), rulesChangePendingFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear pending rules-change notice: %w", err)
	}
	return nil
}

func writeRulesChangeVersion(root, seat, name, version string) error {
	data, err := json.Marshal(rulesChangeState{Schema: 1, Version: version})
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(root, filepath.Join("agents", seat, name), append(data, '\n'), 0o600)
	return err
}

func sendRulesChangeNotice(admission *zapgate.Handle, root, seat, version string, delivered *bool, ignoreSessionPin bool) error {
	contextJSON, err := json.Marshal(map[string]any{"rules_version": version})
	if err != nil {
		return err
	}
	args := []string{
		"--root", root,
		"--me", seat,
		"--to", seat,
		"--allow-self",
		"--kind", format.KindStatus,
		"--notify", format.NotifyPassive,
		"--subject", "AMQ rules changed: " + version,
		"--labels", "rules-changed",
		"--context", string(contextJSON),
	}
	if ignoreSessionPin {
		// Upgrade discovered this root inside its authenticated session tree.
		args = append(args, "--ignore-session-pin")
	}
	// The self-notice and its delivery record share one root and admission.
	return planSendStep(args, nil, false, false, "", func(message outgoingMessage) error {
		message.admission = admission
		message.body = rulesChangeSteps(seatRole(root, seat), version)
		message.silent = true
		outcome, err := sendOutgoingAuthorized(message)
		if err == nil {
			*delivered = true
		}
		return errors.Join(err, outcome.OutboxErr)
	})
}

func seatRole(root, seat string) string {
	record, err := agentidentity.Read(root, seat)
	if err != nil || record.Launch == nil {
		return ""
	}
	return record.Launch.Role
}

func rulesChangeSteps(role, version string) string {
	skills := "your role skill and the amq-cli skill"
	switch role {
	case "lead", "coordinator":
		skills = "the amq-lead and amq-cli skills"
	case "builder", "coder":
		skills = "the amq-builder and amq-cli skills"
	case "reviewer":
		skills = "the amq-reviewer and amq-cli skills"
	}
	return fmt.Sprintf("AMQ %s rules changed. Re-read %s, then run amq doctor. Update any older skill and restart the agent.", version, skills)
}
