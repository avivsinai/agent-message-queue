// The pi bridge doorbell: one wake delivery face for a pi seat whose bridge
// (integrations/pi/amq-bridge.ts, revision 9) serves the doorbell exchange.
// A seat with a live bridge is never typed into: idle or busy, the bridge
// claims the doorbell for its generation and hands it to pi with followUp
// delivery (R1). One predicate (inspectPiBridgeProcessAlive) decides whether
// the bridge's named process is running and therefore whether the mailbox is
// a live pi seat (R6, R7). One pure decision function (decidePiBridge) drives
// both the wake's delivery path and inspectWakeHolds over the same on-disk
// facts (R10): uncertain states, withdrawn asks, and missing/mismatched owner
// proof with the process alive hold with zero terminal writes (R2, R9); clean
// bridge shutdown with the process alive waits one heartbeat bound then takes
// the terminal path once per cohort with reason bridge_unloaded (R8, R3, R4);
// a verified live newer generation supersedes older claims at once (R11).
// See docs/pi-bridge-protocol.md and docs/wake-doorbell-acknowledgement.md.
package cli

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
)

// wakePiBridgeProtocol is the pi bridge wire protocol (internal/remote/pi
// ProtocolV1); the literal keeps the wake's small reader self-contained.
const wakePiBridgeProtocol = "amq:pi-bridge:v1"

const (
	// The bridge replaces bridge.liveness every 2 seconds; 5 seconds of age
	// is the adapter's staleness bound, and the wake uses the same bound for
	// both heartbeat staleness and clean-shutdown reload wait (R8).
	wakePiBridgeHeartbeatMaxAge = 5 * time.Second
	// After the decision deadline the wake may withdraw an unanswered ask.
	wakePiBridgeDecisionDeadline = 2 * time.Second
	// The ledger mode label that tells a bridge attempt from a typed one.
	wakePiBridgeAttemptMode = "pi-bridge"
	// The retention bound for doorbell attempts (docs/pi-bridge-protocol.md,
	// doorbell): at most the newest 32 attempts stay on disk.
	wakePiBridgeAttemptKeep = 32
	// How long an issued ask holds before it is proven lost: a claim's
	// result may wait for pi's whole turn, far past the decision deadline.
	wakePiBridgeAskHold = 10 * time.Minute
	// How long the bridge's liveness must stay stale before an issued ask
	// counts as lost: one missed heartbeat is noise, not a dead session.
	wakePiBridgeStaleRelease = 10 * time.Second
	// wakePiBridgeBusyRevision is the bridge_revision that claims and queues
	// a doorbell via pi's followUp API while pi is busy.
	wakePiBridgeBusyRevision = 9
	// wakePiBridgeUncertainCause is the canonical hold cause reported by R2.
	wakePiBridgeUncertainCause = "the pi bridge does not answer; mail waits until its turn ends or the seat restarts"
)

// wakePiBridgeLivenessState classifies bridge.liveness on disk so the wake can
// tell "no bridge loaded" (R3) from "clean shutdown" (R8) and "uncertain" (R2).
type wakePiBridgeLivenessState string

const (
	piBridgeLivenessAbsent       wakePiBridgeLivenessState = "absent"
	piBridgeLivenessShutdown     wakePiBridgeLivenessState = "shutdown"
	piBridgeLivenessStale        wakePiBridgeLivenessState = "stale"
	piBridgeLivenessUnreadable   wakePiBridgeLivenessState = "unreadable"
	piBridgeLivenessIncompatible wakePiBridgeLivenessState = "incompatible"
	piBridgeLivenessLive         wakePiBridgeLivenessState = "live"
)

// wakePiBridgeLiveness is the part of bridge.liveness the doorbell needs.
type wakePiBridgeLiveness struct {
	PID            int
	Generation     string
	Surface        string
	Doorbell       bool
	BridgeRevision int
	State          wakePiBridgeLivenessState
	Age            time.Duration
	Detail         string
}

// piBridgeProcessID names the process a bridge record or doorbell ask belongs to.
type piBridgeProcessID struct {
	PID          int
	ProcessStart string
	BootID       string
}

// piBridgeProcessStatus is the single classification of whether a bridge's
// named process is running (R6, R7).
type piBridgeProcessStatus uint8

const (
	piBridgeProcessUnknown piBridgeProcessStatus = iota // no bridge pid recorded
	piBridgeProcessAlive                                // process is running (or cannot be proven gone)
	piBridgeProcessExited                               // process is proven not running or replaced
)

// inspectPiBridgeProcessAlive is the ONE predicate for "is pi alive here" (R6).
// Nothing else proves pi exited: not a withdrawn ask, not a missing owner proof,
// not live=false, not an old heartbeat. Only this predicate produces
// piBridgeProcessExited (and therefore pi_exited).
func inspectPiBridgeProcessAlive(proc piBridgeProcessID) (piBridgeProcessStatus, string) {
	if proc.PID <= 0 {
		return piBridgeProcessUnknown, "no bridge pid"
	}
	info := inspectWakeProcess(proc.PID)
	if info.InspectError != nil {
		return piBridgeProcessAlive, fmt.Sprintf("bridge pid %d inspect uncertain (%v)", proc.PID, info.InspectError)
	}
	if !info.Running {
		return piBridgeProcessExited, fmt.Sprintf("bridge pid %d exited", proc.PID)
	}
	if proc.BootID != "" && info.BootID != "" && launch.CompareBootID(proc.BootID, info.BootID) == launch.BootIDMismatch {
		return piBridgeProcessExited, fmt.Sprintf("bridge pid %d from prior boot", proc.PID)
	}
	if proc.ProcessStart != "" && info.StartToken != "" && info.StartToken != proc.ProcessStart {
		return piBridgeProcessExited, fmt.Sprintf("bridge pid %d start identity changed", proc.PID)
	}
	return piBridgeProcessAlive, fmt.Sprintf("bridge pid %d alive", proc.PID)
}

// piBridgeOwnerProofCheck verifies that a live bridge pid is the wake's live
// owner process. Shared by the wake and inspectWakeHolds (R10).
func piBridgeOwnerProofCheck(pid int, owner *wakeOwner) error {
	if owner == nil {
		return fmt.Errorf("no wake owner")
	}
	if pid != owner.PID {
		return fmt.Errorf("bridge pid %d is not the wake owner pid %d", pid, owner.PID)
	}
	info := inspectWakeProcess(owner.PID)
	if info.InspectError != nil {
		return fmt.Errorf("wake owner pid %d unverified: %v", owner.PID, info.InspectError)
	}
	if !info.Running {
		return fmt.Errorf("wake owner pid %d is not running", owner.PID)
	}
	if owner.BootID != "" && info.BootID != "" && launch.CompareBootID(owner.BootID, info.BootID) == launch.BootIDMismatch {
		return fmt.Errorf("wake owner pid %d is from a prior boot", owner.PID)
	}
	if owner.ProcessStart != "" && info.StartToken != "" && info.StartToken != owner.ProcessStart {
		return fmt.Errorf("wake owner pid %d start identity changed", owner.PID)
	}
	return nil
}

