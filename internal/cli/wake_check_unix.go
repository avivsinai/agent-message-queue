//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

type wakeCheckResult struct {
	Schema                   int    `json:"schema"`
	Agent                    string `json:"agent"`
	Root                     string `json:"root"`
	CanStartHere             bool   `json:"can_start_here"`
	StartMode                string `json:"start_mode"`
	StartReason              string `json:"start_reason,omitempty"`
	LiveWake                 bool   `json:"live_wake"`
	StartedAt                string `json:"started_at,omitempty"`
	BaselineAt               string `json:"baseline_at,omitempty"`
	InputGuard               string `json:"input_guard"`
	InputReadFact            string `json:"input_read_fact"`
	DraftSensor              string `json:"draft_sensor,omitempty"`
	InputHold                string `json:"input_hold,omitempty"`
	InputHoldUntil           string `json:"input_hold_until,omitempty"`
	Attended                 bool   `json:"attended"`
	WakeStatus               string `json:"wake_status"`
	HealthStatus             string `json:"health_status,omitempty"`
	HealthDetail             string `json:"health_detail,omitempty"`
	WakePID                  int    `json:"wake_pid,omitempty"`
	WakeMode                 string `json:"wake_mode,omitempty"`
	OwnerBound               bool   `json:"owner_bound"`
	WakeGeneration           string `json:"wake_generation,omitempty"`
	WakeTargetDigest         string `json:"wake_target_digest,omitempty"`
	RunningImagePath         string `json:"running_image_path"`
	RunningVersion           string `json:"running_version"`
	CurrentImagePath         string `json:"current_image_path"`
	CurrentVersion           string `json:"current_version"`
	ImageStatus              string `json:"image_status"`
	CanRepairInjectVia       bool   `json:"can_repair_inject_via"`
	RepairReason             string `json:"repair_reason,omitempty"`
	RestartCapability        string `json:"restart_capability"`
	OperatorTerminalRequired bool   `json:"operator_terminal_required"`
	NextAction               string `json:"next_action"`
	// StartupHold describes a Startup marker that currently holds wake input.
	StartupHold      *wakeStartupHoldStatus `json:"startup_hold,omitempty"`
	HookUncertainty  string                 `json:"hook_delivery_uncertain,omitempty"`
	DeliveryHold     *wakeDeliveryHold      `json:"delivery_hold,omitempty"`
	DoorbellDelivery *wakeDoorbellDelivery  `json:"doorbell_delivery,omitempty"`

	SeatLocation *wakeSeatLocation `json:"seat_location,omitempty"`

	// Doorbell is absent with no live wake.
	Doorbell   wakeChannel `json:"doorbell,omitempty"`
	WaiterLive bool        `json:"waiter_live"`
}

type wakeStartCapability struct {
	CanStart bool
	Mode     string
	Reason   string
}

func wakeCheckStartReason(start wakeStartCapability) (*string, *string) {
	if start.CanStart {
		return nil, nil
	}
	reason := wakeReasonOwningTerminalRequired
	if start.Mode == wakeInjectModeNone {
		reason = wakeReasonFullStrengthUnavailable
	}
	return &reason, wakeCheckOptionalString(start.Reason)
}

type wakeCheckMetadataFingerprint struct {
	Exists   bool
	Identity wakeFileIdentity
	Digest   string
}

type wakeCheckObservation struct {
	Inspection  wakeLockInspection
	Target      wakeCheckMetadataFingerprint
	Floor       wakeCheckMetadataFingerprint
	Repair      wakeRepairAssessment
	SelfUpgrade wakeCheckSelfUpgradeObservation
	// BaselineAt is the mtime of this generation's prepared marker. It is
	// outside the stability comparison.
	BaselineAt     string
	InputGuard     string
	DraftSensor    string
	InputHold      string
	InputHoldUntil string
	Attended       bool
	Doorbell       wakeChannel
}

type wakeCheckSnapshot struct {
	OpsLock  *opsWakeLock
	Decision wakeCheckDecision
}

