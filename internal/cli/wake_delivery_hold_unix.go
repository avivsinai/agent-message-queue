//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

// inspectWakeHolds reads the same versioned entries and closure evidence as
// the wake, plus any active pi-bridge uncertain hold derived from existing
// on-disk bridge state (bridge.liveness, doorbell/*, inbox/new, .wake.lock).
// No file is written or retired by an inspection.
func inspectWakeHolds(root, handle string, now time.Time, view wakeHoldView) wakeHoldInspection {
	var out wakeHoldInspection
	base := fsq.AgentBase(root, handle)
	_, dialogErr := os.Lstat(filepath.Join(base, wakeDialogFileName))
	hasDialog := !errors.Is(dialogErr, os.ErrNotExist)
	hasBridge := hasPiBridgeOnDisk(base)
	if !hasDialog && !hasBridge {
		return out
	}
	dir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return out
	}
	defer func() { _ = dir.Close() }()
	seat := observeSeatWake(root, handle)
	typed := seat.live && seat.channel != wakeChannelNone && seat.mode != wakeInjectModeClaudeNative && !seat.attended
	if typed && !seat.recorded {
		settings, _ := coopWaitSettings(root, handle, wakeSettingsLayers{})
		typed = !settings.attended
	}
	if hasDialog {
		entries, err := readWakeDialogEntriesInDir(dir)
		if err != nil {
			entries = []wakeDialogEntry{{readErr: err}}
		}
		if len(entries) > 0 {
			name := ""
			for _, entry := range entries {
				if entry.readErr != nil || wakeDialogMarkerHarness(entry.raw) == "" {
					if identity, err := agentidentity.Read(root, handle); err == nil {
						name = identity.Harness
					}
					break
				}
			}
			out = inspectWakeDialogEntries(entries, name, root, handle, now, view)
			if !typed {
				out.delivery = nil
			} else if out.delivery != nil && seat.channel == wakeChannelHook {
				out.delivery.Transport = "typed_fallback"
			}
			if view == recipientHoldView && out.delivery != nil && out.delivery.Harness == harness.Claude && !coopWaitRuns(root, handle) {
				out.delivery.HookDelivery = "The held doorbell cannot be delivered without typing. Read the mail now: " + wakeDrainRemedy(root, handle).String()
				if out.delivery.Event == "PermissionRequest" && (seat.mode == wakeInjectModeRaw || seat.mode == wakeInjectModePaste) && !seat.attended && seat.channel == wakeChannelTyped && terminalSupportsHeldHook(entries) {
					out.delivery.HookDelivery = "The held doorbell cannot be delivered without typing. Arm the terminal waiter with amq wake config --me " + handle + " --hook-doorbell=true and end a turn in that session."
				}
			}
		}
	}
	if hasBridge && typed {
		if ph := inspectWakePiBridgeHold(root, handle, now); ph != nil {
			if out.delivery == nil || (ph.AgeSeconds != nil && (out.delivery.AgeSeconds == nil || *ph.AgeSeconds > *out.delivery.AgeSeconds)) {
				out.delivery = ph
			}
		} else {
			out.doorbell = inspectWakePiBridgeDelivery(root, handle, now)
		}
	}
	out.startupWarning = !seat.live
	return out
}

// hasPiBridgeOnDisk reports whether any on-disk pi-bridge evidence exists
// (either bridge.liveness or a doorbell directory with asks).
func hasPiBridgeOnDisk(agentBase string) bool {
	piDir := filepath.Join(agentBase, "extensions", "pi-bridge")
	if _, err := os.Lstat(filepath.Join(piDir, "bridge.liveness")); !errors.Is(err, os.ErrNotExist) {
		return true
	}
	if _, err := os.Lstat(filepath.Join(piDir, "doorbell")); !errors.Is(err, os.ErrNotExist) {
		return true
	}
	return false
}