// piBridgeAskSnapshot is the on-disk state of one doorbell attempt file group.
type piBridgeAskSnapshot struct {
	AttemptID      string
	Req            wakePiBridgeRequest
	ModTime        time.Time
	Expired        bool
	ClaimLost      bool
	Decision       string
	DecisionReason string
	DecisionExists bool
	HasResult      bool
}

// piBridgeFacts is the single set of on-disk inputs evaluated by decidePiBridge
// for both the wake's delivery path and inspectWakeHolds (R10).
type piBridgeFacts struct {
	SeatIsPi      bool
	Liveness      wakePiBridgeLiveness
	CohortAsk     *piBridgeAskSnapshot
	AnyAsk        *piBridgeAskSnapshot
	Process       piBridgeProcessID
	ProcessStatus piBridgeProcessStatus
	ProcessDetail string
	OwnerProofErr error
	RunningTurn   bool
	StaleReleased bool
}

// piBridgeAction is the pure decision returned by decidePiBridge.
type piBridgeAction uint8

const (
	piBridgeActionNotApplicable   piBridgeAction = iota // non-pi seat, no live pi process
	piBridgeActionPublishAsk                            // verified live bridge ready for a new ask
	piBridgeActionWaitAsk                               // undecided ask within deadline
	piBridgeActionWithdrawAsk                           // undecided ask past deadline
	piBridgeActionPresentClaim                          // live claim for current generation & process
	piBridgeActionSupersedeClaim                        // R11: verified newer generation supersedes older attempt
	piBridgeActionRetireLostClaim                       // claimed ask lost (past 10m ask hold or stale past 10s)
	piBridgeActionBusyHold                              // healthy busy hold (queued doorbell or running turn)
	piBridgeActionUncertainHold                         // R2/R8/R9: uncertain hold with zero typing
	piBridgeActionTerminalAllowed                       // R3/R4/R8: terminal path once per cohort with bypass reason
)

// piBridgeDecision is the output of decidePiBridge.
type piBridgeDecision struct {
	action   piBridgeAction
	branch   string
	fullLine bool
	detail   string
}

// decidePiBridge is the single pure decision function called by both the wake's
// delivery path and inspectWakeHolds over the same on-disk piBridgeFacts (R10).
func decidePiBridge(f piBridgeFacts) piBridgeDecision {
	liveFresh := f.Liveness.State == piBridgeLivenessLive
	liveVerified := liveFresh && f.OwnerProofErr == nil

	var active *piBridgeAskSnapshot
	if f.CohortAsk != nil && !f.CohortAsk.HasResult {
		active = f.CohortAsk
	}

	if active != nil {
		if !active.DecisionExists {
			if !active.Expired {
				return piBridgeDecision{action: piBridgeActionWaitAsk}
			}
			return piBridgeDecision{action: piBridgeActionWithdrawAsk}
		}
		if active.Decision == "" {
			if f.ProcessStatus == piBridgeProcessExited {
				return decidePiBridgeExited(f.SeatIsPi)
			}
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "unreadable_decision"}
		}
		switch active.Decision {
		case "claimed":
			// R11: a claim belongs to one process identity and one generation.
			// A verified live heartbeat with a newer generation or process
			// supersedes the older claim at once.
			if liveVerified && piBridgeClaimSuperseded(active.Req, f.Liveness) {
				return piBridgeDecision{action: piBridgeActionSupersedeClaim}
			}
			if active.ClaimLost || f.StaleReleased {
				return piBridgeDecision{action: piBridgeActionRetireLostClaim}
			}
			return piBridgeDecision{action: piBridgeActionPresentClaim}
		case "refused", "failed":
			if f.ProcessStatus == piBridgeProcessExited {
				return decidePiBridgeExited(f.SeatIsPi)
			}
			if liveVerified && piBridgeClaimSuperseded(active.Req, f.Liveness) {
				return piBridgeDecision{action: piBridgeActionSupersedeClaim}
			}
			if strings.Contains(strings.ToLower(active.DecisionReason), "already queued") {
				return piBridgeDecision{action: piBridgeActionBusyHold, detail: "pi bridge already has a queued doorbell"}
			}
			if f.RunningTurn {
				return piBridgeDecision{action: piBridgeActionBusyHold, detail: "pi's doorbell turn is still running"}
			}
			if f.Liveness.State == piBridgeLivenessShutdown && f.Liveness.Age > wakePiBridgeHeartbeatMaxAge {
				return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "bridge_unloaded", fullLine: true}
			}
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_" + active.Decision}
		case "withdrawn":
			if f.ProcessStatus == piBridgeProcessExited {
				return decidePiBridgeExited(f.SeatIsPi)
			}
			if liveVerified && piBridgeClaimSuperseded(active.Req, f.Liveness) {
				return piBridgeDecision{action: piBridgeActionSupersedeClaim}
			}
			if f.Liveness.State == piBridgeLivenessShutdown && f.Liveness.Age > wakePiBridgeHeartbeatMaxAge {
				return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "bridge_unloaded", fullLine: true}
			}
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "ask_withdrawn_pi_alive"}
		default:
			return piBridgeDecision{action: piBridgeActionWaitAsk}
		}
	}

	switch f.ProcessStatus {
	case piBridgeProcessUnknown:
		if f.Liveness.State == piBridgeLivenessUnreadable {
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_unreadable"}
		}
		if !f.SeatIsPi {
			return piBridgeDecision{action: piBridgeActionNotApplicable}
		}
		return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "no_bridge"}
	case piBridgeProcessExited:
		// R7: a bridge record whose process is not running is history.
		return decidePiBridgeExited(f.SeatIsPi)
	default: // piBridgeProcessAlive
		switch f.Liveness.State {
		case piBridgeLivenessLive:
			if f.OwnerProofErr != nil {
				return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "owner_proof_failed"}
			}
			return piBridgeDecision{action: piBridgeActionPublishAsk}
		case piBridgeLivenessShutdown:
			// R8: clean bridge shutdown with the process alive waits one
			// heartbeat bound for a reload, then takes the terminal path once
			// per cohort with bypass reason bridge_unloaded.
			if f.Liveness.Age > wakePiBridgeHeartbeatMaxAge {
				return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "bridge_unloaded", fullLine: true}
			}
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_shutdown"}
		default: // absent (after ask), stale, unreadable, incompatible
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_" + string(f.Liveness.State)}
		}
	}
}

func decidePiBridgeExited(seatIsPi bool) piBridgeDecision {
	if !seatIsPi {
		return piBridgeDecision{action: piBridgeActionNotApplicable}
	}
	return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "pi_exited", fullLine: true}
}

func piBridgeClaimSuperseded(req wakePiBridgeRequest, live wakePiBridgeLiveness) bool {
	if live.Generation == "" || live.PID <= 0 {
		return false
	}
	if req.PID > 0 && req.PID != live.PID {
		return true
	}
	if req.Generation != "" && req.Generation != live.Generation {
		return true
	}
	if req.ProcessStart != "" {
		info := inspectWakeProcess(live.PID)
		if info.InspectError == nil && info.Running && info.StartToken != "" && info.StartToken != req.ProcessStart {
			return true
		}
	}
	return false
}