func runWakeCheck(args []string) error {
	fs := flag.NewFlagSet("wake check", flag.ContinueOnError)
	common := addCommonFlags(fs)
	jsonSchema := addJSONSchemaFlag(fs)
	locateSeat := fs.Bool("locate-seat", false, "Verify the managed terminal pane for this seat using live inventory")
	sessionFlag := fs.String("session", "", "Target session under the resolved base root")
	usage := usageWithFlags(
		fs,
		"amq wake check --me <agent> [--session <name>] [options]",
		"Inspect wake start and restart capability without mutation.",
		"",
		"Reports whether this process can start a full-strength terminal wake,",
		"whether an existing wake is live or repairable, the running and current",
		"AMQ images, and the exact non-destructive next action.",
		"",
		"Only restart_capability=agent_safe authorizes an agent-side action.",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := validateJSONSchemaFlag(fs, common.JSON, *jsonSchema); err != nil {
		return err
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	root, routed, err := resolveMailboxRoot(common, *sessionFlag)
	if err != nil {
		return err
	}
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}
	if err := validateWakeLockAgent(root, me); err != nil {
		return fmt.Errorf("inspect wake for %s: %w", me, err)
	}

	decision := inspectWakeCheckDecision(root, me)
	if decision.Action.ReasonCode == wakeReasonOwningTerminalRequired {
		base, session := decision.Root, ""
		if parent := classifyRoot(decision.Root); parent != "" {
			base, session = parent, sessionName(decision.Root)
		}
		if hint := launch.ReadExternalMailboxes(base).ClaudeJoinHint(session, me); hint != "" {
			// The inspection has already captured the v1 next_action.
			decision.legacyActionMessage += "." + hint
			decision.Action.Message += "." + hint
		}
	}
	holds := inspectWakeHolds(root, me, time.Now(), recipientHoldView)
	if holds.doorbell != nil && *sessionFlag != "" {
		holds.doorbell.Inspect = "amq wake check --me " + me + " --session " + *sessionFlag
	}
	uncertainty := heldHookUncertainty(root, me)
	var location *wakeSeatLocation
	if *locateSeat {
		session := *sessionFlag
		if session == "" {
			session = resolveSessionNameForDisplay(root)
		}
		location = &wakeSeatLocation{
			Session: session, Agent: me,
			DeliveryHoldReported: holds.delivery != nil,
			SeatLocation:         inspectSeatLocation(root, me, routed),
		}
	}
	if common.JSON && *jsonSchema == wakeCheckSchemaV2 {
		result := renderWakeCheckV2(decision)
		result.StartupHold, result.DeliveryHold, result.HookUncertainty = holds.startup, holds.delivery, uncertainty
		result.DoorbellDelivery = holds.doorbell
		result.SeatLocation = location
		return writeJSON(os.Stdout, result)
	}
	result := renderWakeCheckV1(decision)
	result.StartupHold, result.DeliveryHold, result.HookUncertainty = holds.startup, holds.delivery, uncertainty
	result.DoorbellDelivery = holds.doorbell
	result.SeatLocation = location
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	return writeWakeCheckText(result)
}

func inspectSeatLocation(root, handle string, routed bool) launch.SeatLocation {
	id, err := snapshotMailboxDeliveryRoot(root, routed, false)
	if err != nil {
		return launch.SeatLocation{Status: "unknown", Reason: err.Error()}
	}
	pinned, err := fsq.OpenDeliveryRoot(root, id)
	if err != nil {
		return launch.SeatLocation{Status: "unknown", Reason: err.Error()}
	}
	defer func() { _ = pinned.Close() }()
	return launch.LocateSeat(pinned, handle, launchBackends())
}

func inspectWakeCheckDecision(root, me string) wakeCheckDecision {
	return inspectWakeCheckDecisionContext(context.Background(), root, me)
}

func inspectWakeCheckDecisionContext(ctx context.Context, root, me string) wakeCheckDecision {
	return inspectWakeCheckSnapshotContext(ctx, root, me).Decision
}

func inspectWakeCheckSnapshot(root, me string) wakeCheckSnapshot {
	return inspectWakeCheckSnapshotContext(context.Background(), root, me)
}

func inspectWakeCheckSnapshotContext(ctx context.Context, root, me string) wakeCheckSnapshot {
	root = canonicalWakeRoot(root)
	first, firstErr := observeWakeCheck(root, me)
	if firstErr != nil {
		return wakeCheckObservationFailureSnapshot(root, me, first, firstErr)
	}
	second, secondErr := observeWakeCheck(root, me)
	if secondErr != nil || !sameWakeCheckObservation(first, second) {
		return wakeCheckObservationFailureSnapshot(root, me, second, secondErr)
	}
	opsLock := opsWakeLockFromWakeCheckObservation(root, me, second)
	snapshot := wakeCheckSnapshot{
		OpsLock:  opsLock,
		Decision: buildWakeCheckDecision(root, me, second.Inspection, opsLock, true),
	}
	snapshot.Decision.SelfUpgrade = wakeCheckSelfUpgradeDecisionFromObservation(second.SelfUpgrade)
	snapshot.Decision.Wake.WaiterLive = coopWaitRuns(root, me)
	snapshot.Decision.Wake.BaselineAt = wakeCheckOptionalString(second.BaselineAt)
	if snapshot.Decision.Wake.Live {
		snapshot.Decision.Wake.InputGuard = second.InputGuard
		snapshot.Decision.Wake.DraftSensor = second.DraftSensor
		snapshot.Decision.Wake.InputHold = second.InputHold
		snapshot.Decision.Wake.InputHoldUntil = second.InputHoldUntil
		snapshot.Decision.Wake.Attended = second.Attended
		snapshot.Decision.Wake.Doorbell = second.Doorbell
		applyWakeCheckHealth(&snapshot.Decision, probeWakeHealthPlatformContext(ctx, root, me, second.Inspection))
	}
	// Image and loop probing can take time. Re-observe afterwards so a PID
	// reuse or lock generation change cannot inherit either conclusion.
	third, thirdErr := observeWakeCheck(root, me)
	if thirdErr != nil || !sameWakeCheckObservation(second, third) {
		return wakeCheckObservationFailureSnapshot(root, me, third, thirdErr)
	}
	return snapshot
}

func observeWakeCheck(root, me string) (wakeCheckObservation, error) {
	var observation wakeCheckObservation
	agentPath := fsq.AgentBase(root, me)
	if _, err := os.Lstat(agentPath); err != nil {
		if os.IsNotExist(err) {
			observation.Inspection = inspectWakeLock(root, me)
			return observation, nil
		}
		return observation, fmt.Errorf("stat wake agent directory: %w", err)
	}

	agentDir, err := openWakeDirectory(agentPath, "wake agent directory")
	if err != nil {
		return observation, err
	}
	defer func() { _ = agentDir.Close() }()

	err = agentDir.withFD(func(dirfd int) error {
		observation.Inspection = inspectWakeLockAt(dirfd, agentDir, root, me)
		observation.SelfUpgrade = observeWakeCheckSelfUpgradeAt(
			dirfd,
			agentDir,
			observation.Inspection,
		)
		applied, _ := readWakeSettingsAppliedAt(dirfd, agentDir, observation.Inspection)
		observation.InputGuard = applied.InputGuard
		observation.DraftSensor = applied.DraftSensor
		observation.Attended = applied.Attended
		observation.Doorbell = publishedWakeChannel(applied.Doorbell, observation.Inspection.Lock.WakeMode)
		if observation.Inspection.Status == wakeLockValid && observation.Inspection.IdentityConfirmed {
			data, _, exists, readErr := readWakeRepairMetadataAt(dirfd, "presence.json", "wake presence", filepath.Join(agentPath, "presence.json"), maxWakeMetadataFileBytes)
			var recorded presence.Presence
			if readErr == nil && exists && presence.Decode(data, &recorded) == nil {
				kind, until := activeWakeInputHold(recorded.InputHold, recorded.InputHoldUntil, time.Now())
				observation.InputHold = kind
				if kind != "" {
					observation.InputHoldUntil = until.Format(time.RFC3339Nano)
				}
			}
		}
		observation.BaselineAt = observeWakeCheckBaselineAt(dirfd, agentDir, observation.Inspection)
		var boundSelectionErr error
		observation.Repair = assessWakeRepair(
			root,
			me,
			observation.Inspection,
			func() (wakeTarget, bool, error) {
				selection, err := readWakeStateSelectionForInspectionAt(
					dirfd, agentDir, root, me, observation.Inspection,
				)
				fingerprintErr := recordWakeCheckSelectionTarget(&observation, selection)
				if fingerprintErr != nil {
					return selection.Target, selection.TargetPresent, fingerprintErr
				}
				if isWakeStateBoundInconclusive(err) {
					boundSelectionErr = err
				}
				return selection.Target, selection.TargetPresent, err
			},
			func(target wakeTarget) error {
				snapshot, exists, err := readWakeRepairFloorSnapshotAt(dirfd, agentDir)
				observation.Floor.Exists = exists
				if err != nil {
					return err
				}
				if !exists {
					return fmt.Errorf("wake repair floor is missing")
				}
				fingerprint, err := newWakeCheckMetadataFingerprint(exists, snapshot.Raw, snapshot.FileInfo)
				if err != nil {
					return err
				}
				observation.Floor = fingerprint
				if err := validateWakeRepairFloor(
					snapshot.Floor,
					root,
					me,
					observation.Inspection.Lock,
					target,
				); err != nil {
					return err
				}
				return validateWakeRepairFloorCurrentBoot(snapshot.Floor)
			},
		)
		if boundSelectionErr != nil {
			return boundSelectionErr
		}
		confirmed := inspectWakeLockAt(dirfd, agentDir, root, me)
		// Catch a lock change that reverts before the outer observation comparison.
		if !sameWakeCheckInspection(observation.Inspection, confirmed) {
			return fmt.Errorf("wake state changed during inspection")
		}
		return nil
	})
	if err != nil {
		return observation, err
	}
	if err := validateCanonicalWakeAgentDir(agentDir); err != nil {
		return observation, err
	}
	return observation, nil
}

// observeWakeCheckBaselineAt reports when the wake published its prepared
// marker. The wake publishes it after its startup baseline snapshot, so mail
// created later is not in the --baseline-existing cohort. A missing,
// unreadable, or other-generation marker reports nothing.
func observeWakeCheckBaselineAt(dirfd int, agentDir *wakeAgentDir, inspection wakeLockInspection) string {
	if !inspection.Exists || inspection.Lock.Generation == "" {
		return ""
	}
	snapshot, exists, err := readWakeGenerationFileSnapshotAt(
		dirfd,
		agentDir,
		wakePreparedFileName,
		"wake prepared marker",
	)
	if err != nil || !exists || snapshot.FileInfo == nil ||
		snapshot.Marker.Generation != inspection.Lock.Generation {
		return ""
	}
	return snapshot.FileInfo.ModTime().UTC().Format(time.RFC3339Nano)
}

func recordWakeCheckSelectionTarget(observation *wakeCheckObservation, selection wakeStateReadSelection) error {
	observation.Target.Exists = selection.TargetPresent
	if !selection.TargetPresent {
		return nil
	}
	// Keep the public observation bound to legacy authority. Shadow-state
	// replacement must not create diagnostic or retry drift in P2a.
	fingerprint, err := newWakeCheckMetadataFingerprint(
		selection.legacy.TargetPresent,
		selection.legacy.Target.Raw,
		selection.legacy.Target.FileInfo,
	)
	if err != nil {
		return err
	}
	observation.Target = fingerprint
	return nil
}

func newWakeCheckMetadataFingerprint(
	exists bool,
	raw []byte,
	info os.FileInfo,
) (wakeCheckMetadataFingerprint, error) {
	fingerprint := wakeCheckMetadataFingerprint{Exists: exists}
	if !exists {
		return fingerprint, nil
	}
	identity, ok := captureWakeFileIdentity(info)
	if !ok {
		return fingerprint, fmt.Errorf("capture wake metadata file identity")
	}
	fingerprint.Identity = identity
	fingerprint.Digest = wakeMetadataDigest(raw)
	return fingerprint, nil
}

func sameWakeCheckObservation(first, second wakeCheckObservation) bool {
	return sameWakeCheckInspection(first.Inspection, second.Inspection) &&
		first.Target == second.Target &&
		first.Floor == second.Floor &&
		first.Repair == second.Repair &&
		sameWakeCheckSelfUpgradeObservation(first.SelfUpgrade, second.SelfUpgrade)
}

func opsWakeLockFromWakeCheckObservation(
	root, me string,
	observation wakeCheckObservation,
) *opsWakeLock {
	inspection := observation.Inspection
	status := string(inspection.Status)
	if !inspection.Exists {
		status = string(wakeLockMissing)
	}
	lockPath := inspection.LockPath
	if lockPath == "" {
		lockPath = filepath.Join(fsq.AgentBase(root, me), wakeLockFileName)
	}
	opsLock := &opsWakeLock{
		Status:          status,
		Agent:           me,
		Root:            canonicalWakeRoot(root),
		Lock:            lockPath,
		PID:             inspection.PID,
		TTY:             strings.TrimSpace(inspection.Lock.TTY),
		Started:         strings.TrimSpace(inspection.Lock.Started),
		Reason:          inspection.Reason,
		TargetPresent:   observation.Repair.TargetPresent,
		TargetReason:    observation.Repair.TargetReason,
		RepairAvailable: observation.Repair.RepairAvailable,
		RepairReason:    observation.Repair.RepairReason,
		Repair:          observation.Repair.Repair,
		CurrentTerminal: doctorWakeLockOnCurrentTerminal(inspection),
	}
	if opsLock.TargetPresent {
		opsLock.Target = wakeTargetPath(root, me)
	}
	if isLiveRawOrphan(inspection) {
		opsLock.Status = "live-raw-orphan"
		opsLock.Reason = "live raw wake orphan; stop the owning terminal or launchd supervisor"
	}
	return opsLock
}

func unstableWakeCheckDecision(root, me string, inspection wakeLockInspection) wakeCheckDecision {
	// Unstable state cannot authorize an image conclusion, and probing again
	// would widen the observation window after instability is already known.
	// Nor can it prove a live wake, so the wake is unverified and not live
	// whatever the carried lock inspection says.
	decision := buildWakeCheckDecision(root, me, inspection, nil, false)
	detail := "wake state changed during inspection"
	reason := wakeRepairReasonExactEvidenceMissing
	decision.Wake.Status = string(wakeLockUnverified)
	decision.Wake.Live = false
	decision.Repair.InjectViaAvailable = false
	decision.Repair.ReasonCode = &reason
	decision.Repair.Detail = &detail
	decision.Repair.legacyReason = detail
	decision.RestartCapability = wakeRestartUnavailable
	decision.Action = wakeCheckActionDecision{
		Kind:       wakeActionRetryCheck,
		Actor:      wakeActionActorAgent,
		ReasonCode: wakeReasonObservationChanged,
		Command:    wakeCheckRemedy(decision.Root, decision.Agent).actionCommand(),
		Message:    "wake state changed during inspection; retry amq wake check",
	}
	decision.Reload = wakeCheckReloadDecision{
		Status:     wakeReloadUnavailable,
		ReasonCode: wakeReloadReasonObservationChanged,
	}
	finalizeWakeCheckDecision(&decision)
	return decision
}

func wakeCheckObservationFailureSnapshot(
	root, me string,
	observation wakeCheckObservation,
	err error,
) wakeCheckSnapshot {
	opsLock := opsWakeLockFromWakeCheckObservation(root, me, observation)
	if isWakeStateBoundInconclusive(err) && opsLock != nil {
		opsLock.Target = ""
		opsLock.TargetPresent = false
		opsLock.TargetReason = ""
		opsLock.Repair = ""
		opsLock.RepairAvailable = false
		opsLock.RepairReason = ""
	}
	return wakeCheckSnapshot{
		OpsLock:  opsLock,
		Decision: unstableWakeCheckDecision(root, me, observation.Inspection),
	}
}

func isWakeStateBoundInconclusive(err error) bool {
	var bound *wakeStateBoundInconclusiveError
	return errors.As(err, &bound)
}

func sameWakeCheckInspection(first, second wakeLockInspection) bool {
	if !first.Exists || !second.Exists {
		return !first.Exists && !second.Exists
	}
	return first.Status == second.Status &&
		first.IdentityConfirmed == second.IdentityConfirmed &&
		sameWakeLockGeneration(first, second) &&
		sameWakeBinaryProcessEvidence(first.Process, second.Process)
}

func buildWakeCheckDecision(
	root, me string,
	inspection wakeLockInspection,
	opsLock *opsWakeLock,
	probeImage bool,
) wakeCheckDecision {
	// probeImage is intentionally enabled only for the single-target wake
	// check. Fleet doctor scans stay cheap and conservative: they reuse already
	// validated "different" evidence but never claim "current" from versions
	// alone.
	start := inspectWakeStartCapability(me)
	startReason, startDetail := wakeCheckStartReason(start)
	ownerBound := classifyWakeClaimForGenericTransition(inspection) == wakeClaimAuthoritative
	wakeStatus := string(inspection.Status)
	if !inspection.Exists {
		wakeStatus = string(wakeLockMissing)
	}
	decision := wakeCheckDecision{
		Agent: me,
		Root:  root,
		Platform: wakeCheckPlatformDecision{
			OS:            runtime.GOOS,
			WakeSupported: true,
		},
		Start: wakeCheckStartDecision{
			Available:  start.CanStart,
			Mode:       start.Mode,
			ReasonCode: startReason,
			Detail:     startDetail,
		},
		Wake: wakeCheckWakeDecision{
			Status:       wakeStatus,
			PID:          wakeCheckOptionalInt(inspection.PID),
			Mode:         wakeCheckOptionalString(inspection.Lock.WakeMode),
			OwnerBound:   ownerBound,
			Generation:   wakeCheckOptionalString(inspection.Lock.Generation),
			TargetDigest: wakeCheckOptionalString(inspection.Lock.TargetDigest),
			StartedAt:    wakeCheckOptionalString(inspection.Lock.Started),
		},
		Image: wakeCheckImageDecision{
			Current: wakeCheckImageEvidenceDecision{
				Path:    wakeCheckOptionalString(wakeCheckCurrentImagePath()),
				Version: wakeCheckOptionalString(wakeCheckVersion(cliVersion)),
			},
			Status: wakeImageUnknown,
		},
		Reload: classifyWakeCheckReload(root, me, inspection),
	}
	decision.Wake.Live = inspection.Exists &&
		inspection.Status == wakeLockValid &&
		inspection.IdentityConfirmed &&
		inspection.Process.Running
	if decision.Wake.Live {
		decision.Image.Running.Path = wakeCheckOptionalString(wakeCheckRunningImagePath(inspection))
		decision.Image.Running.Version = wakeCheckOptionalString(wakeCheckVersion(inspection.Lock.ImageVersion))
		if opsLock != nil && (opsLock.ImageStatus == wakeImageDifferent || opsLock.ImageStatus == wakeImageOutdated) {
			decision.Image.Status = opsLock.ImageStatus
		} else if probeImage {
			decision.Image.Status = inspectWakeCheckImageStatus(
				inspection,
				renderWakeCheckV1(decision),
			)
		}
	}

	legacyRepairReason := ""
	if opsLock != nil {
		decision.Repair.InjectViaAvailable = opsLock.RepairAvailable
		legacyRepairReason = opsLock.RepairReason
	}
	if !decision.Repair.InjectViaAvailable && legacyRepairReason == "" {
		legacyRepairReason = wakeCheckRepairIneligibility(inspection, decision.Wake.OwnerBound)
	}
	decision.Repair.legacyReason = legacyRepairReason
	decision.Repair.ReasonCode, decision.Repair.Detail = wakeCheckRepairReason(
		inspection,
		decision.Wake.OwnerBound,
		decision.Repair.InjectViaAvailable,
		legacyRepairReason,
	)
	classifyWakeCheckRestart(&decision, inspection, opsLock)
	finalizeWakeCheckDecision(&decision)
	return decision
}

func classifyWakeCheckReload(root, agent string, inspection wakeLockInspection) wakeCheckReloadDecision {
	unavailable := func(reason string) wakeCheckReloadDecision {
		return wakeCheckReloadDecision{Status: wakeReloadUnavailable, ReasonCode: reason}
	}
	if !inspection.Exists || inspection.Status != wakeLockValid ||
		!inspection.IdentityConfirmed || !inspection.Process.Running {
		return unavailable(wakeReloadReasonNotLive)
	}
	if inspection.Lock.ResumeSchema == 0 {
		return unavailable(wakeReloadReasonNotAdvertised)
	}
	if inspection.Lock.ResumeSchema != wakeResumeSchemaV2 {
		return unavailable(wakeReloadReasonSchemaUnsupported)
	}
	if err := validateWakeResumeAdvertisement(inspection.Lock, root, agent); err != nil {
		if errors.Is(err, errWakeResumeControlEndpointUnsupported) {
			return unavailable(wakeReloadReasonPlatformUnsupported)
		}
		return unavailable(wakeReloadReasonAdvertisementInvalid)
	}
	if err := validateWakeRestartTransportPlatform(inspection.Lock, root, agent); err == nil {
		readiness, err := observeWakeRestartReadiness(root, agent, inspection)
		if err != nil {
			return unavailable(wakeReloadReasonNotPrepared)
		}
		if readiness.RecordExists && readiness.Record.Status == wakeRestartPending {
			return unavailable(wakeReloadReasonRestartPending)
		}
		owner, err := wakeOwnerFromEnv()
		if err != nil || owner == nil || inspection.Lock.ResumeOwner == nil ||
			!sameWakeOwner(owner, inspection.Lock.ResumeOwner) {
			return unavailable(wakeReloadReasonOwnerMismatch)
		}
		if !readiness.Prepared {
			return unavailable(wakeReloadReasonNotPrepared)
		}
		return wakeCheckReloadDecision{
			Status:     wakeReloadReady,
			ReasonCode: wakeReloadReasonReady,
		}
	}
	return wakeCheckReloadDecision{
		Status:     wakeReloadAdvertised,
		ReasonCode: wakeReloadReasonCommandUnavailable,
	}
}

func renderWakeCheckV1(decision wakeCheckDecision) wakeCheckResult {
	return wakeCheckResult{
		Schema:                   wakeCheckSchemaV1,
		Agent:                    decision.Agent,
		Root:                     decision.Root,
		CanStartHere:             decision.Start.Available,
		StartMode:                decision.Start.Mode,
		StartReason:              wakeCheckStringValue(decision.Start.Detail, ""),
		LiveWake:                 decision.Wake.Live,
		StartedAt:                wakeCheckStringValue(decision.Wake.StartedAt, ""),
		BaselineAt:               wakeCheckStringValue(decision.Wake.BaselineAt, ""),
		InputGuard:               wakeInputGuardValue(decision.Wake.InputGuard),
		InputReadFact:            wakeInputReadFactValue(decision.Wake.ReadFact),
		DraftSensor:              decision.Wake.DraftSensor,
		InputHold:                decision.Wake.InputHold,
		InputHoldUntil:           decision.Wake.InputHoldUntil,
		Attended:                 decision.Wake.Attended,
		Doorbell:                 decision.Wake.Doorbell,
		WaiterLive:               decision.Wake.WaiterLive,
		WakeStatus:               decision.Wake.Status,
		HealthStatus:             decision.Health.Status,
		HealthDetail:             decision.Health.Detail,
		WakePID:                  wakeCheckIntValue(decision.Wake.PID),
		WakeMode:                 wakeCheckStringValue(decision.Wake.Mode, ""),
		OwnerBound:               decision.Wake.OwnerBound,
		WakeGeneration:           wakeCheckStringValue(decision.Wake.Generation, ""),
		WakeTargetDigest:         wakeCheckStringValue(decision.Wake.TargetDigest, ""),
		RunningImagePath:         wakeCheckStringValue(decision.Image.Running.Path, wakeCheckUnknown),
		RunningVersion:           wakeCheckStringValue(decision.Image.Running.Version, wakeCheckUnknown),
		CurrentImagePath:         wakeCheckStringValue(decision.Image.Current.Path, wakeCheckUnknown),
		CurrentVersion:           wakeCheckStringValue(decision.Image.Current.Version, wakeCheckUnknown),
		ImageStatus:              decision.Image.Status,
		CanRepairInjectVia:       decision.Repair.InjectViaAvailable,
		RepairReason:             decision.Repair.legacyReason,
		RestartCapability:        wakeCheckLegacyRestartCapability(decision),
		OperatorTerminalRequired: wakeCheckLegacyTerminalRequired(decision),
		NextAction:               wakeCheckLegacyActionMessage(decision),
	}
}

func wakeCheckLegacyRestartCapability(decision wakeCheckDecision) string {
	if decision.legacyRestartCapability != "" {
		return decision.legacyRestartCapability
	}
	return decision.RestartCapability
}

func wakeCheckLegacyTerminalRequired(decision wakeCheckDecision) bool {
	if decision.legacyRestartCapability != "" {
		return decision.legacyTerminalRequired
	}
	return decision.Action.TerminalRequired
}

func wakeCheckLegacyActionMessage(decision wakeCheckDecision) string {
	if decision.legacyRestartCapability != "" {
		return decision.legacyActionMessage
	}
	return decision.Action.Message
}

func wakeCheckStringValue(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func wakeCheckIntValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func wakeCheckRepairReason(
	inspection wakeLockInspection,
	ownerBound bool,
	available bool,
	legacyReason string,
) (*string, *string) {
	if available {
		return nil, nil
	}
	var reason string
	switch {
	case !inspection.Exists:
		reason = wakeRepairReasonNoLock
		return &reason, nil
	case ownerBound:
		reason = wakeRepairReasonOwnerBound
	case inspection.Status == wakeLockValid:
		reason = wakeRepairReasonLive
	case inspection.Status != wakeLockStale:
		reason = wakeRepairReasonNotStale
	default:
		reason = wakeRepairReasonExactEvidenceMissing
	}
	return &reason, wakeCheckOptionalString(legacyReason)
}

func decorateOpsWakeLockWithWakeCheck(
	root, agent string,
	lock *opsWakeLock,
	inspection wakeLockInspection,
	staleBinary bool,
	includeV2 bool,
) {
	root = canonicalWakeRoot(root)
	var decision wakeCheckDecision
	switch {
	case includeV2:
		mutation := lock.Mutation
		snapshot := inspectWakeCheckSnapshot(root, agent)
		opsLock := snapshot.OpsLock
		opsLock.Mutation = mutation
		opsLock.WakeCheckDecision = &snapshot.Decision
		*lock = *opsLock
		decision = snapshot.Decision
	case inspection.Lock.HealthSchema == wakeHealthSchema:
		// Schema 1 keeps doctor's own fix advice and mutation outcome; only the
		// decision comes from the probed snapshot.
		decision = inspectWakeCheckSnapshot(root, agent).Decision
	default:
		runningVersion := wakeCheckVersion(inspection.Lock.ImageVersion)
		currentVersion := wakeCheckVersion(cliVersion)
		switch {
		case runningVersion != wakeCheckUnknown &&
			currentVersion != wakeCheckUnknown &&
			runningVersion != currentVersion:
			lock.ImageStatus = wakeCheckVersionImageStatus(runningVersion, currentVersion)
		case staleBinary:
			lock.ImageStatus = wakeImageDifferent
		default:
			lock.ImageStatus = wakeImageUnknown
		}
		decision = buildWakeCheckDecision(root, agent, inspection, lock, false)
	}
	check := renderWakeCheckV1(decision)
	lock.CanStartHere = check.CanStartHere
	lock.StartMode = check.StartMode
	lock.StartReason = check.StartReason
	lock.RunningImagePath = check.RunningImagePath
	lock.RunningVersion = check.RunningVersion
	lock.CurrentImagePath = check.CurrentImagePath
	lock.CurrentVersion = check.CurrentVersion
	lock.ImageStatus = check.ImageStatus
	lock.HealthStatus = check.HealthStatus
	lock.HealthDetail = check.HealthDetail
	lock.RestartCapability = check.RestartCapability
	lock.OperatorTerminalRequired = check.OperatorTerminalRequired
	lock.NextAction = check.NextAction
}

func inspectWakeStartCapability(me string) wakeStartCapability {
	mode := effectiveInjectMode(&wakeConfig{me: me, injectMode: wakeInjectModeAuto})
	if !wakeTIOCSTIAvailable() {
		return wakeStartCapability{
			Mode:   wakeInjectModeNone,
			Reason: "TIOCSTI is unavailable; a full-strength terminal wake cannot start here",
		}
	}
	if tiocstiLegacyDisabledHint() {
		return wakeStartCapability{
			Mode:   wakeInjectModeNone,
			Reason: "TIOCSTI is disabled; a full-strength terminal wake cannot start here",
		}
	}
	if !wakeInputIsTTY() {
		return wakeStartCapability{
			Mode:   mode,
			Reason: "stdin is not a TTY; start the wake from its owning terminal",
		}
	}
	return wakeStartCapability{CanStart: true, Mode: mode}
}

func classifyWakeCheckRestart(
	decision *wakeCheckDecision,
	inspection wakeLockInspection,
	opsLock *opsWakeLock,
) {
	startRemedy := wakeStartRemedy(decision.Root, decision.Agent)
	startCommand := startRemedy.String()
	startArgv := startRemedy.actionCommand()
	diagnosticRemedy := wakeCheckRemedy(decision.Root, decision.Agent)
	diagnosticCommand := diagnosticRemedy.String()
	diagnosticArgv := diagnosticRemedy.actionCommand()
	retryCheckArgv := diagnosticArgv
	if classifyClosedQueueWakeCheck(decision, inspection) || classifyFencedWakeCheck(decision, inspection) {
		return
	}
	if !inspection.Exists {
		switch {
		case decision.Start.Available && decision.Start.Mode != wakeInjectModeNone:
			decision.RestartCapability = wakeRestartAgentSafe
			decision.Action = wakeCheckActionDecision{
				Kind:       wakeActionStartWake,
				Actor:      wakeActionActorAgent,
				ReasonCode: wakeReasonMissingStartAvailable,
				Command:    startArgv,
				Message:    startCommand,
			}
		case decision.Start.Mode == wakeInjectModeNone:
			decision.RestartCapability = wakeRestartUnavailable
			legacyMessage := "restore a supported full-strength injector or configure --inject-via; do not accept an attention-only downgrade"
			decision.Action = wakeCheckActionDecision{
				Kind:          wakeActionConfigureInjector,
				Actor:         wakeActionActorOperator,
				ReasonCode:    wakeReasonFullStrengthUnavailable,
				Command:       diagnosticArgv,
				Message:       legacyMessage + "; inspect with " + diagnosticCommand,
				legacyMessage: legacyMessage,
			}
		default:
			decision.RestartCapability = wakeRestartOperatorOnly
			decision.Action = wakeCheckActionDecision{
				Kind:             wakeActionStartWake,
				Actor:            wakeActionActorOperator,
				ReasonCode:       wakeReasonOwningTerminalRequired,
				Command:          startArgv,
				TerminalRequired: true,
				Message:          "from the owning terminal, run " + startCommand,
			}
		}
		return
	}
	if decision.Wake.Live &&
		(decision.Reload.ReasonCode == wakeReloadReasonNotPrepared ||
			decision.Reload.ReasonCode == wakeReloadReasonRestartPending) {
		message := "leave wake state unchanged and retry after restart preparation reaches a stable state"
		if decision.Reload.ReasonCode == wakeReloadReasonRestartPending {
			message = "leave wake state unchanged and retry after the pending wake restart reaches a stable state"
		}
		decision.RestartCapability = wakeRestartUnavailable
		decision.Action = wakeCheckActionDecision{
			Kind:       wakeActionWaitForStableState,
			Actor:      wakeActionActorAgent,
			ReasonCode: decision.Reload.ReasonCode,
			Command:    retryCheckArgv,
			Message:    message,
		}
		return
	}
	if decision.Repair.InjectViaAvailable && opsLock != nil {
		decision.RestartCapability = wakeRestartAgentSafe
		decision.Action = wakeCheckActionDecision{
			Kind:       wakeActionRepairWake,
			Actor:      wakeActionActorAgent,
			ReasonCode: wakeReasonStaleRepairAvailable,
			Command:    wakeRepairRemedy(decision.Root, decision.Agent).actionCommand(),
			Message:    opsLock.Repair,
		}
		return
	}
	if decision.Wake.Live {
		if decision.Reload.Status == wakeReloadReady {
			decision.RestartCapability = wakeRestartAgentSafe
			decision.Action = wakeCheckActionDecision{
				Kind:       wakeActionRestartWake,
				Actor:      wakeActionActorAgent,
				ReasonCode: wakeReloadReasonReady,
				Command:    wakeRestartRemedy(decision.Root, decision.Agent).actionCommand(),
				Message:    "ask the live wake to restart itself with " + wakeRestartRemedy(decision.Root, decision.Agent).String(),
			}
			return
		}
		decision.RestartCapability = wakeRestartOperatorOnly
		terminalRequired :=
			wakeCheckStringValue(decision.Wake.Mode, "") != wakeTargetInjectVia &&
				wakeCheckStringValue(decision.Wake.Mode, "") != wakeOwnerWakeMode
		legacyMessage := "leave the live wake running; restart it from its owning terminal or supervisor after verifying replacement readiness"
		decision.Action = wakeCheckActionDecision{
			Kind:             wakeActionPreserveLiveWake,
			Actor:            wakeActionActorOperator,
			ReasonCode:       wakeReasonLiveWakePreserve,
			Command:          diagnosticArgv,
			TerminalRequired: terminalRequired,
			Message:          legacyMessage + "; inspect with " + diagnosticCommand,
			legacyMessage:    legacyMessage,
		}
		return
	}
	switch inspection.Status {
	case wakeLockStale:
		classifyStaleWakeCheckRestart(decision, inspection, startCommand, diagnosticCommand, diagnosticArgv)
	case wakeLockCreating:
		decision.RestartCapability = wakeRestartUnavailable
		decision.Action = wakeCheckActionDecision{
			Kind:       wakeActionWaitForStableState,
			Actor:      wakeActionActorAgent,
			ReasonCode: wakeReasonWakeStateCreating,
			Command:    retryCheckArgv,
			Message:    "leave wake state unchanged and retry after lock creation finishes",
		}
	default:
		decision.RestartCapability = wakeRestartUnavailable
		if wakeForeignGenericLock(inspection) {
			known := func(value string) string {
				if value = strings.TrimSpace(value); value != "" {
					return value
				}
				return "unknown"
			}
			message := fmt.Sprintf(
				"wake lock written on another machine (hostname %s, started %s); preserve it while that machine or a VM may still use this root; once you confirm it does not, rerun the original owning-terminal or supervisor launch with -y to supersede it",
				known(inspection.Lock.Hostname),
				known(inspection.Lock.Started),
			)
			decision.Action = wakeCheckActionDecision{
				Kind:             wakeActionInspectUnverified,
				Actor:            wakeActionActorOperator,
				ReasonCode:       wakeReasonForeignMachineLock,
				Command:          diagnosticArgv,
				TerminalRequired: true,
				Message:          message + "; inspect with " + diagnosticCommand,
				legacyMessage:    message,
			}
			return
		}
		legacyMessage := "preserve the unverified wake state and inspect it with amq doctor --ops"
		decision.Action = wakeCheckActionDecision{
			Kind:          wakeActionInspectUnverified,
			Actor:         wakeActionActorOperator,
			ReasonCode:    wakeReasonWakeStateUnverified,
			Command:       diagnosticArgv,
			Message:       "preserve the unverified wake state and inspect it with " + diagnosticCommand,
			legacyMessage: legacyMessage,
		}
	}
}

// surrenderedQueue reports a refusal because the queue moved to another
// computer, where doctor --fix-wake-locks still works.
func surrenderedQueue(err error) bool {
	var refusal *zapgate.Refusal
	return errors.As(err, &refusal) && refusal.Reason == zapgate.ReasonSurrendered
}

// classifyClosedQueueWakeCheck decides the action where the queue refuses each
// new wake, such as after a move to another computer. It leaves a live, unclear
// or owner-bound wake to the ordinary rules, which start no new wake.
func classifyClosedQueueWakeCheck(decision *wakeCheckDecision, inspection wakeLockInspection) bool {
	if inspection.Exists && (inspection.Status != wakeLockStale || decision.Wake.OwnerBound) {
		return false
	}
	refusal := checkWakeStart(decision.Root)
	if refusal == nil {
		return false
	}
	reason := wakeReasonQueueClosed
	decision.Start.Available = false
	decision.Start.ReasonCode, decision.Start.Detail = &reason, wakeCheckOptionalString(refusal.Error())
	decision.RestartCapability = wakeRestartUnavailable
	decision.Action = wakeCheckActionDecision{
		Kind:       wakeActionUnsupported,
		Actor:      wakeActionActorNone,
		ReasonCode: reason,
		Message:    refusal.Error(),
	}
	if inspection.Exists && surrenderedQueue(refusal) && wakeLockStaleFromProcessExamination(inspection) {
		fix := wakeDoctorStaleWakeRemedy(decision.Root)
		decision.RestartCapability = wakeRestartAgentSafe
		decision.Action.Kind = wakeActionManualStaleCleanup
		decision.Action.Actor = wakeActionActorAgent
		decision.Action.Command = fix.actionCommand()
		decision.Action.Message = "no wake can start here, because the project moved to another computer; remove the proven-stale lock with " + fix.String()
	}
	return true
}

// classifyFencedWakeCheck decides the action without a wake, or for a
// proven-stale one, while a project transfer is not finished. It names no new
// wake and no repair, because the transfer cannot seal a queue that has a
// wake, and no cleanup, because doctor --fix-wake-locks refuses there.
func classifyFencedWakeCheck(decision *wakeCheckDecision, inspection wakeLockInspection) bool {
	if inspection.Exists && (inspection.Status != wakeLockStale || decision.Wake.OwnerBound) {
		return false
	}
	refusal := checkWakeGate(decision.Root, zapgate.ReasonTransferFence)
	if refusal == nil {
		return false
	}
	message := "start no wake before the project transfer ends, because a wake stops the transfer: "
	if inspection.Exists {
		message = "the cleanup of the proven-stale lock works only after the project transfer ends: "
	}
	decision.RestartCapability = wakeRestartUnavailable
	decision.Action = wakeCheckActionDecision{
		Kind:       wakeActionUnsupported,
		Actor:      wakeActionActorNone,
		ReasonCode: wakeReasonQueueClosed,
		Message:    message + refusal.Error(),
	}
	return true
}

// classifyStaleWakeCheckRestart decides the action for a proven-stale wake
// lock: owner recovery, binary-gone cleanup, injector repair, or manual
// cleanup from the owning terminal.
func classifyStaleWakeCheckRestart(
	decision *wakeCheckDecision,
	inspection wakeLockInspection,
	startCommand string,
	diagnosticCommand string,
	diagnosticArgv *wakeCheckCommand,
) {
	if decision.Wake.OwnerBound {
		message := wakeRecoverOwnerCommand(decision.Root, decision.Agent)
		decision.RestartCapability = wakeRestartUnavailable
		decision.Action = wakeCheckActionDecision{
			Kind:       wakeActionRecoverOwner,
			Actor:      wakeActionActorOperator,
			ReasonCode: wakeReasonOwnerRecoveryRequired,
			Command:    wakeRecoverOwnerRemedy(decision.Root, decision.Agent).actionCommand(),
			Message:    message,
		}
		return
	}
	if wakeInspectionBinaryDirGone(inspection) {
		fixRemedy := wakeDoctorStaleWakeRemedy(decision.Root)
		legacyMessage := wakeBinaryDirGoneMessage + "; run " + doctorRootCommandForOS(decision.Root, "", runtime.GOOS, "--fix-wake-locks")
		decision.RestartCapability = wakeRestartAgentSafe
		decision.Action = wakeCheckActionDecision{
			Kind:          wakeActionManualStaleCleanup,
			Actor:         wakeActionActorAgent,
			ReasonCode:    wakeReasonBinaryDirGone,
			Command:       fixRemedy.actionCommand(),
			Message:       wakeBinaryDirGoneMessage + "; run " + fixRemedy.String(),
			legacyMessage: legacyMessage,
		}
		return
	}
	if wakeCheckStringValue(decision.Wake.Mode, "") == wakeTargetInjectVia {
		decision.RestartCapability = wakeRestartUnavailable
		legacyMessage := "restore the configured --inject-via supervisor or reconfigure a supported full-strength injector before replacing this stale wake; do not fall back to raw terminal injection"
		decision.Action = wakeCheckActionDecision{
			Kind:          wakeActionConfigureInjector,
			Actor:         wakeActionActorOperator,
			ReasonCode:    wakeReasonFullStrengthUnavailable,
			Command:       diagnosticArgv,
			Message:       legacyMessage + "; inspect with " + diagnosticCommand,
			legacyMessage: legacyMessage,
		}
		return
	}
	if decision.Start.Mode == wakeInjectModeNone {
		decision.RestartCapability = wakeRestartUnavailable
		legacyMessage := "restore a supported full-strength injector or configure --inject-via; do not accept an attention-only downgrade"
		decision.Action = wakeCheckActionDecision{
			Kind:          wakeActionConfigureInjector,
			Actor:         wakeActionActorOperator,
			ReasonCode:    wakeReasonFullStrengthUnavailable,
			Command:       diagnosticArgv,
			Message:       legacyMessage + "; inspect with " + diagnosticCommand,
			legacyMessage: legacyMessage,
		}
		return
	}
	message := fmt.Sprintf(
		"from the owning terminal, remove the proven-stale lock with %s, then run %s",
		wakeDoctorStaleWakeRemedy(decision.Root).String(),
		startCommand,
	)
	legacyMessage := fmt.Sprintf(
		"from the owning terminal, remove the proven-stale lock with %s, then run %s",
		doctorRootCommandForOS(decision.Root, "", runtime.GOOS, "--fix-wake-locks"),
		startCommand,
	)
	decision.RestartCapability = wakeRestartOperatorOnly
	decision.Action = wakeCheckActionDecision{
		Kind:             wakeActionManualStaleCleanup,
		Actor:            wakeActionActorOperator,
		ReasonCode:       wakeReasonStaleManualCleanupRequired,
		Command:          diagnosticArgv,
		TerminalRequired: true,
		Message:          message + "; inspect with " + diagnosticCommand,
		legacyMessage:    legacyMessage,
	}
}

func inspectWakeCheckImageStatus(
	inspection wakeLockInspection,
	result wakeCheckResult,
) string {
	if strings.TrimSpace(inspection.Lock.ImagePath) == "" ||
		strings.TrimSpace(inspection.Lock.ImageVersion) == "" {
		return wakeImageUnknown
	}
	// A running process retains its loaded image. A recorded version mismatch is
	// therefore conclusive even if the executable path now resolves to the same
	// device and inode as the current AMQ binary.
	if result.RunningVersion != wakeCheckUnknown &&
		result.CurrentVersion != wakeCheckUnknown &&
		result.RunningVersion != result.CurrentVersion {
		return wakeCheckVersionImageStatus(result.RunningVersion, result.CurrentVersion)
	}
	comparison, err := inspectWakeBinaryStaleness(inspection)
	if err != nil {
		return wakeImageUnknown
	}
	if comparison.Stale {
		return wakeImageDifferent
	}
	if comparison.Method == wakeBinaryComparisonExactIdentity ||
		comparison.Method == wakeBinaryComparisonDarwinProcessImage {
		return wakeImageCurrent
	}
	return wakeImageUnknown
}

func wakeCheckVersionImageStatus(running, current string) string {
	if wakeSelfUpgradeVersionStrictlyNewer(running, current) {
		return wakeImageOutdated
	}
	return wakeImageDifferent
}

func applyWakeCheckHealth(decision *wakeCheckDecision, health wakeHealthDecision) {
	decision.Health = health
	decision.Wake.ReadFact = health.InputReadFact
	if health.Status == wakeHealthHealthy {
		return
	}
	decision.Wake.Status = "degraded"
	if health.Status == wakeHealthUnknown {
		decision.Wake.Status = "unverified"
	}
	if health.Status == wakeHealthUnresponsive {
		decision.RestartCapability = wakeRestartOperatorOnly
		decision.Action = wakeCheckActionDecision{
			Kind:       wakeActionPreserveLiveWake,
			Actor:      wakeActionActorOperator,
			ReasonCode: "wake_loop_unresponsive",
			Message:    "the wake process exists but its notification loop did not respond; inspect its log and restart through its owning terminal or supervisor; preserve its claim until the exact process is stopped",
		}
	} else {
		decision.Action.Message = health.Detail + "; " + decision.Action.Message
		if decision.Action.legacyMessage != "" {
			decision.Action.legacyMessage = health.Detail + "; " + decision.Action.legacyMessage
		}
	}
	finalizeWakeCheckDecision(decision)
}

func wakeCheckCurrentImagePath() string {
	path, resolved, err := resolveWakeExecutablePath()
	if err != nil {
		return wakeCheckUnknown
	}
	if strings.TrimSpace(resolved) != "" {
		path = resolved
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return wakeCheckUnknown
	}
	return filepath.Clean(path)
}

func wakeCheckRunningImagePath(inspection wakeLockInspection) string {
	for _, candidate := range []string{
		inspection.Lock.ImagePath,
		inspection.Process.Executable,
		inspection.Lock.Executable,
	} {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" && filepath.IsAbs(candidate) {
			return filepath.Clean(candidate)
		}
	}
	return wakeCheckUnknown
}

func wakeCheckVersion(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return wakeCheckUnknown
	}
	return version
}