// inspectWakePiBridgeHold derives an active pi-bridge hold by calling the same
// readPiBridgeFacts + decidePiBridge function the wake uses over the same
// on-disk facts (R10): inbox/new, bridge.liveness, doorbell/*, and .wake.lock.
func inspectWakePiBridgeHold(root, handle string, now time.Time) *wakeDeliveryHold {
	unread, since := unreadInboxTimes(root, handle)
	if len(unread) == 0 {
		return nil
	}
	lock := inspectWakeLock(canonicalWakeRoot(root), handle)
	owner := lock.Lock.Owner
	facts := readPiBridgeFacts(root, handle, isPiIdentitySeat(root, handle), "", nil, owner, nil, now)
	if ask := facts.CohortAsk; ask != nil {
		doorbellDir := filepath.Join(fsq.AgentBase(root, handle), "extensions", "pi-bridge", "doorbell")
		ids, _ := readWakePiBridgeCohort(doorbellDir, ask.AttemptID)
		var oldest time.Time
		for _, id := range ids {
			if at, ok := unread[id]; ok && (oldest.IsZero() || at.Before(oldest)) {
				oldest = at
			}
		}
		if oldest.IsZero() {
			// Keep independent process and heartbeat evidence. Only an ask
			// for this unread mail can explain an attempt-specific hold.
			facts.CohortAsk = nil
		} else {
			since = oldest
		}
	}
	dec := decidePiBridge(facts)
	held := false
	switch dec.action {
	case piBridgeActionUncertainHold, piBridgeActionRetryBusy:
		held = true
	case piBridgeActionWithdrawAsk:
		held = facts.ProcessStatus == piBridgeProcessAlive
	case piBridgeActionRetireLostClaim:
		held = facts.ProcessStatus == piBridgeProcessAlive
	}
	if !held {
		return nil
	}
	detail := ""
	if facts.CohortAsk != nil {
		detail = facts.CohortAsk.DecisionDetail
	}
	text := piBridgeHoldTextFor(handle, dec.branch, detail, facts, owner, wakeOwnerProcessAlive(owner))
	h := wakeDeliveryHold{
		Transport: "pi_bridge", Harness: harness.Pi, Kind: "pi_bridge", Source: "bridge", Certainty: "open",
		Event: "bridge_uncertain", Cause: text.cause, Release: text.release, Remedy: text.remedy,
	}
	switch dec.branch {
	case "bridge_not_ready":
		h.Event = "bridge_not_ready"
	case "bridge_busy":
		h.Event = "bridge_busy"
	case "owner_proof_failed":
		h.Event = "bridge_owner_mismatch"
	}
	if !since.IsZero() && !since.After(now.Add(wakeDialogRecheck)) {
		age := max(int64(now.Sub(since).Seconds()), 0)
		h.AgeSeconds = &age
		h.OpenedAt = since.UTC().Format(time.RFC3339Nano)
	}
	return &h
}

func inspectOpsPiBridgeDelivery(root, handle string, now time.Time) *wakeDoorbellDelivery {
	if hold := inspectWakePiBridgeHold(root, handle, now); hold != nil {
		return &wakeDoorbellDelivery{
			State:      "held",
			Event:      hold.Event,
			ObservedAt: hold.OpenedAt,
			AgeSource:  "oldest_unread",
			AgeSeconds: hold.AgeSeconds,
			Summary:    hold.Cause + "; " + hold.Remedy,
			Inspect:    "amq wake check --me " + handle,
		}
	}
	return inspectWakePiBridgeDelivery(root, handle, now)
}