// wakePiBridgeOutcome is the named decision of one pi-bridge doorbell pass.
// There is no silent zero-value fall-through to terminal typing (R4).
type wakePiBridgeOutcome uint8

const (
	wakePiBridgeNotApplicable   wakePiBridgeOutcome = iota // non-pi harness or unsupported transport
	wakePiBridgeAskOpen                                    // ask published or awaiting bridge decision
	wakePiBridgePresented                                  // bridge claimed the doorbell
	wakePiBridgeBusyHold                                   // bridge live with queued or running doorbell
	wakePiBridgeUncertainHold                              // R2/R8/R9: uncertain hold with zero typing
	wakePiBridgeTerminalAllowed                            // R3/R8: no bridge, bridge_unloaded, or pi_exited; carries reason
	wakePiBridgeError                                      // dispatch refusal or fatal error
)

// wakePiBridgeDoorbellResult is what one bridge exchange decided.
type wakePiBridgeDoorbellResult struct {
	outcome wakePiBridgeOutcome
	err     error
	// fullLine: a terminal write on this attempt must write the full fixed
	// line, never a submit-only Enter.
	fullLine bool
	// reason: named explanation for the wake log and attempt ledger (R4).
	reason string
	// attemptID: the claimed attempt, for the ledger detail.
	attemptID string
}

// isPiNamedSeat reports whether the seat is explicitly named as pi (used when
// no live bridge process runs so R3/R4 apply to bridgeless or exited pi seats
// without touching non-pi harnesses per R5/R7).
func isPiNamedSeat(cfg *wakeConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.harness != "" {
		return cfg.harness == harness.Pi
	}
	return isPiIdentitySeat(cfg.root, cfg.me)
}

func isPiIdentitySeat(root, me string) bool {
	identity, err := agentidentity.Read(root, me)
	return err == nil && identity.Harness == harness.Pi
}

// piBridgeInspectLiveness reads bridge.liveness through the test seam when
// present, else from disk, always returning a classified liveness state.
func (cfg *wakeConfig) piBridgeInspectLiveness(now time.Time) wakePiBridgeLiveness {
	if cfg.piBridgeLivenessRead != nil {
		live, ok := cfg.piBridgeLivenessRead(now)
		if ok && live.PID > 0 && live.Generation != "" && live.Surface == "tui" && live.Doorbell {
			if live.State == "" {
				live.State = piBridgeLivenessLive
			}
			return live
		}
		if live.State != "" {
			return live
		}
		return wakePiBridgeLiveness{State: piBridgeLivenessAbsent, Detail: "bridge.liveness absent"}
	}
	return inspectWakePiBridgeLiveness(cfg.root, cfg.me, now)
}

func formatPiBridgeHeartbeatAge(live wakePiBridgeLiveness) string {
	if live.State == piBridgeLivenessAbsent {
		return "none"
	}
	return live.Age.Round(time.Millisecond).String()
}

func formatPiBridgeReason(branch string, live wakePiBridgeLiveness, proof string) string {
	return fmt.Sprintf("branch=%s, heartbeat_age=%s, owner_proof=%s", branch, formatPiBridgeHeartbeatAge(live), proof)
}