func wakeCheckRepairIneligibility(inspection wakeLockInspection, ownerBound bool) string {
	switch {
	case !inspection.Exists:
		return "no wake lock is present"
	case ownerBound:
		return "owner-bound wake state cannot use inject-via repair"
	case inspection.Status == wakeLockValid:
		return "wake is live; repair only accepts proven-stale or eligible unverified inject-via state"
	case inspection.Status != wakeLockStale:
		return "wake state is not proven repairable"
	default:
		return "no exact inject-via target and continuity floor are available"
	}
}

func writeWakeCheckText(result wakeCheckResult) error {
	lines := []string{
		"AMQ Wake Check",
		fmt.Sprintf("  Agent: %s", result.Agent),
		fmt.Sprintf("  Root: %s", result.Root),
		fmt.Sprintf(
			"  Direct start: %t (mode=%s reason=%s)",
			result.CanStartHere,
			result.StartMode,
			wakeCheckTextValue(result.StartReason),
		),
		fmt.Sprintf(
			"  Live wake: %t (status=%s pid=%d mode=%s owner_bound=%t)",
			result.LiveWake,
			result.WakeStatus,
			result.WakePID,
			wakeCheckTextValue(result.WakeMode),
			result.OwnerBound,
		),
		fmt.Sprintf("  Attended: %t", result.Attended),
		fmt.Sprintf(
			"  Running image: %s (version=%s status=%s)",
			result.RunningImagePath,
			result.RunningVersion,
			result.ImageStatus,
		),
		fmt.Sprintf("  Notification loop: %s (%s)", wakeCheckTextValue(result.HealthStatus), wakeCheckTextValue(result.HealthDetail)),
		fmt.Sprintf(
			"  Current image: %s (version=%s)",
			result.CurrentImagePath,
			result.CurrentVersion,
		),
		fmt.Sprintf(
			"  Inject-via repair: %t (reason=%s)",
			result.CanRepairInjectVia,
			wakeCheckTextValue(result.RepairReason),
		),
		fmt.Sprintf("  Restart capability: %s", result.RestartCapability),
	}
	if loc := result.SeatLocation; loc != nil {
		detail := "unknown (" + sanitizeForTTY(loc.Reason) + ")"
		if loc.Status == "known" {
			detail = loc.Backend + " " + loc.TerminalSession + " " + loc.Tab + " " + loc.Pane
		}
		lines = append(lines, fmt.Sprintf("  Location for %s/%s: %s", sanitizeForTTY(loc.Session), loc.Agent, detail), fmt.Sprintf("  Wake reports delivery held: %t", loc.DeliveryHoldReported))
	}
	if result.HookUncertainty != "" {
		lines = append(lines, "  "+result.HookUncertainty)
	}
	if hold := result.DeliveryHold; hold != nil {
		status := "Live, delivery held"
		if hold.Transport == "typed_fallback" {
			status = "Live, typed fallback held (hook channel enabled)"
		}
		source := hold.Source
		if hold.AgentID != "" {
			source += " " + hold.AgentID
		}
		lines = append(lines, "  "+status+": "+hold.description(), fmt.Sprintf("  Dialog: %s, source %s, %s", hold.dialogName(), source, hold.Certainty), "  Release: "+hold.Release, "  "+hold.Remedy)
		if hold.HookDelivery != "" {
			lines = append(lines, "  "+hold.HookDelivery)
		}
	} else if hold := result.StartupHold; hold != nil {
		lines = append(lines, fmt.Sprintf("  %s startup hold in %s, open %ds; %s", hold.Harness, hold.Dir, hold.AgeSeconds, hold.Release))
		if hold.Remedy != "" {
			lines = append(lines, "  "+hold.Remedy)
		}
	}
	if result.DraftSensor == "off" {
		lines = append(lines, "  draft sensor off")
	}
	if result.InputHold != "" {
		release := result.InputHoldUntil
		if until, err := time.Parse(time.RFC3339Nano, release); err == nil {
			release = until.UTC().Format("15:04:05") + " UTC"
		}
		lines = append(lines, fmt.Sprintf("  input hold: %s until %s (the owner may be typing)", wakeInputHoldText(result.InputHold), release))
	}
	if delivery := result.DoorbellDelivery; delivery != nil {
		lines = append(lines, "  Doorbell: "+delivery.description())
		if delivery.Inspect != "" {
			lines = append(lines, "  Inspect: "+delivery.Inspect)
		}
	}
	lines = append(lines, fmt.Sprintf("  Next action: %s", result.NextAction))
	for _, line := range lines {
		if err := writeStdoutLine(line); err != nil {
			return err
		}
	}
	return nil
}