// inspectWakePiBridgeDelivery reports positive, generation-bound pi-bridge
// delivery evidence without weakening uncertain holds. A stale heartbeat,
// displaced generation, failed owner proof, dropped follow-up, or unrelated
// cohort never produces a positive indication.
func inspectWakePiBridgeDelivery(root, handle string, now time.Time) *wakeDoorbellDelivery {
	lock := inspectWakeLock(canonicalWakeRoot(root), handle)
	owner := lock.Lock.Owner
	live := inspectWakePiBridgeLiveness(root, handle, now)
	if live.State != piBridgeLivenessLive {
		return nil
	}
	proc := piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart}
	if status, _ := inspectPiBridgeProcessAlive(proc); status != piBridgeProcessAlive {
		return nil
	}
	if owner != nil && piBridgeOwnerProofCheck(proc, owner) != nil {
		return nil
	}
	doorbellDir := filepath.Join(fsq.AgentBase(root, handle), "extensions", "pi-bridge", "doorbell")
	entries, err := os.ReadDir(doorbellDir)
	if err != nil {
		return nil
	}
	inspectCmd := "amq wake check --me " + handle
	unread, _ := unreadInboxTimes(root, handle)
	cohortOldestUnread := func(attemptID string) (time.Time, bool) {
		ids, err := readWakePiBridgeCohort(doorbellDir, attemptID)
		if err != nil || len(ids) == 0 {
			return time.Time{}, false
		}
		var oldest time.Time
		for _, id := range ids {
			if at, ok := unread[id]; ok && (oldest.IsZero() || at.Before(oldest)) {
				oldest = at
			}
		}
		return oldest, !oldest.IsZero()
	}
	pendingClaim := func(attemptID string, reaffirmedQueued bool) (*piBridgeAskSnapshot, time.Time, bool) {
		req := readWakePiBridgeRequest(doorbellDir, attemptID)
		if req.Attempt != attemptID || req.Generation != live.Generation || req.PID != live.PID || piBridgeClaimSuperseded(req, live) {
			return nil, time.Time{}, false
		}
		snap := readPiBridgeAskSnapshot(doorbellDir, attemptID, now)
		if snap.Decision != "claimed" || snap.HasResult || (!reaffirmedQueued && snap.ClaimLost) {
			return nil, time.Time{}, false
		}
		oldest, ok := cohortOldestUnread(attemptID)
		if !ok {
			return nil, time.Time{}, false
		}
		return snap, oldest, true
	}
	if len(unread) > 0 {
		if live.QueuedDoorbell != nil {
			if _, _, ok := pendingClaim(live.QueuedDoorbell.Attempt, true); ok {
				age := max(int64(now.Sub(live.QueuedDoorbell.EnqueuedAt).Seconds()), 0)
				return &wakeDoorbellDelivery{
					State:      "queued",
					AttemptID:  live.QueuedDoorbell.Attempt,
					Generation: live.Generation,
					ObservedAt: live.QueuedDoorbell.EnqueuedAt.UTC().Format(time.RFC3339Nano),
					AgeSource:  "enqueued",
					AgeSeconds: &age,
					Summary:    "queued behind current turn",
					Inspect:    inspectCmd,
				}
			}
		}
		var newestClaim *piBridgeAskSnapshot
		var newestClaimOldest time.Time
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".json") ||
				strings.HasSuffix(name, ".decision.json") ||
				strings.HasSuffix(name, ".result.json") ||
				strings.HasSuffix(name, ".cohort.json") ||
				strings.HasSuffix(name, ".turn.json") {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if !wakePiBridgeAttemptShape(id) {
				continue
			}
			snap, oldest, ok := pendingClaim(id, false)
			if !ok {
				continue
			}
			if newestClaim == nil || newerPiBridgeAttempt(id, newestClaim.AttemptID) {
				newestClaim = snap
				newestClaimOldest = oldest
			}
		}
		if newestClaim != nil {
			d := &wakeDoorbellDelivery{
				State:      "claimed",
				AttemptID:  newestClaim.AttemptID,
				Generation: live.Generation,
				Summary:    "claimed, start unobserved",
				Inspect:    inspectCmd,
			}
			if !newestClaimOldest.IsZero() && !newestClaimOldest.After(now.Add(wakeDialogRecheck)) {
				age := max(int64(now.Sub(newestClaimOldest).Seconds()), 0)
				d.ObservedAt = newestClaimOldest.UTC().Format(time.RFC3339Nano)
				d.AgeSource = "oldest_unread"
				d.AgeSeconds = &age
			}
			return d
		}
	}
	var runningTurn *wakePiBridgeTurnState
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".turn.json") {
			continue
		}
		turn, err := readWakePiBridgeTurnFile(filepath.Join(doorbellDir, name))
		if err != nil || turn == nil || turn.Phase != "running" {
			continue
		}
		if turn.Generation != live.Generation || turn.PID != live.PID || !now.Before(turn.UpdatedAt.Add(wakePiBridgeAskHold)) {
			continue
		}
		if req := readWakePiBridgeRequest(doorbellDir, turn.Attempt); req.Attempt != "" && piBridgeClaimSuperseded(req, live) {
			continue
		}
		if runningTurn == nil || turn.UpdatedAt.After(runningTurn.UpdatedAt) ||
			(turn.UpdatedAt.Equal(runningTurn.UpdatedAt) && newerPiBridgeAttempt(turn.Attempt, runningTurn.Attempt)) {
			runningTurn = turn
		}
	}
	if runningTurn != nil {
		d := &wakeDoorbellDelivery{
			State:      "turn_running",
			AttemptID:  runningTurn.Attempt,
			Generation: live.Generation,
			Summary:    "doorbell turn running",
			Inspect:    inspectCmd,
		}
		observed, ok := readWakePiBridgeAcceptedAt(doorbellDir, runningTurn.Attempt, now)
		if ok {
			d.AgeSource = "started"
		} else {
			observed = runningTurn.UpdatedAt
			if observed.After(now.Add(wakeDialogRecheck)) {
				return d
			}
			d.AgeSource = "turn_updated"
		}
		age := max(int64(now.Sub(observed).Seconds()), 0)
		d.ObservedAt = observed.UTC().Format(time.RFC3339Nano)
		d.AgeSeconds = &age
		return d
	}
	return nil
}