// inspectWakePiBridgeLiveness reads agents/<me>/extensions/pi-bridge/
// bridge.liveness and classifies its exact state, age, and revision.
func inspectWakePiBridgeLiveness(root string, me string, now time.Time) wakePiBridgeLiveness {
	file := filepath.Join(root, "agents", me, "extensions", "pi-bridge", "bridge.liveness")
	st, err := os.Stat(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return wakePiBridgeLiveness{State: piBridgeLivenessAbsent, Detail: "bridge.liveness absent"}
		}
		return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Detail: err.Error()}
	}
	age := now.Sub(st.ModTime())
	if age < 0 {
		age = 0
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Age: age, Detail: err.Error()}
	}
	var rec struct {
		Protocol          string `json:"protocol"`
		Live              bool   `json:"live"`
		PID               int    `json:"pid"`
		SessionGeneration string `json:"session_generation"`
		Surface           string `json:"surface"`
		Doorbell          bool   `json:"doorbell"`
		BridgeRevision    int    `json:"bridge_revision"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Age: age, Detail: err.Error()}
	}
	out := wakePiBridgeLiveness{
		PID:            rec.PID,
		Generation:     rec.SessionGeneration,
		Surface:        rec.Surface,
		Doorbell:       rec.Doorbell,
		BridgeRevision: rec.BridgeRevision,
		Age:            age,
	}
	if rec.Protocol != wakePiBridgeProtocol {
		out.State = piBridgeLivenessIncompatible
		out.Detail = "foreign protocol"
		return out
	}
	if !rec.Live {
		out.State = piBridgeLivenessShutdown
		out.Detail = "bridge shut down (live=false)"
		return out
	}
	if rec.PID <= 0 || rec.SessionGeneration == "" || rec.Surface != "tui" || !rec.Doorbell {
		out.State = piBridgeLivenessIncompatible
		out.Detail = "bridge lacks tui doorbell capability"
		return out
	}
	if age > wakePiBridgeHeartbeatMaxAge {
		out.State = piBridgeLivenessStale
		out.Detail = fmt.Sprintf("heartbeat stale (%s)", age.Round(time.Millisecond))
		return out
	}
	out.State = piBridgeLivenessLive
	return out
}

// readWakePiBridgeLiveness reads agents/<me>/extensions/pi-bridge/
// bridge.liveness and reports it only when it is fresh, live, this
// protocol, and publishes the doorbell capability on the terminal surface.
func readWakePiBridgeLiveness(root string, me string, now time.Time) (wakePiBridgeLiveness, bool) {
	live := inspectWakePiBridgeLiveness(root, me, now)
	if live.State != piBridgeLivenessLive {
		return wakePiBridgeLiveness{}, false
	}
	return live, true
}

// readPiBridgeFacts collects the single on-disk snapshot consumed by
// decidePiBridge for both the wake and inspectWakeHolds (R10).
func readPiBridgeFacts(
	root, me string,
	seatIsPi bool,
	cohortPrefix string,
	liveOverride *wakePiBridgeLiveness,
	owner *wakeOwner,
	ownerProof func(int) error,
	staleReleased bool,
	now time.Time,
) piBridgeFacts {
	var live wakePiBridgeLiveness
	if liveOverride != nil {
		live = *liveOverride
	} else {
		live = inspectWakePiBridgeLiveness(root, me, now)
	}
	doorbellDir := filepath.Join(fsq.AgentBase(root, me), "extensions", "pi-bridge", "doorbell")
	cohortAsk, anyAsk, runningTurn := scanPiBridgeDoorbellDir(doorbellDir, cohortPrefix, live, now)

	proc := resolvePiBridgeProcess(live, cohortAsk, anyAsk, owner)
	procStatus, procDetail := inspectPiBridgeProcessAlive(proc)

	var proofErr error
	if live.State == piBridgeLivenessLive {
		if ownerProof != nil {
			proofErr = ownerProof(live.PID)
		} else {
			proofErr = piBridgeOwnerProofCheck(live.PID, owner)
		}
	}

	return piBridgeFacts{
		SeatIsPi:      seatIsPi,
		Liveness:      live,
		CohortAsk:     cohortAsk,
		AnyAsk:        anyAsk,
		Process:       proc,
		ProcessStatus: procStatus,
		ProcessDetail: procDetail,
		OwnerProofErr: proofErr,
		RunningTurn:   runningTurn,
		StaleReleased: staleReleased,
	}
}

func resolvePiBridgeProcess(live wakePiBridgeLiveness, cohortAsk, anyAsk *piBridgeAskSnapshot, owner *wakeOwner) piBridgeProcessID {
	var proc piBridgeProcessID
	switch {
	case live.PID > 0:
		proc.PID = live.PID
		if owner != nil && owner.PID == live.PID && owner.ProcessStart != "" {
			proc.ProcessStart = owner.ProcessStart
			proc.BootID = owner.BootID
		} else if cohortAsk != nil && cohortAsk.Req.PID == live.PID && cohortAsk.Req.ProcessStart != "" {
			proc.ProcessStart = cohortAsk.Req.ProcessStart
			proc.BootID = cohortAsk.Req.BootID
		} else if anyAsk != nil && anyAsk.Req.PID == live.PID && anyAsk.Req.ProcessStart != "" {
			proc.ProcessStart = anyAsk.Req.ProcessStart
			proc.BootID = anyAsk.Req.BootID
		}
	case cohortAsk != nil && cohortAsk.Req.PID > 0:
		proc = piBridgeProcessID{
			PID:          cohortAsk.Req.PID,
			ProcessStart: cohortAsk.Req.ProcessStart,
			BootID:       cohortAsk.Req.BootID,
		}
		if proc.ProcessStart == "" && owner != nil && owner.PID == proc.PID && owner.ProcessStart != "" {
			proc.ProcessStart = owner.ProcessStart
			proc.BootID = owner.BootID
		}
	case anyAsk != nil && anyAsk.Req.PID > 0:
		proc = piBridgeProcessID{
			PID:          anyAsk.Req.PID,
			ProcessStart: anyAsk.Req.ProcessStart,
			BootID:       anyAsk.Req.BootID,
		}
		if proc.ProcessStart == "" && owner != nil && owner.PID == proc.PID && owner.ProcessStart != "" {
			proc.ProcessStart = owner.ProcessStart
			proc.BootID = owner.BootID
		}
	}
	return proc
}

func scanPiBridgeDoorbellDir(doorbellDir, cohortPrefix string, live wakePiBridgeLiveness, now time.Time) (cohortAsk, anyAsk *piBridgeAskSnapshot, runningTurn bool) {
	entries, err := os.ReadDir(doorbellDir)
	if err != nil {
		return nil, nil, false
	}
	var newestCohortID, newestAnyID string
	var newestCohortMod, newestAnyMod time.Time
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".turn.json") {
			if live.State == piBridgeLivenessLive && piBridgeTurnMatchesLive(filepath.Join(doorbellDir, name), live, now) {
				runningTurn = true
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") ||
			strings.HasSuffix(name, ".decision.json") ||
			strings.HasSuffix(name, ".result.json") ||
			strings.HasSuffix(name, ".cohort.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !wakePiBridgeAttemptShape(id) {
			continue
		}
		var mod time.Time
		if info, err := entry.Info(); err == nil {
			mod = info.ModTime()
		}
		if id > newestAnyID {
			newestAnyID = id
			newestAnyMod = mod
		}
		if (cohortPrefix == "" || strings.HasPrefix(id, cohortPrefix)) && id > newestCohortID {
			newestCohortID = id
			newestCohortMod = mod
		}
	}
	if newestAnyID != "" {
		anyAsk = readPiBridgeAskSnapshot(doorbellDir, newestAnyID, newestAnyMod, now)
	}
	if newestCohortID == newestAnyID {
		cohortAsk = anyAsk
	} else if newestCohortID != "" {
		cohortAsk = readPiBridgeAskSnapshot(doorbellDir, newestCohortID, newestCohortMod, now)
	}
	return cohortAsk, anyAsk, runningTurn
}

func piBridgeTurnMatchesLive(file string, live wakePiBridgeLiveness, now time.Time) bool {
	turn, err := readWakePiBridgeTurnFile(file)
	if err != nil || turn == nil || turn.Phase != "running" {
		return false
	}
	if turn.Generation != live.Generation || turn.PID != live.PID {
		return false
	}
	return now.Before(turn.UpdatedAt.Add(wakePiBridgeAskHold))
}

func readPiBridgeAskSnapshot(doorbellDir, attemptID string, mod time.Time, now time.Time) *piBridgeAskSnapshot {
	snap := &piBridgeAskSnapshot{
		AttemptID: attemptID,
		ModTime:   mod,
	}
	if data, err := os.ReadFile(filepath.Join(doorbellDir, attemptID+".json")); err == nil {
		var req wakePiBridgeRequest
		if json.Unmarshal(data, &req) == nil && req.Protocol == wakePiBridgeProtocol {
			snap.Req = req
			if deadline, err := time.Parse(time.RFC3339Nano, req.Deadline); err == nil {
				snap.Expired = !now.Before(deadline)
				snap.ClaimLost = now.After(deadline.Add(wakePiBridgeAskHold))
			}
		}
	}
	snap.Decision, snap.DecisionReason, snap.DecisionExists = readWakePiBridgeDecisionState(doorbellDir, attemptID)
	if _, err := os.Stat(filepath.Join(doorbellDir, attemptID+".result.json")); err == nil {
		snap.HasResult = true
	}
	return snap
}

// wakePiBridgeAttemptPrefix is the file-name prefix of one cohort's
// attempts, so the wake prunes only its own.
func wakePiBridgeAttemptPrefix(ids []string) string {
	h := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
	return fmt.Sprintf("doorbell-%x-", h[:8])
}

// wakePiBridgeAttemptID mints a fresh attempt id for one cohort attempt:
// the cohort's prefix plus the wake clock's nanoseconds, so repeated
// reminders never collide with an earlier attempt's retained files.
func wakePiBridgeAttemptID(ids []string, now time.Time) string {
	return fmt.Sprintf("%s%d", wakePiBridgeAttemptPrefix(ids), now.UnixNano())
}

type wakePiBridgeRequest struct {
	Protocol       string `json:"protocol"`
	Op             string `json:"op"`
	Attempt        string `json:"attempt"`
	Generation     string `json:"generation"`
	PID            int    `json:"pid"`
	ProcessStart   string `json:"process_start,omitempty"`
	BootID         string `json:"boot_id,omitempty"`
	Deadline       string `json:"deadline"`
	BridgeRevision int    `json:"bridge_revision,omitempty"`
}

type wakePiBridgeDecision struct {
	Protocol string `json:"protocol"`
	Attempt  string `json:"attempt"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// publishWakePiBridgeRequest writes one request whole with create-new
// semantics (the same publication boundary as the receipts). An existing
// file with the same id is never overwritten: the caller moves to the next
// sequence number.
func publishWakePiBridgeRequest(dir string, req wakePiBridgeRequest, beforePublish func() error) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	out := filepath.Join(dir, "doorbell")
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	created, err := fsq.CreateNewFileIf(filepath.Join(out, req.Attempt+".json"), payload, 0o600, beforePublish)
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("doorbell attempt %s already published", req.Attempt)
	}
	return nil
}

// readWakePiBridgeDecision returns the decision for one attempt, "" when
// none is published yet. A foreign or mismatched record reads as absent,
// never as a decision.
func readWakePiBridgeDecision(dir string, attemptID string) (string, string) {
	decision, reason, _ := readWakePiBridgeDecisionState(dir, attemptID)
	return decision, reason
}

// readWakePiBridgeDecisionState reads one decision file and reports
// whether one exists. A file that exists but proves no winner (unreadable,
// foreign) returns present with an empty decision.
func readWakePiBridgeDecisionState(dir string, attemptID string) (string, string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, attemptID+".decision.json"))
	if err != nil {
		return "", "", false
	}
	var dec wakePiBridgeDecision
	if err := json.Unmarshal(data, &dec); err != nil || dec.Protocol != wakePiBridgeProtocol || dec.Attempt != attemptID {
		return "", "", true
	}
	return dec.Decision, dec.Reason, true
}

// piBridgeWithdrawCreate is the exclusive create of the wake's withdrawn
// decision; it is a var so a test can race a late bridge claim into the
// window between the deadline and the create.
var piBridgeWithdrawCreate = fsq.CreateNewFile

func writeWakePiBridgeWithdrawn(dir string, attemptID string) (bool, error) {
	dec := wakePiBridgeDecision{
		Protocol: wakePiBridgeProtocol,
		Attempt:  attemptID,
		Decision: "withdrawn",
	}
	payload, err := json.Marshal(dec)
	if err != nil {
		return false, err
	}
	created, err := piBridgeWithdrawCreate(filepath.Join(dir, "doorbell", attemptID+".decision.json"), payload, 0o600)
	if err != nil {
		return false, err
	}
	return created, nil
}

// runPiBridgeDoorbellAttempt is the wake side of the exchange: ONE ask per
// call, and the call never waits. Every decision passes through decidePiBridge
// over the same on-disk facts inspected by inspectWakeHolds (R6–R11).
func (cfg *wakeConfig) runPiBridgeDoorbellAttempt(_ wakePayload) wakePiBridgeDoorbellResult {
	if cfg == nil || cfg.injectVia != "" ||
		(cfg.injectMode != wakeInjectModeRaw && cfg.injectMode != wakeInjectModePaste) {
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeNotApplicable}
	}
	now := cfg.wakeDoorbellNow()
	live := cfg.piBridgeInspectLiveness(now)
	dir := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge")
	doorbellDir := filepath.Join(dir, "doorbell")
	ids := append([]string(nil), cfg.cohortIDs...)
	sort.Strings(ids)
	cohortKey := strings.Join(ids, "\x00")
	cohortPrefix := wakePiBridgeAttemptPrefix(ids)
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	if cfg.piBridgeCadenceDone == nil {
		cfg.piBridgeCadenceDone = map[string]bool{}
	}

	var liveOverride *wakePiBridgeLiveness
	if cfg.piBridgeLivenessRead != nil {
		liveOverride = &live
	}

	// Compute claim stale-liveness release only when there is an active claimed
	// ask for this cohort; otherwise reset the tracker.
	facts := readPiBridgeFacts(cfg.root, cfg.me, isPiNamedSeat(cfg), cohortPrefix, liveOverride, cfg.wakeOwner, cfg.piBridgeOwnerProof, false, now)
	if facts.CohortAsk != nil && !facts.CohortAsk.HasResult && facts.CohortAsk.Decision == "claimed" {
		facts.StaleReleased = !cfg.piBridgeLiveFresh(cohortKey, facts.Liveness.State == piBridgeLivenessLive, now)
	}
	dec := decidePiBridge(facts)
	return cfg.executePiBridgeDecision(dir, doorbellDir, ids, facts, dec, now)
}

func (cfg *wakeConfig) executePiBridgeDecision(
	dir, doorbellDir string,
	ids []string,
	facts piBridgeFacts,
	dec piBridgeDecision,
	now time.Time,
) wakePiBridgeDoorbellResult {
	askOpen := wakePiBridgeDoorbellResult{outcome: wakePiBridgeAskOpen}
	proofDetail := facts.ProcessDetail
	if facts.OwnerProofErr != nil && dec.branch == "owner_proof_failed" {
		proofDetail = facts.OwnerProofErr.Error()
	}

	switch dec.action {
	case piBridgeActionNotApplicable:
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeNotApplicable}
	case piBridgeActionWaitAsk:
		if facts.CohortAsk != nil && facts.CohortAsk.DecisionExists && facts.CohortAsk.Decision != "" {
			cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		}
		return askOpen
	case piBridgeActionBusyHold:
		if facts.CohortAsk != nil && facts.CohortAsk.DecisionExists {
			cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		}
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold, reason: dec.detail}
	case piBridgeActionUncertainHold:
		if facts.CohortAsk != nil && facts.CohortAsk.DecisionExists {
			cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		}
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeUncertainHold,
			reason:  formatPiBridgeReason(dec.branch, facts.Liveness, proofDetail),
		}
	case piBridgeActionTerminalAllowed:
		if facts.CohortAsk != nil && facts.CohortAsk.DecisionExists {
			cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		}
		return wakePiBridgeDoorbellResult{
			outcome:  wakePiBridgeTerminalAllowed,
			fullLine: dec.fullLine,
			reason:   formatPiBridgeReason(dec.branch, facts.Liveness, proofDetail),
		}
	case piBridgeActionWithdrawAsk:
		attemptID := facts.CohortAsk.AttemptID
		created, err := writeWakePiBridgeWithdrawn(dir, attemptID)
		if err != nil {
			return askOpen
		}
		if created {
			cfg.piBridgeAttemptsProcessed[attemptID] = true
			if facts.ProcessStatus == piBridgeProcessExited {
				return wakePiBridgeDoorbellResult{
					outcome:  wakePiBridgeTerminalAllowed,
					fullLine: true,
					reason:   formatPiBridgeReason("pi_exited", facts.Liveness, facts.ProcessDetail),
				}
			}
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeUncertainHold,
				reason:  formatPiBridgeReason("ask_withdrawn_pi_alive", facts.Liveness, facts.ProcessDetail),
			}
		}
		// Lost the exclusive create: re-read the winning decision and re-decide.
		facts.CohortAsk.Decision, facts.CohortAsk.DecisionReason, facts.CohortAsk.DecisionExists = readWakePiBridgeDecisionState(doorbellDir, attemptID)
		return cfg.executePiBridgeDecision(dir, doorbellDir, ids, facts, decidePiBridge(facts), now)
	case piBridgeActionPresentClaim:
		attemptID := facts.CohortAsk.AttemptID
		if cfg.piBridgeAttemptsProcessed[attemptID] && cfg.piBridgeCadenceDone[attemptID] {
			return wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold, reason: "pi holds the doorbell"}
		}
		cfg.piBridgeCadenceDone[attemptID] = true
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgePresented, attemptID: attemptID}
	case piBridgeActionSupersedeClaim:
		// R11: retire the obsolete generation's attempt and ask the verified
		// live replacement generation at once.
		removeWakePiBridgeGroup(doorbellDir, facts.CohortAsk.AttemptID, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed)
		return cfg.publishPiBridgeAsk(dir, doorbellDir, ids, facts.Liveness, now)
	case piBridgeActionRetireLostClaim:
		attemptID := facts.CohortAsk.AttemptID
		// When bridge.liveness is absent and the process is still alive, keep
		// the ask file on disk so inspectWakeHolds retains the process identity
		// (R10); otherwise retire the dead claim group.
		if facts.Liveness.State != piBridgeLivenessAbsent || facts.ProcessStatus != piBridgeProcessAlive {
			removeWakePiBridgeGroup(doorbellDir, attemptID, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed)
		}
		if facts.ProcessStatus == piBridgeProcessAlive {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeUncertainHold,
				reason:  formatPiBridgeReason("claim_lost_pi_alive", facts.Liveness, facts.ProcessDetail),
			}
		}
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeBusyHold,
			reason:  "pi's doorbell claim retired after pi exited",
		}
	case piBridgeActionPublishAsk:
		return cfg.publishPiBridgeAsk(dir, doorbellDir, ids, facts.Liveness, now)
	default:
		return askOpen
	}
}