func unreadInboxTimes(root, handle string) (map[string]time.Time, time.Time) {
	entries, err := os.ReadDir(fsq.AgentInboxNew(root, handle))
	if err != nil {
		return nil, time.Time{}
	}
	times := make(map[string]time.Time)
	var oldest time.Time
	for _, entry := range entries {
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		at := info.ModTime()
		times[strings.TrimSuffix(entry.Name(), ".md")] = at
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	return times, oldest
}

// A handle and a version alone do not establish that a prompt belongs to a
// terminal that supports the opt-in. Match the marker to its live host record.
func terminalSupportsHeldHook(entries []wakeDialogEntry) bool {
	for _, e := range entries {
		var marker wakeDialogMarker
		if e.readErr != nil || json.Unmarshal(e.raw, &marker) != nil || marker.Host == nil || marker.SessionID == "" {
			continue
		}
		holder, err := launch.HolderOf(marker.Host.PID)
		if err != nil || holder != *marker.Host {
			continue
		}
		record, err := readClaudeSessionRecord(claudeConfigDir(), holder.PID)
		if err != nil || record.SessionID != marker.SessionID {
			continue
		}
		support, ok := harness.ClaudeRewakeEntrypoints[record.Entrypoint]
		cmp, valid := semver.Compare(support.MinVersion, record.Version)
		if ok && support.OptIn && valid && cmp <= 0 {
			return true
		}
	}
	return false
}

// inspectWakeDialogEntries reduces the canonical marker set to its oldest
// hold, while retaining the independent Startup projection for old clients.
func inspectWakeDialogEntries(entries []wakeDialogEntry, name, root, handle string, now time.Time, view wakeHoldView) wakeHoldInspection {
	var out wakeHoldInspection
	evidence := newWakeDialogEvidence(name)
	evidence.view = view
	read := newClaudeTranscriptReader()
	for _, entry := range entries {
		state, _ := evidence.entryState(entry, now, read, func(int) bool { return true })
		if state == wakeDialogClosed {
			continue
		}
		var m wakeDialogMarker
		valid := entry.readErr == nil && json.Unmarshal(entry.raw, &m) == nil && m.Schema == 1
		var since time.Time
		if entry.info != nil {
			since = entry.info.ModTime()
		}
		if valid && m.Event == wakeDialogStartupEvent && dialogguard.Name(m.Harness) == "" {
			m.Harness = name
		}
		if valid && m.Event == wakeDialogStartupEvent {
			out.startup = describeWakeStartupHold(root, handle, m, since, now)
			out.startup.Kind = m.Kind
		}
		if !valid {
			m = wakeDialogMarker{Harness: name}
			state = wakeDialogUnknown
		}
		h := describeDeliveryHold(m, state, since, now, root, handle)
		if m.Event == wakeDialogStartupEvent && out.startup != nil {
			h.Release = out.startup.Release
			if out.startup.Remedy != "" {
				h.Remedy = out.startup.Remedy
			}
		}
		if out.delivery == nil || (h.AgeSeconds != nil && (out.delivery.AgeSeconds == nil || *h.AgeSeconds > *out.delivery.AgeSeconds)) {
			out.delivery = &h
		}
	}
	return out
}

func describeDeliveryHold(m wakeDialogMarker, state wakeDialogState, since, now time.Time, root, handle string) wakeDeliveryHold {
	name := dialogguard.Name(m.Harness)
	if name == "" && (m.Event == "PermissionRequest" || m.Event == "PreToolUse") {
		name = harness.Claude
	}
	if name == "" {
		name = "unknown"
	}
	h := wakeDeliveryHold{Transport: "typed", Harness: name, Event: dialogguard.Name(m.Event), Tool: dialogguard.Name(m.Tool), Source: "main", Certainty: "open"}
	if m.AgentID != "" {
		h.Source = "child"
		h.AgentID = dialogguard.Name(m.AgentID)
	}
	if state == wakeDialogUnknown {
		h.Certainty = "unconfirmed"
	}
	if !since.IsZero() && !since.After(now.Add(wakeDialogRecheck)) {
		age := max(int64(now.Sub(since).Seconds()), 0)
		h.AgeSeconds = &age
		h.OpenedAt = since.UTC().Format(time.RFC3339Nano)
	}
	h.Kind, h.Cause, h.Release = deliveryHoldCause(m)
	if h.Harness == harness.Agy || h.Harness == harness.Grok || h.Harness == harness.Pi {
		h.Release += " For this harness the wake also releases the marker after ten minutes."
	}
	if h.Harness == harness.Codex && m.Event == "PermissionRequest" {
		h.Release += " To release it by hand, in a terminal with no AMQ session: " + newWakeRemedy("amq", "wake", "dialog", "--root", root, "--me", handle, "close").String() + " </dev/null"
	}
	if h.Kind == "unknown" {
		h.Source = "unknown"
		h.Certainty = "unconfirmed"
	}
	action := "Check the seat's terminal and resolve any pending prompt."
	switch review, stalledSince := codexSelfReview(m, now); {
	case review.quiet():
		h.Cause += ", which Codex is set to review itself"
		action = "Codex is set to review this request itself."
	case review == codexReviewStalled:
		action = codexReviewStalledText(stalledSince, now)
	}
	if name == harness.Claude && m.Event == "PermissionRequest" && m.AgentID != "" {
		action = "A subagent of this session waits for a permission that may not be shown. In that session, stop the subagent or answer its request."
	}
	h.Remedy = action + " To read the mail now: " + wakeDrainRemedy(root, handle).String()
	return h
}

func deliveryHoldCause(m wakeDialogMarker) (kind, cause, release string) {
	tool := dialogguard.Bracket(m.Tool)
	switch {
	case m.Event == wakeDialogStartupEvent:
		screen := "a startup screen (harness unknown)"
		if name := dialogguard.Name(m.Harness); name != "" {
			screen = "the " + name + " startup screen"
		}
		return "startup", screen + dialogguard.Bracket(m.Kind), "Complete startup in the original session."
	case (m.Harness == "" || m.Harness == harness.Claude) && m.Event == "PermissionRequest":
		if m.AgentID != "" {
			return "permission", "a permission request of a subagent" + tool, "The subagent stopping, its own transcript proving the request ended, or the session ending releases this hold."
		}
		return "permission", "a permission request" + tool, "The main session's next prompt or stop, its own transcript proving the request ended, or the session ending releases this hold."
	case (m.Harness == "" || m.Harness == harness.Claude) && m.Event == "PreToolUse":
		return "tool_dialog", "a Claude Code dialog" + tool, "The matching tool result, the owning turn or subagent stopping, or the session ending releases this hold."
	case m.Harness == harness.Codex && m.Event == "PermissionRequest" && m.Host == nil:
		return "permission", "a Codex permission request" + tool, "Any Codex, Claude Code or Cursor stop, prompt or session event in this seat, or a launch of another harness in this seat, releases this hold."
	case m.Harness == harness.Codex && m.Event == "PermissionRequest":
		return "permission", "a Codex permission request" + tool, "The same Codex session stopping, being interrupted, taking its next prompt or ending, a Codex start or resume in this seat, the exit of the Codex process that asked, or a launch of another harness in this seat releases this hold."
	case m.Harness == harness.Cursor && m.Event == "preToolUse":
		return "turn", "a Cursor tool turn" + tool, "The matching turn stopping or the session ending or starting releases this hold."
	case m.Harness == harness.Agy && agyTurnMarker(m):
		return "turn", "an Antigravity working turn", "The harness reporting done or idle, or exiting, releases this hold."
	case m.Harness == harness.Agy && (m.Kind == "permission" || m.Kind == "auth"):
		return m.Kind, "an Antigravity " + m.Kind + " prompt", "The harness reporting done or idle, or exiting, releases this hold."
	case m.Harness == harness.Grok && m.Event == osc7501DialogEvent && slices.Contains(grokStatus.holds, m.Kind):
		return m.Kind, "a Grok " + m.Kind + " prompt", "The harness reporting that the prompt closed (working, done, idle, error or clear), or exiting, releases this hold."
	case m.Harness == harness.Pi && m.Event == "project_trust":
		return "project_trust", "a pi project trust prompt", "The pi session starting or shutting down releases this hold."
	case m.Harness == harness.Pi && m.Event == "ui_prompt":
		return "ui_prompt", "a pi extension prompt" + dialogguard.Bracket(m.Kind), "The extension prompt returning or the pi session starting or shutting down releases this hold."
	default:
		return "unknown", "an unconfirmed harness dialog", "The guard must report the dialog closed or the wake must obtain evidence that it ended."
	}
}