func (cfg *wakeConfig) publishPiBridgeAsk(dir, doorbellDir string, ids []string, live wakePiBridgeLiveness, now time.Time) wakePiBridgeDoorbellResult {
	askOpen := wakePiBridgeDoorbellResult{outcome: wakePiBridgeAskOpen}
	pruneWakePiBridgeAttempts(doorbellDir, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, now)
	attemptID := wakePiBridgeAttemptID(ids, now)
	// Attribution is established before the ask is observable: a claim and
	// its result must never exist without their message ids, so the cohort
	// record lands first and a failed write publishes nothing.
	rec := wakePiBridgeCohort{Protocol: wakePiBridgeProtocol, Attempt: attemptID, MessageIDs: ids}
	payload, err := json.Marshal(rec)
	if err != nil {
		return askOpen
	}
	if err := os.MkdirAll(doorbellDir, 0o700); err != nil {
		return askOpen
	}
	if _, err := fsq.CreateNewFile(
		filepath.Join(doorbellDir, attemptID+".cohort.json"),
		payload, 0o600,
	); err != nil {
		return askOpen
	}
	req := wakePiBridgeRequest{
		Protocol:   wakePiBridgeProtocol,
		Op:         "doorbell",
		Attempt:    attemptID,
		Generation: live.Generation,
		PID:        live.PID,
		Deadline:   now.Add(wakePiBridgeDecisionDeadline).UTC().Format(time.RFC3339Nano),
	}
	// R10: stamp the bridge's process start identity into the ask file so
	// both the wake and inspectWakeHolds keep it if bridge.liveness vanishes.
	if cfg.wakeOwner != nil && cfg.wakeOwner.PID == live.PID && cfg.wakeOwner.ProcessStart != "" {
		req.ProcessStart = cfg.wakeOwner.ProcessStart
		req.BootID = cfg.wakeOwner.BootID
	} else if live.PID > 0 {
		if info := inspectWakeProcess(live.PID); info.InspectError == nil && info.Running && info.StartToken != "" {
			req.ProcessStart = info.StartToken
			req.BootID = info.BootID
		}
	}
	if live.BridgeRevision >= wakePiBridgeBusyRevision {
		req.BridgeRevision = wakePiBridgeBusyRevision
	}
	if err := publishWakePiBridgeRequest(dir, req, cfg.checkPeerDispatch); err != nil {
		if isWakeDispatchRefusal(err) {
			return wakePiBridgeDoorbellResult{outcome: wakePiBridgeError, err: err}
		}
		// A fresh id plus an error means the directory is unwritable or a
		// raced peer took the id; nothing is proven, so nothing is typed.
		return askOpen
	}
	return askOpen
}

// piBridgeLiveFresh decides whether the bridge's liveness still backs an
// issued ask. One stale or failed read is inside the heartbeat's noise;
// only staleness that persists past wakePiBridgeStaleRelease releases the
// ask.
func (cfg *wakeConfig) piBridgeLiveFresh(cohortKey string, fresh bool, now time.Time) bool {
	if cfg.piBridgeLiveStaleSince == nil {
		cfg.piBridgeLiveStaleSince = map[string]time.Time{}
	}
	if fresh {
		delete(cfg.piBridgeLiveStaleSince, cohortKey)
		return true
	}
	since, ok := cfg.piBridgeLiveStaleSince[cohortKey]
	if !ok {
		cfg.piBridgeLiveStaleSince[cohortKey] = now
		return true
	}
	if now.Before(since.Add(wakePiBridgeStaleRelease)) {
		return true
	}
	delete(cfg.piBridgeLiveStaleSince, cohortKey)
	return false
}

// removeWakePiBridgeGroup retires one attempt group the wake has proven
// dead: its claim can never produce evidence, so the files go and the
// tracking maps forget it.
func removeWakePiBridgeGroup(dir, attemptID string, seen, processed map[string]bool) {
	for _, suffix := range []string{".json", ".decision.json", ".cohort.json", ".result.json", ".turn.json"} {
		_ = os.Remove(filepath.Join(dir, attemptID+suffix))
	}
	if seen != nil {
		delete(seen, attemptID+".result.json")
	}
	if processed != nil {
		delete(processed, attemptID)
	}
}

func (cfg *wakeConfig) clearPiBridgeHold() {
	if cfg == nil {
		return
	}
	if cfg.piBridgeHoldActive {
		cfg.piBridgeHoldActive = false
		cfg.piBridgeHoldReason = ""
		cfg.doorbell.endHeldNotice()
	}
}

// holdPiBridgeUncertain implements R2: hold input with zero terminal writes,
// log once per hold state change, and notify the owner via the shared
// desktop-notice / attention ladder. Out-of-process callers derive the hold
// directly from existing on-disk state through decidePiBridge — no separate
// hold file is written.
func (cfg *wakeConfig) holdPiBridgeUncertain(output wakePayload, files map[string]os.FileInfo, reason string, now time.Time) error {
	if !cfg.piBridgeHoldActive || cfg.piBridgeHoldReason != reason {
		cfg.piBridgeHoldActive = true
		cfg.piBridgeHoldReason = reason
		_ = writeWakeDiagnostic(cfg, "amq wake: pi bridge uncertain; doorbell held, nothing typed (%s)\n", reason)
	}
	cfg.doorbell.recordDialogHold(now, wakeDialogRecheck)
	persistWakeDoorbellStatusBestEffort(cfg)
	cause := wakeDialogHoldCause{
		marker: true,
		noticeReason: func() string {
			return wakePiBridgeUncertainCause + ". Run in that seat: amq drain --me " + cfg.me + " --for-turn."
		},
	}
	return presentWakeDialogHold(cfg, output, len(files), cause, false)
}

// piBridgeAttemptAccounting advances the cohort's cadence and budget for
// one presented bridge attempt, exactly once: the same ladder and caps
// that pace a typed attempt pace the next independent reminder, so an
// accepted turn that leaves the mail unread is re-asked on the ladder and
// stops at the unchanged-cohort budget.
func (cfg *wakeConfig) piBridgeAttemptAccounting(now time.Time) {
	if len(cfg.doorbell.cohort) > 0 {
		cfg.doorbell.recordAttempt(now)
	}
	persistWakeDoorbellStatusBestEffort(cfg)
}

// collectPiBridgeResults records the doorbell attempts whose evidence
// arrived after the claim. It runs on ordinary wake ticks, not only when
// mail is being delivered, and each result is attributed to the cohort its
// own claim named — never to the mail a later delivery happens to carry.
// The presentation is persisted first, and a result is recorded only after
// its attempt's presentation landed and only when its protocol and attempt
// name match the claim it answers. A result is marked seen only after its
// ledger record landed, so a failed recording is retried on a later tick.
// Control flow never waits.
func (cfg *wakeConfig) collectPiBridgeResults() {
	if cfg == nil {
		return
	}
	dir := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	if cfg.piBridgeResultsSeen == nil {
		cfg.piBridgeResultsSeen = map[string]bool{}
	}
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	// Presentation first: a claimed decision whose presented row is not yet
	// recorded is reconciled here, whatever the current mail is and whether
	// the bridge still looks fresh. The row attributes through the
	// attempt's own publish-time cohort record; the cohort's cadence still
	// advances on the delivery path that plans the attempt.
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".decision.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".decision.json")
		if !wakePiBridgeAttemptShape(id) || cfg.piBridgeAttemptsProcessed[id] {
			continue
		}
		if decision, _, _ := readWakePiBridgeDecisionState(dir, id); decision != "claimed" {
			continue
		}
		ids, idsErr := readWakePiBridgeCohort(dir, id)
		if idsErr != nil || len(ids) == 0 {
			continue // stays unprocessed: recorded on a later tick
		}
		if cfg.recordPiBridgePresentedRow(dir, id, ids) {
			// The claim advances the cohort's cadence and budget exactly
			// once, here, before the group's later retirement: otherwise a
			// fast claim and result are counted in the ledger but never in
			// the wake scheduler, and every decision recheck publishes
			// another ask.
			cfg.piBridgeAttemptAccounting(cfg.wakeDoorbellNow())
		}
	}
	// Then the results, each validated against the claim it answers and
	// recorded only after that claim's presentation row exists.
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".result.json") || cfg.piBridgeResultsSeen[name] {
			continue
		}
		attemptID := strings.TrimSuffix(name, ".result.json")
		var res struct {
			Protocol string `json:"protocol"`
			Accepted bool   `json:"accepted"`
			Attempt  string `json:"attempt"`
			Reason   string `json:"reason"`
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = json.Unmarshal(data, &res)
		}
		if err != nil || res.Protocol != wakePiBridgeProtocol || res.Attempt != attemptID {
			continue
		}
		ids, idsErr := readWakePiBridgeCohort(dir, attemptID)
		if idsErr != nil || len(ids) == 0 {
			continue
		}
		if decision, _, _ := readWakePiBridgeDecisionState(dir, attemptID); decision != "claimed" || !cfg.piBridgeAttemptsProcessed[attemptID] {
			continue
		}
		detail := ""
		if res.Accepted {
			detail = fmt.Sprintf("doorbell attempt %s accepted by pi (message_start)", res.Attempt)
		} else {
			detail = fmt.Sprintf("doorbell attempt %s not delivered: %s", res.Attempt, strings.TrimSpace(res.Reason))
		}
		writer := notificationattempt.NewWriter(cfg.root, cfg.me)
		prepared, prepareErr := writer.Prepare(ids, wakePiBridgeAttemptMode)
		if prepareErr != nil && !notificationattempt.IsRotationOnly(prepareErr) {
			continue // stays unseen: recorded on a later tick
		}
		if resultErr := writer.Result(prepared, notificationattempt.OutcomeWritten, detail); resultErr != nil {
			continue // stays unseen: recorded on a later tick
		}
		cfg.piBridgeResultsSeen[name] = true
	}
	// The tracking maps stay bounded by what is on disk.
	for name := range cfg.piBridgeResultsSeen {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			delete(cfg.piBridgeResultsSeen, name)
		}
	}
	for id := range cfg.piBridgeAttemptsProcessed {
		if _, err := os.Stat(filepath.Join(dir, id+".json")); err != nil {
			delete(cfg.piBridgeAttemptsProcessed, id)
		}
	}
	for id := range cfg.piBridgeCadenceDone {
		if _, err := os.Stat(filepath.Join(dir, id+".json")); err != nil {
			delete(cfg.piBridgeCadenceDone, id)
		}
	}
	now := cfg.wakeDoorbellNow()
	keepLiveAsk := cfg.piBridgeInspectLiveness(now).State == piBridgeLivenessAbsent
	pruneWakePiBridgeAttemptsWithKeep(dir, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, keepLiveAsk, now)
}

// wakePiBridgeCohort is the claim-time association between a doorbell
// attempt and the physical mail it presented; the later-arriving result is
// recorded against exactly these message ids.
type wakePiBridgeCohort struct {
	Protocol   string   `json:"protocol"`
	Attempt    string   `json:"attempt"`
	MessageIDs []string `json:"messageIds"`
}

func readWakePiBridgeCohort(dir string, attemptID string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, attemptID+".cohort.json"))
	if err != nil {
		return nil, err
	}
	var rec wakePiBridgeCohort
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.Protocol != wakePiBridgeProtocol || rec.Attempt != attemptID {
		return nil, fmt.Errorf("cohort record %s does not name its attempt", attemptID)
	}
	return rec.MessageIDs, nil
}

// pruneWakePiBridgeAttempts retires the wake's proven-finished attempt
// groups and bounds them without a slot table. A group is proven finished
// only by a readable decision: refused, failed, a withdrawn create, or a
// claim whose result the ledger recorded; or by being a cohort record whose
// request never published, since no result can name it. An undecided
// request and an unreadable decision stay: the ask still owes them a wake
// action, and the retention cap never evicts an outstanding group.
func pruneWakePiBridgeAttempts(dir string, seen map[string]bool, processed map[string]bool, now time.Time) {
	pruneWakePiBridgeAttemptsWithKeep(dir, seen, processed, false, now)
}

func pruneWakePiBridgeAttemptsWithKeep(dir string, seen map[string]bool, processed map[string]bool, keepNewestLiveProcess bool, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type group struct {
		id       string
		files    []string
		mod      time.Time
		request  bool
		finished bool
	}
	groups := map[string]*group{}
	var order []string
	for _, entry := range entries {
		name := entry.Name()
		id := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, ".json"), ".decision"), ".result"), ".cohort"), ".turn")
		if id == name || !wakePiBridgeAttemptShape(id) {
			continue
		}
		g := groups[id]
		if g == nil {
			g = &group{id: id}
			groups[id] = g
			order = append(order, id)
		}
		g.files = append(g.files, filepath.Join(dir, name))
		if info, err := entry.Info(); err == nil && info.ModTime().After(g.mod) {
			g.mod = info.ModTime()
		}
		switch {
		case strings.HasSuffix(name, ".decision.json"):
			decision, _, _ := readWakePiBridgeDecisionState(dir, id)
			switch decision {
			case "refused", "failed", "withdrawn":
				g.finished = processed != nil && processed[id]
			case "claimed":
				g.finished = seen != nil && seen[id+".result.json"]
			}
		case name == id+".json":
			g.request = true
		}
	}
	// R10: when bridge.liveness is absent, keep the newest ask whose named
	// process is still alive so both the wake and inspectWakeHolds retain its
	// process identity until the heartbeat returns or the process exits.
	keepID := ""
	if keepNewestLiveProcess {
		newestID := ""
		for _, id := range order {
			if groups[id].request && id > newestID {
				newestID = id
			}
		}
		if newestID != "" {
			snap := readPiBridgeAskSnapshot(dir, newestID, time.Time{}, now)
			proc := piBridgeProcessID{PID: snap.Req.PID, ProcessStart: snap.Req.ProcessStart, BootID: snap.Req.BootID}
			if status, _ := inspectPiBridgeProcessAlive(proc); status == piBridgeProcessAlive {
				keepID = newestID
			}
		}
	}
	for _, id := range order {
		g := groups[id]
		if id == keepID {
			g.finished = false
			continue
		}
		if !g.request && !g.finished && len(g.files) == 1 {
			// A cohort record whose request never published: nothing can
			// attribute to it and nothing is owed.
			g.finished = true
		}
	}
	var remove []*group
	for _, id := range order {
		if groups[id].finished {
			remove = append(remove, groups[id])
		}
	}
	// At most the newest wakePiBridgeAttemptKeep finished groups linger;
	// outstanding groups are never evicted.
	if len(remove) > wakePiBridgeAttemptKeep {
		sort.Slice(remove, func(i, j int) bool { return remove[i].mod.After(remove[j].mod) })
		for _, g := range remove[wakePiBridgeAttemptKeep:] {
			g.finished = false
		}
	}
	for _, g := range remove {
		if !g.finished {
			continue
		}
		for _, file := range g.files {
			// A turn attestation outlives its group while it still says
			// running and fresh: the busy hold reads it after the group's
			// other files are spent. An ended attestation, and a running
			// one stale past the ask hold, go with the group.
			if strings.HasSuffix(file, ".turn.json") && keepWakePiBridgeTurnFile(file, now) {
				continue
			}
			_ = os.Remove(file)
		}
		if seen != nil {
			delete(seen, g.id+".result.json")
		}
	}
}

// keepWakePiBridgeTurnFile reports whether a running attestation is still
// live evidence: ended, unreadable, or ask-hold-stale files are spent.
func keepWakePiBridgeTurnFile(file string, now time.Time) bool {
	turn, err := readWakePiBridgeTurnFile(file)
	if err != nil || turn == nil || turn.Phase != "running" {
		return false
	}
	return now.Before(turn.UpdatedAt.Add(wakePiBridgeAskHold))
}

// readWakePiBridgeTurnFile reads one turn attestation file.
func readWakePiBridgeTurnFile(file string) (*wakePiBridgeTurnState, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var turn wakePiBridgeTurnState
	if err := json.Unmarshal(data, &turn); err != nil {
		return nil, err
	}
	if turn.Protocol != wakePiBridgeProtocol || turn.Generation == "" || turn.PID <= 0 || turn.UpdatedAt.IsZero() {
		return nil, fmt.Errorf("turn attestation %q does not validate", filepath.Base(file))
	}
	return &turn, nil
}

// wakePiBridgeAttemptShape bounds an attempt id the way the bridge reader
// does, so a foreign file is never removed.
func wakePiBridgeAttemptShape(id string) bool {
	if !strings.HasPrefix(id, "doorbell-") || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

// wakePiBridgeTurnState is one turn attestation: the extension writes
// phase running when the accepted attempt's turn begins and phase ended
// when it completes. Generation and pid name the pi process that owns the
// running turn, so a replacement process's fresh heartbeat is never held
// by an old record.
type wakePiBridgeTurnState struct {
	Protocol   string    `json:"protocol"`
	Attempt    string    `json:"attempt"`
	Phase      string    `json:"phase"`
	Generation string    `json:"generation"`
	PID        int       `json:"pid"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// recordPiBridgePresented records a claimed attempt as a presented
// doorbell: the cohort's cadence and caps advance exactly as after a typed
// presentation, the submit-only state stays false (nothing was typed), and
// the attempt lands in the wake ledger under its own mode label so trace
// can tell a bridge attempt from a typed one. The claim is never labeled
// accepted: the acceptance evidence is recorded when its result arrives.
func (cfg *wakeConfig) recordPiBridgePresented(now time.Time, currentPending map[string]os.FileInfo, attemptID string) {
	if len(cfg.doorbell.cohort) == 0 {
		cfg.doorbell.arm(currentPending)
	}
	ids, err := readWakePiBridgeCohort(
		filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell"), attemptID,
	)
	if err != nil || len(ids) == 0 {
		ids = cfg.cohortIDs
	}
	if cfg.recordPiBridgePresentedRow(
		filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell"), attemptID, ids,
	) {
		cfg.piBridgeAttemptAccounting(now)
	}
}

// recordPiBridgePresentedRow writes the presented ledger row once per
// attempt, attributed to the ids the attempt's own cohort record names.
// Until the row lands the attempt stays unprocessed, so a failed write is
// retried on a later tick.
func (cfg *wakeConfig) recordPiBridgePresentedRow(dir, attemptID string, ids []string) bool {
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	if cfg.piBridgeAttemptsProcessed[attemptID] || len(ids) == 0 {
		return false
	}
	writer := notificationattempt.NewWriter(cfg.root, cfg.me)
	prepared, prepareErr := writer.Prepare(ids, wakePiBridgeAttemptMode)
	if prepareErr != nil && !notificationattempt.IsRotationOnly(prepareErr) {
		return false
	}
	if err := writer.Result(prepared, notificationattempt.OutcomeWritten,
		fmt.Sprintf("doorbell presented by the pi bridge (attempt %s)", attemptID)); err != nil {
		return false
	}
	cfg.piBridgeAttemptsProcessed[attemptID] = true
	return true
}
