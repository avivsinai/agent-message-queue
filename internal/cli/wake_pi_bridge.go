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
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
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
	wakePiBridgeBusyRevision     = 9
	wakePiBridgeLegacyBusyReason = "pi is busy with other work"
	// wakePiBridgeDoorbellFailureBudget is how many consecutive failed
	// doorbell turns one unread cohort tolerates before the wake stops
	// re-asking the bridge and takes the terminal path once (branch
	// doorbell_turns_failed): a stalled-but-alive turn renews its own
	// busy hold forever, and without a budget the seat looks wakeable
	// for hours while wake re-asks without end and nobody is told.
	wakePiBridgeDoorbellFailureBudget = 3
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
	piBridgeLivenessNotReady     wakePiBridgeLivenessState = "not_ready"
	piBridgeLivenessLive         wakePiBridgeLivenessState = "live"
)

// wakePiBridgeQueuedDoorbell is the generation-scoped queue attestation that
// bridge.liveness publishes after pi.sendMessage(..., {deliverAs: "followUp"})
// succeeds while pi is busy and before the matching message_start fires.
type wakePiBridgeQueuedDoorbell struct {
	Attempt    string
	EnqueuedAt time.Time
}

// wakePiBridgeLiveness is the part of bridge.liveness the doorbell needs.
type wakePiBridgeLiveness struct {
	PID            int
	ProcessStart   string
	Generation     string
	Surface        string
	Doorbell       bool
	BridgeRevision int
	// UrgentSteer is the lowest urgent-steer record revision the bridge serves,
	// or 0 when the bridge may not put a line into a running turn.
	UrgentSteer int
	OpenPrompts int
	// FreshLiveProcess reports a fresh live pi-bridge heartbeat on any surface
	// (including non-TUI rpc/print/json) for advisory-only doctor diagnosis;
	// wake delivery continues to gate strictly on State == piBridgeLivenessLive.
	FreshLiveProcess bool
	State            wakePiBridgeLivenessState
	Age              time.Duration
	Detail           string
	Upgrade          string
	QueuedDoorbell   *wakePiBridgeQueuedDoorbell
}

// piBridgeProcessID names the process a bridge record or doorbell ask belongs to.
type piBridgeProcessID struct {
	PID          int
	ProcessStart string
}

// piBridgeProcessStatus is the single classification of whether a bridge's
// named process is running (R6, R7).
type piBridgeProcessStatus uint8

const (
	piBridgeProcessUnknown    piBridgeProcessStatus = iota // no bridge pid recorded
	piBridgeProcessAlive                                   // process is running with the expected identity
	piBridgeProcessExited                                  // process is proven not running or replaced
	piBridgeProcessUnverified                              // a recorded process could not be confirmed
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
	if !info.Running {
		if info.InspectError != nil {
			return piBridgeProcessUnverified, fmt.Sprintf("bridge pid %d inspect uncertain (%v)", proc.PID, info.InspectError)
		}
		return piBridgeProcessExited, fmt.Sprintf("bridge pid %d exited", proc.PID)
	}
	if proc.ProcessStart != "" {
		if info.StartToken == "" {
			return piBridgeProcessUnverified, fmt.Sprintf("bridge pid %d start identity unavailable", proc.PID)
		}
		if info.StartToken != proc.ProcessStart {
			return piBridgeProcessExited, fmt.Sprintf("bridge pid %d start identity changed", proc.PID)
		}
	}
	return piBridgeProcessAlive, fmt.Sprintf("bridge pid %d alive", proc.PID)
}

// piBridgeOwnerProofCheck verifies that a live bridge is the wake's live
// owner process. Shared by the wake and inspectWakeHolds (R10).
func piBridgeOwnerProofCheck(proc piBridgeProcessID, owner *wakeOwner) error {
	if owner == nil {
		return fmt.Errorf("no wake owner")
	}
	if proc.PID != owner.PID {
		return fmt.Errorf("bridge pid %d is not the wake owner pid %d", proc.PID, owner.PID)
	}
	// A reused PID can match each record in a separate process observation.
	if proc.ProcessStart != "" && owner.ProcessStart != "" && proc.ProcessStart != owner.ProcessStart {
		return fmt.Errorf("bridge and wake owner pid %d have different start identities", proc.PID)
	}
	holder := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
	if state, why := launch.InspectHolder(holder); state != launch.LeaseValid {
		return fmt.Errorf("wake owner pid %d is no longer that process: %s", owner.PID, why)
	}
	return nil
}

// piBridgeAskSnapshot is the on-disk state of one doorbell attempt file group.
type piBridgeAskSnapshot struct {
	AttemptID      string
	Req            wakePiBridgeRequest
	Expired        bool
	RetryBusyDue   bool
	ClaimLost      bool
	Decision       string
	DecisionReason string
	DecisionDetail string
	DecisionExists bool
	HasResult      bool
}

// piBridgeFacts is the single set of on-disk inputs evaluated by decidePiBridge
// for both the wake's delivery path and inspectWakeHolds (R10).
type piBridgeFacts struct {
	SeatIsPi      bool
	OwnerBound    bool
	Liveness      wakePiBridgeLiveness
	CohortAsk     *piBridgeAskSnapshot
	AnyAsk        *piBridgeAskSnapshot
	Process       piBridgeProcessID
	ProcessStatus piBridgeProcessStatus
	ProcessDetail string
	OwnerProofErr error
	RunningTurn   bool
	// DoorbellFailures counts consecutive failed doorbell turns for the
	// wake's current unread cohort (an accepted turn that ended with the
	// mail still unread, or a claimed attempt pi dropped without
	// starting). DoorbellFailed records that the cohort's one terminal
	// doorbell_turns_failed line already fired. Both are wake-side state
	// projected into the facts; zero on every other caller.
	DoorbellFailures int
	DoorbellFailed   bool
}

// piBridgeAction is the pure decision returned by decidePiBridge.
type piBridgeAction uint8

const (
	piBridgeActionNotApplicable   piBridgeAction = iota // non-pi seat, no live pi process
	piBridgeActionPublishAsk                            // verified live bridge ready for a new ask
	piBridgeActionRetryBusy                             // legacy bridge refused busy; ask again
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
	liveVerified := liveFresh && f.ProcessStatus == piBridgeProcessAlive
	if f.ProcessStatus == piBridgeProcessUnverified {
		return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_process_unverified"}
	}
	if liveVerified && f.OwnerProofErr != nil {
		return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "owner_proof_failed"}
	}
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
			if f.Liveness.State == piBridgeLivenessAbsent && f.ProcessStatus == piBridgeProcessAlive {
				return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_absent"}
			}
			reaffirmedQueued := liveVerified &&
				f.Liveness.QueuedDoorbell != nil &&
				f.Liveness.QueuedDoorbell.Attempt == active.AttemptID &&
				!piBridgeClaimSuperseded(active.Req, f.Liveness)
			if (!reaffirmedQueued && active.ClaimLost) || (f.Liveness.State == piBridgeLivenessStale && f.Liveness.Age >= wakePiBridgeStaleRelease) {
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
				return piBridgeDecision{action: piBridgeActionBusyHold, branch: "bridge_queued", detail: "pi bridge already has a queued doorbell"}
			}
			if f.RunningTurn {
				return piBridgeDecision{action: piBridgeActionBusyHold, branch: "bridge_turn_running", detail: "pi's doorbell turn is still running"}
			}
			if liveVerified && active.Decision == "refused" && active.DecisionReason == wakePiBridgeLegacyBusyReason {
				// The refusal is final for its attempt. The next ask gives a
				// host-deliver bridge a chance to deliver once its turn ends.
				if active.RetryBusyDue {
					return piBridgeDecision{action: piBridgeActionRetryBusy, branch: "bridge_busy"}
				}
				return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_busy"}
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
		if f.Liveness.State != piBridgeLivenessAbsent {
			return piBridgeDecision{action: piBridgeActionUncertainHold, branch: "bridge_" + string(f.Liveness.State)}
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
			if f.DoorbellFailed {
				return piBridgeDecision{action: piBridgeActionBusyHold, branch: "doorbell_turns_failed", detail: "pi keeps failing its doorbell turns; the wake re-asks nothing until the mail drains"}
			}
			if f.DoorbellFailures >= wakePiBridgeDoorbellFailureBudget {
				return piBridgeDecision{action: piBridgeActionTerminalAllowed, branch: "doorbell_turns_failed", fullLine: true}
			}
			if !f.OwnerBound {
				return piBridgeDecision{action: piBridgeActionPublishAsk, branch: "bridge_by_mailbox"}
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
	return req.ProcessStart != "" && live.ProcessStart != "" && req.ProcessStart != live.ProcessStart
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
	// Hold identity stays stable as diagnostic details such as heartbeat age change.
	holdCause string
	holdText  piBridgeHoldText
	reason    string
	// attemptID: the claimed attempt, for the ledger detail.
	attemptID string
	// branch: the decision branch that produced this result, for the wake to
	// spend the one doorbell_turns_failed signal only after a confirmed write.
	branch string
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

// wakePiBridgeOwnerStale is how long a liveness record keeps its mailbox
// after its last write. It must match OWNER_STALE_MS in the bridge
// (integrations/pi/amq-bridge.ts), which takes over a record this old.
const wakePiBridgeOwnerStale = 60 * time.Second

// unreadablePiBridgeLiveness classifies a liveness record that cannot be read
// or parsed. A live bridge rewrites its record every 2 seconds, and a
// readable record this old already reads as not live, so an unreadable one
// older than wakePiBridgeOwnerStale reads as absent too. A younger one may be
// a live bridge's and stays unreadable.
func unreadablePiBridgeLiveness(age time.Duration, detail string) wakePiBridgeLiveness {
	if age >= wakePiBridgeOwnerStale {
		return wakePiBridgeLiveness{State: piBridgeLivenessAbsent, Age: age, Detail: "bridge.liveness unreadable past the owner-stale window: " + detail}
	}
	return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Age: age, Detail: detail}
}

// inspectWakePiBridgeLiveness reads agents/<me>/extensions/pi-bridge/
// bridge.liveness and classifies its exact state, age, and revision.
func inspectWakePiBridgeLiveness(root string, me string, now time.Time) wakePiBridgeLiveness {
	file := filepath.Join(root, "agents", me, "extensions", "pi-bridge", "bridge.liveness")
	f, err := os.Open(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return wakePiBridgeLiveness{State: piBridgeLivenessAbsent, Detail: "bridge.liveness absent"}
		}
		return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Detail: err.Error()}
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return wakePiBridgeLiveness{State: piBridgeLivenessUnreadable, Detail: err.Error()}
	}
	age := now.Sub(st.ModTime())
	if age < 0 {
		age = 0
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return unreadablePiBridgeLiveness(age, err.Error())
	}
	var rec struct {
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
	if err := json.Unmarshal(data, &rec); err != nil {
		return unreadablePiBridgeLiveness(age, err.Error())
	}
	out := wakePiBridgeLiveness{
		PID:              rec.PID,
		ProcessStart:     rec.ProcessStart,
		Generation:       rec.SessionGeneration,
		Surface:          rec.Surface,
		Doorbell:         rec.Doorbell,
		BridgeRevision:   rec.BridgeRevision,
		UrgentSteer:      rec.UrgentSteer,
		OpenPrompts:      rec.OpenPrompts,
		FreshLiveProcess: rec.Protocol == wakePiBridgeProtocol && rec.Live && rec.PID > 0 && rec.SessionGeneration != "" && age <= wakePiBridgeHeartbeatMaxAge,
		Age:              age,
	}
	if rec.Protocol != wakePiBridgeProtocol {
		out.State = piBridgeLivenessIncompatible
		out.Detail = "foreign protocol"
		return out
	}
	if !rec.Live {
		// Upgrade is optional display text. Its shape cannot affect delivery.
		_ = json.Unmarshal(rec.Upgrade, &out.Upgrade)
		out.State = piBridgeLivenessShutdown
		out.Detail = "bridge shut down (live=false)"
		return out
	}
	if rec.PID <= 0 || rec.SessionGeneration == "" || rec.Surface != "tui" {
		out.State = piBridgeLivenessIncompatible
		out.Detail = "bridge lacks tui doorbell capability"
		return out
	}
	if !rec.Doorbell && rec.BridgeRevision < wakePiBridgeBusyRevision {
		out.State = piBridgeLivenessIncompatible
		out.Detail = "bridge lacks tui doorbell capability"
		return out
	}
	if age > wakePiBridgeHeartbeatMaxAge {
		out.State = piBridgeLivenessStale
		out.Detail = fmt.Sprintf("heartbeat stale (%s)", age.Round(time.Millisecond))
		return out
	}
	if !rec.Doorbell {
		out.State = piBridgeLivenessNotReady
		out.Detail = "pi has no active model yet"
		return out
	}
	out.State = piBridgeLivenessLive
	if rec.QueuedDoorbell != nil && wakePiBridgeAttemptShape(rec.QueuedDoorbell.Attempt) {
		if enqueuedAt, err := time.Parse(time.RFC3339Nano, rec.QueuedDoorbell.EnqueuedAt); err == nil && !enqueuedAt.After(now.Add(wakeDialogRecheck)) {
			out.QueuedDoorbell = &wakePiBridgeQueuedDoorbell{
				Attempt:    rec.QueuedDoorbell.Attempt,
				EnqueuedAt: enqueuedAt.UTC(),
			}
		}
	}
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

	proc := resolvePiBridgeProcess(live, cohortAsk, anyAsk)
	facts := piBridgeSeatFacts(seatIsPi, live, proc, owner, ownerProof)
	facts.CohortAsk = cohortAsk
	facts.AnyAsk = anyAsk
	facts.RunningTurn = runningTurn
	return facts
}

// piBridgeSeatFacts leaves the group unset so doctor can ask how a new group
// would be delivered. The wake supplies the matching ask after reading the seat.
func piBridgeSeatFacts(seatIsPi bool, live wakePiBridgeLiveness, proc piBridgeProcessID, owner *wakeOwner, ownerProof func(int) error) piBridgeFacts {
	procStatus, procDetail := inspectPiBridgeProcessAlive(proc)

	var proofErr error
	if live.State == piBridgeLivenessLive && owner != nil {
		if ownerProof != nil {
			proofErr = ownerProof(live.PID)
		} else {
			proofErr = piBridgeOwnerProofCheck(proc, owner)
		}
	}

	return piBridgeFacts{
		SeatIsPi:      seatIsPi,
		OwnerBound:    owner != nil,
		Liveness:      live,
		Process:       proc,
		ProcessStatus: procStatus,
		ProcessDetail: procDetail,
		OwnerProofErr: proofErr,
	}
}

func resolvePiBridgeProcess(live wakePiBridgeLiveness, cohortAsk, anyAsk *piBridgeAskSnapshot) piBridgeProcessID {
	if live.State != piBridgeLivenessAbsent {
		return piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart}
	}
	if cohortAsk != nil && cohortAsk.Req.PID > 0 {
		return piBridgeProcessID{PID: cohortAsk.Req.PID, ProcessStart: cohortAsk.Req.ProcessStart}
	}
	if anyAsk != nil {
		return piBridgeProcessID{PID: anyAsk.Req.PID, ProcessStart: anyAsk.Req.ProcessStart}
	}
	return piBridgeProcessID{}
}

func scanPiBridgeDoorbellDir(doorbellDir, cohortPrefix string, live wakePiBridgeLiveness, now time.Time) (cohortAsk, anyAsk *piBridgeAskSnapshot, runningTurn bool) {
	entries, err := os.ReadDir(doorbellDir)
	if err != nil {
		return nil, nil, false
	}
	var newestCohortID, newestAnyID string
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
		if newerPiBridgeAttempt(id, newestAnyID) {
			newestAnyID = id
		}
		if !strings.HasPrefix(id, cohortPrefix) || !newerPiBridgeAttempt(id, newestCohortID) {
			continue
		}
		// Inspection observes the current generation across cohorts. Delivery
		// still sees older claims for its exact cohort so it can retire them.
		if cohortPrefix == "" && live.Generation != "" {
			req := readWakePiBridgeRequest(doorbellDir, id)
			if req.Generation != live.Generation || req.PID != live.PID || piBridgeClaimSuperseded(req, live) {
				continue
			}
		}
		newestCohortID = id
	}
	if newestAnyID != "" {
		anyAsk = readPiBridgeAskSnapshot(doorbellDir, newestAnyID, now)
	}
	if newestCohortID == newestAnyID {
		cohortAsk = anyAsk
	} else if newestCohortID != "" {
		cohortAsk = readPiBridgeAskSnapshot(doorbellDir, newestCohortID, now)
	}
	return cohortAsk, anyAsk, runningTurn
}

// The suffix orders asks across cohorts. The prefix is a hash of message IDs.
func newerPiBridgeAttempt(id, previous string) bool {
	if previous == "" {
		return true
	}
	serial, _ := strconv.ParseInt(id[strings.LastIndexByte(id, '-')+1:], 10, 64)
	prior, _ := strconv.ParseInt(previous[strings.LastIndexByte(previous, '-')+1:], 10, 64)
	return serial > prior || serial == prior && id > previous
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

func readWakePiBridgeRequest(doorbellDir, attemptID string) wakePiBridgeRequest {
	data, err := os.ReadFile(filepath.Join(doorbellDir, attemptID+".json"))
	if err != nil {
		return wakePiBridgeRequest{}
	}
	var req wakePiBridgeRequest
	if json.Unmarshal(data, &req) != nil || req.Protocol != wakePiBridgeProtocol || req.Op != "doorbell" || req.Attempt != attemptID {
		return wakePiBridgeRequest{}
	}
	return req
}

func readPiBridgeAskSnapshot(doorbellDir, attemptID string, now time.Time) *piBridgeAskSnapshot {
	req := readWakePiBridgeRequest(doorbellDir, attemptID)
	snap := &piBridgeAskSnapshot{AttemptID: attemptID, Req: req}
	if deadline, err := time.Parse(time.RFC3339Nano, req.Deadline); err == nil {
		snap.Expired = !now.Before(deadline)
		snap.RetryBusyDue = !now.Before(deadline.Add(wakeDialogRecheck))
		snap.ClaimLost = now.After(deadline.Add(wakePiBridgeAskHold))
	}
	snap.Decision, snap.DecisionReason, snap.DecisionDetail, snap.DecisionExists = readWakePiBridgeDecisionState(doorbellDir, attemptID)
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
	Deadline       string `json:"deadline"`
	BridgeRevision int    `json:"bridge_revision,omitempty"`
}

type wakePiBridgeDecision struct {
	Protocol string `json:"protocol"`
	Attempt  string `json:"attempt"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	Detail   string `json:"detail,omitempty"`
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
	decision, reason, _, _ := readWakePiBridgeDecisionState(dir, attemptID)
	return decision, reason
}

// readWakePiBridgeDecisionState reads one decision file and reports
// whether one exists. A file that exists but proves no winner (unreadable,
// foreign) returns present with an empty decision.
func readWakePiBridgeDecisionState(dir string, attemptID string) (string, string, string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, attemptID+".decision.json"))
	if err != nil {
		return "", "", "", false
	}
	var dec wakePiBridgeDecision
	if err := json.Unmarshal(data, &dec); err != nil || dec.Protocol != wakePiBridgeProtocol || dec.Attempt != attemptID {
		return "", "", "", true
	}
	return dec.Decision, dec.Reason, dec.Detail, true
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
	if !cfg.piBridgeTerminalTransport() {
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeNotApplicable}
	}
	now := cfg.wakeDoorbellNow()
	dir := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge")
	doorbellDir := filepath.Join(dir, "doorbell")
	ids := append([]string(nil), cfg.cohortIDs...)
	sort.Strings(ids)
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	if cfg.piBridgeCadenceDone == nil {
		cfg.piBridgeCadenceDone = map[string]bool{}
	}
	if cfg.piBridgeFailureCounted == nil {
		cfg.piBridgeFailureCounted = map[string]bool{}
	}
	facts := cfg.piBridgeDoorbellFacts(ids, now)
	facts.DoorbellFailures, facts.DoorbellFailed = cfg.piBridgeFailures, cfg.piBridgeFailed
	return cfg.executePiBridgeDecision(dir, doorbellDir, ids, facts, decidePiBridge(facts), now)
}

func (cfg *wakeConfig) piBridgeTerminalTransport() bool {
	return cfg != nil && cfg.injectVia == "" &&
		(cfg.injectMode == wakeInjectModeRaw || cfg.injectMode == wakeInjectModePaste)
}

func (cfg *wakeConfig) piBridgeDoorbellFacts(sortedIDs []string, now time.Time) piBridgeFacts {
	var liveOverride *wakePiBridgeLiveness
	if cfg.piBridgeLivenessRead != nil {
		live := cfg.piBridgeInspectLiveness(now)
		liveOverride = &live
	}
	return readPiBridgeFacts(cfg.root, cfg.me, isPiNamedSeat(cfg), wakePiBridgeAttemptPrefix(sortedIDs),
		liveOverride, cfg.wakeOwner, cfg.piBridgeOwnerProof, now)
}

var errWakePiBridgeWriteHeld = errors.New("pi bridge state holds terminal input")

// wakeTerminalWriteKind classifies a terminal write so the failure-budget
// gate can hold everything that is not part of one doorbell delivery.
type wakeTerminalWriteKind uint8

const (
	// wakeTerminalWriteDoorbell is one write of a doorbell delivery: the
	// line text, its submit prelude, its Enter key, or a partial-write
	// retry of any of those.
	wakeTerminalWriteDoorbell wakeTerminalWriteKind = iota + 1
	// wakeTerminalWriteInterrupt is an interrupt key sent ahead of urgent
	// mail; it aborts the reader's current turn.
	wakeTerminalWriteInterrupt
)

func (cfg *wakeConfig) checkPiBridgeTerminalWrite(kind wakeTerminalWriteKind) (string, error) {
	if !cfg.piBridgeTerminalTransport() || cfg.root == "" || cfg.me == "" {
		return "", nil
	}
	ids := append([]string(nil), cfg.cohortIDs...)
	sort.Strings(ids)
	now := cfg.wakeDoorbellNow()
	facts := cfg.piBridgeDoorbellFacts(ids, now)
	// The gate authorizes every terminal write, not only the budget line:
	// once the one doorbell_turns_failed line is spent, no later write -
	// interrupt keys included - may reach the terminal.
	facts.DoorbellFailures, facts.DoorbellFailed = cfg.piBridgeFailures, cfg.piBridgeFailed
	decision := decidePiBridge(facts)
	switch decision.action {
	case piBridgeActionNotApplicable:
		return "", nil
	case piBridgeActionTerminalAllowed:
		// At the failure budget, before the line is spent, only the
		// doorbell delivery's writes may reach the terminal: an interrupt
		// key here would abort the live pi's turn.
		if decision.branch == "doorbell_turns_failed" && kind != wakeTerminalWriteDoorbell {
			return "", errWakePiBridgeWriteHeld
		}
		return formatPiBridgeReason(decision.branch, facts.Liveness, facts.ProcessDetail), nil
	default:
		return "", errWakePiBridgeWriteHeld
	}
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
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold, holdCause: dec.branch, reason: dec.detail}
	case piBridgeActionUncertainHold:
		detail := ""
		if facts.CohortAsk != nil {
			detail = facts.CohortAsk.DecisionDetail
			if facts.CohortAsk.DecisionExists && dec.branch != "bridge_busy" {
				cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
			}
		}
		return cfg.uncertainHoldResult(dec.branch, detail, formatPiBridgeReason(dec.branch, facts.Liveness, proofDetail), facts)
	case piBridgeActionTerminalAllowed:
		if facts.CohortAsk != nil && facts.CohortAsk.DecisionExists {
			cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		}
		return wakePiBridgeDoorbellResult{
			outcome:  wakePiBridgeTerminalAllowed,
			fullLine: dec.fullLine,
			branch:   dec.branch,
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
				}
			}
			return cfg.uncertainHoldResult("ask_withdrawn_pi_alive", "", formatPiBridgeReason("ask_withdrawn_pi_alive", facts.Liveness, proofDetail), facts)
		}
		// Lost the exclusive create: re-read the winning decision and re-decide.
		facts.CohortAsk.Decision, facts.CohortAsk.DecisionReason, facts.CohortAsk.DecisionDetail, facts.CohortAsk.DecisionExists = readWakePiBridgeDecisionState(doorbellDir, attemptID)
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
		removeWakePiBridgeGroup(doorbellDir, facts.CohortAsk.AttemptID, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, cfg.piBridgeParkedAttempts)
		return cfg.publishPiBridgeAsk(dir, doorbellDir, ids, facts, dec.action, now)
	case piBridgeActionRetireLostClaim:
		attemptID := facts.CohortAsk.AttemptID
		// When bridge.liveness is absent and the process is still alive, keep
		// the ask file on disk so inspectWakeHolds retains the process identity
		// (R10); otherwise retire the dead claim group.
		if facts.Liveness.State != piBridgeLivenessAbsent || facts.ProcessStatus != piBridgeProcessAlive {
			removeWakePiBridgeGroup(doorbellDir, attemptID, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, cfg.piBridgeParkedAttempts)
		}
		if facts.ProcessStatus == piBridgeProcessAlive {
			return cfg.uncertainHoldResult("claim_lost_pi_alive", "", formatPiBridgeReason("claim_lost_pi_alive", facts.Liveness, facts.ProcessDetail), facts)
		}
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeBusyHold,
			reason:  "pi's doorbell claim retired after pi exited",
		}
	case piBridgeActionRetryBusy:
		cfg.piBridgeAttemptsProcessed[facts.CohortAsk.AttemptID] = true
		retry := cfg.publishPiBridgeAsk(dir, doorbellDir, ids, facts, dec.action, now)
		if retry.outcome == wakePiBridgeError {
			return retry
		}
		retry.holdCause = dec.branch
		retry.reason = formatPiBridgeReason(dec.branch, facts.Liveness, proofDetail)
		return retry
	case piBridgeActionPublishAsk:
		return cfg.publishPiBridgeAsk(dir, doorbellDir, ids, facts, dec.action, now)
	default:
		return askOpen
	}
}

// wakePiBridgeDoorbellFailureCohort keys the failure count by the unread
// cohort's id set: a drain empties the set and new mail changes it, so both
// reset the count without extra bookkeeping.
func wakePiBridgeDoorbellFailureCohort(ids []string) string {
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	h := sha256.Sum256([]byte(strings.Join(sorted, "\x00")))
	return fmt.Sprintf("%x", h[:8])
}

func (cfg *wakeConfig) publishPiBridgeAsk(dir, doorbellDir string, ids []string, facts piBridgeFacts, action piBridgeAction, now time.Time) wakePiBridgeDoorbellResult {
	askOpen := wakePiBridgeDoorbellResult{outcome: wakePiBridgeAskOpen}
	live := facts.Liveness
	pruneWakePiBridgeAttempts(doorbellDir, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, cfg.piBridgeParkedAttempts, now)
	attemptID := wakePiBridgeAttemptID(ids, now)
	if cfg.piBridgeParkedAttempts == nil {
		cfg.piBridgeParkedAttempts = map[string]bool{}
	}
	parkedOffer := cfg.doorbell.phase == wakeDoorbellParked &&
		len(cfg.doorbell.cohort) > 0
	// Attribution is established before the ask is observable: a claim and
	// its result must never exist without their message ids, so the cohort
	// record lands first and a failed write publishes nothing.
	rec := wakePiBridgeCohort{Protocol: wakePiBridgeProtocol, Attempt: attemptID, MessageIDs: ids}
	if cfg.piBridgeAttemptCohort == nil {
		cfg.piBridgeAttemptCohort = map[string]string{}
	}
	cfg.piBridgeAttemptCohort[attemptID] = wakePiBridgeDoorbellFailureCohort(ids)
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
	req.ProcessStart = live.ProcessStart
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
	if parkedOffer {
		cfg.piBridgeParkedAttempts[attemptID] = true
		_ = writeWakeDiagnostic(cfg,
			"amq wake: reminders for this unread mail stopped; offered the doorbell to the Pi bridge again\n",
		)
	} else {
		delete(cfg.piBridgeParkedAttempts, attemptID)
	}
	if !facts.OwnerBound && action != piBridgeActionRetryBusy {
		_ = writeWakeDiagnostic(cfg, "amq wake: asked the Pi bridge serving this mailbox (branch=bridge_by_mailbox)\n")
	}
	return askOpen
}

// removeWakePiBridgeGroup retires an attempt whose request can no longer
// produce evidence. Removal starts with the request and reports whether
// it is gone. Only then can the decision and tracking data be forgotten.
func removeWakePiBridgeGroup(dir, attemptID string, seen, processed, parked map[string]bool) bool {
	if err := os.Remove(filepath.Join(dir, attemptID+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for _, suffix := range []string{".decision.json", ".cohort.json", ".result.json", ".turn.json"} {
		_ = os.Remove(filepath.Join(dir, attemptID+suffix))
	}
	if seen != nil {
		delete(seen, attemptID+".result.json")
	}
	if processed != nil {
		delete(processed, attemptID)
	}
	delete(parked, attemptID)
	return true
}

type wakePiBridgeHoldLog struct {
	cause     string
	files     map[string]*wakeFileIdentity
	idsByFile map[string]string
}

func (cfg *wakeConfig) notePiBridgeHold(bridge wakePiBridgeDoorbellResult, pending wakePendingMessages) {
	if bridge.holdCause == "" {
		return
	}
	if cfg.piBridgeHold.cause != bridge.holdCause {
		cfg.logPiBridgeHoldEnd("cause changed to " + bridge.holdCause)
		kind := "busy"
		if bridge.outcome == wakePiBridgeUncertainHold && bridge.holdCause != "bridge_busy" {
			kind = "uncertain"
		}
		_ = writeWakeDiagnostic(cfg, "amq wake: pi bridge %s; doorbell held, nothing typed (%s)\n", kind, bridge.reason)
	}
	hold := wakePiBridgeHoldLog{
		cause:     bridge.holdCause,
		files:     snapshotWakeFileIdentities(pending.eligible),
		idsByFile: make(map[string]string, len(pending.messages)),
	}
	for _, message := range pending.messages {
		hold.idsByFile[message.filename] = message.id
	}
	cfg.piBridgeHold = hold
}

func (cfg *wakeConfig) logPiBridgeHoldEnd(reason string) {
	if cfg.piBridgeHold.cause != "" {
		_ = writeWakeDiagnostic(cfg, "amq wake: pi bridge hold ended: %s (branch=%s)\n", reason, cfg.piBridgeHold.cause)
	}
}

func (cfg *wakeConfig) endPiBridgeHold(reason string) {
	cfg.logPiBridgeHoldEnd(reason)
	cfg.piBridgeHold = wakePiBridgeHoldLog{}
	cfg.endPiBridgeHoldNotice()
}

func (cfg *wakeConfig) reconcilePiBridgeHold(physical map[string]os.FileInfo) {
	hold := &cfg.piBridgeHold
	if hold.cause == "" {
		return
	}
	reason := "cause changed (held mail replaced)"
	for filename, identity := range hold.files {
		info, found := physical[filename]
		if !found {
			reason = "mail drained"
		} else if identity == nil || info == nil || matchesWakeFileIdentity(*identity, info) {
			continue
		}
		delete(hold.files, filename)
		delete(hold.idsByFile, filename)
	}
	if len(hold.files) == 0 {
		cfg.endPiBridgeHold(reason)
	}
}

// An accepted ask must cover every message still held. An inbox scan removes
// drained and replaced files before a new ask is published for the remainder.
func (hold wakePiBridgeHoldLog) deliveredBy(ids []string) bool {
	for filename := range hold.files {
		id := hold.idsByFile[filename]
		if _, found := slices.BinarySearch(ids, id); id == "" || !found {
			return false
		}
	}
	return len(hold.files) != 0
}

func (cfg *wakeConfig) endPiBridgeHoldNotice() {
	if cfg.piBridgeHoldActive {
		cfg.piBridgeHoldActive = false
		cfg.doorbell.endHeldNotice()
	}
}

func wakeOwnerProcessAlive(owner *wakeOwner) bool {
	if owner == nil || owner.PID <= 0 {
		return false
	}
	info := inspectWakeProcess(owner.PID)
	if !info.Running {
		return false
	}
	if owner.ProcessStart != "" && info.StartToken != owner.ProcessStart {
		return false
	}
	if owner.BootID != "" && launch.CompareBootID(owner.BootID, info.BootID) != launch.BootIDMatch {
		return false
	}
	return true
}

func (cfg *wakeConfig) uncertainHoldResult(branch, detail, reason string, facts piBridgeFacts) wakePiBridgeDoorbellResult {
	return wakePiBridgeDoorbellResult{
		outcome:   wakePiBridgeUncertainHold,
		holdCause: branch,
		holdText:  piBridgeHoldTextFor(cfg.me, branch, detail, facts, cfg.wakeOwner, wakeOwnerProcessAlive(cfg.wakeOwner)),
		reason:    reason,
	}
}

// Uncertain or legacy-busy holds use the shared attention ladder, which
// is paced independently of log transitions.
func (cfg *wakeConfig) holdPiBridgeUncertain(output wakePayload, files map[string]os.FileInfo, now time.Time, text piBridgeHoldText) error {
	cfg.piBridgeHoldActive = true
	cfg.doorbell.recordDialogHold(now, wakeDialogRecheck)
	persistWakeDoorbellStatusBestEffort(cfg)
	cause := wakeDialogHoldCause{
		marker: true,
		noticeReason: func() string {
			return strings.TrimSuffix(text.cause, ".") + ". " + strings.TrimSuffix(text.remedy, ".") + "."
		},
	}
	return presentWakeDialogHold(cfg, output, len(files), cause, false)
}

type piBridgeHoldText struct {
	cause, release, remedy string
}

func piBridgeHoldTextFor(handle, branch, detail string, facts piBridgeFacts, owner *wakeOwner, ownerAlive bool) piBridgeHoldText {
	switch branch {
	case "bridge_not_ready":
		return piBridgeHoldText{
			cause:   "pi has no active model yet; select a model in pi to release this hold",
			release: "Selecting a model in pi or restarting the seat releases this hold.",
			remedy:  "Select a model in pi. AMQ wake rechecks the bridge automatically.",
		}
	case "bridge_busy":
		cause := "pi is in a turn; mail is delivered when the turn ends"
		if detail = strings.TrimSpace(detail); detail != "" {
			cause = "pi is busy: " + detail
		}
		return piBridgeHoldText{
			cause:   cause,
			release: "After pi accepts work again, the wake retries the bridge automatically.",
			remedy:  "Run in that seat to read mail now: amq drain --me " + handle + " --for-turn",
		}
	case "owner_proof_failed":
		ownerPID := 0
		if owner != nil {
			ownerPID = owner.PID
		}
		if facts.Liveness.PID > 0 && ownerPID > 0 && facts.Liveness.PID != ownerPID && facts.ProcessStatus == piBridgeProcessAlive && ownerAlive {
			return piBridgeHoldText{
				cause:   fmt.Sprintf("another pi program owns this handle's live bridge: bridge pid %d, wake owner pid %d", facts.Liveness.PID, ownerPID),
				release: "Close one of the two programs that use this handle; the remaining bridge and wake must have the same owner.",
				remedy:  "Close one of the two programs. In the intended seat, read mail now with: amq drain --me " + handle + " --for-turn",
			}
		}
		cause := "the live pi bridge does not belong to the wake owner"
		if facts.OwnerProofErr != nil {
			cause = facts.OwnerProofErr.Error()
		}
		return piBridgeHoldText{
			cause:   cause,
			release: "A live bridge whose owner matches the wake releases this hold.",
			remedy:  "Inspect both process identities with: amq wake check --me " + handle + " --json",
		}
	default:
		return piBridgeHoldText{
			cause:   wakePiBridgeUncertainCause,
			release: "The pi turn ending, the bridge heartbeat recovering, or the seat restarting releases this hold.",
			remedy:  "Run in that seat: amq drain --me " + handle + " --for-turn",
		}
	}
}

// piBridgeAttemptAccounting advances the cohort's cadence and budget for
// one presented bridge attempt. A parked offer belongs to its published
// cohort, so a late claim cannot consume a revived cohort's ordinary budget.
func (cfg *wakeConfig) piBridgeAttemptAccounting(now time.Time, attemptID string) {
	if len(cfg.doorbell.cohort) > 0 {
		switch {
		case !cfg.piBridgeParkedAttempts[attemptID]:
			cfg.doorbell.recordAttempt(now)
		case cfg.doorbell.phase == wakeDoorbellParked:
			cfg.doorbell.recordParkedOffer(now)
		}
	}
	persistWakeDoorbellStatusBestEffort(cfg)
}

// notePiBridgeFailure counts one failed doorbell turn for the attempt's own
// cohort, keyed by its publish-time cohort record and only while that cohort
// is still the wake's unread mail. The count resets when the unread cohort
// changes or drains, and each attempt counts once. The map is created where
// it is first written: a fresh wake process reaches this path before any
// decision pass has run.
func (cfg *wakeConfig) notePiBridgeFailure(ids []string, attemptID string) {
	if cfg.piBridgeFailureCounted == nil {
		cfg.piBridgeFailureCounted = map[string]bool{}
	}
	// The failure counts toward the attempt's own cohort, and only while
	// that cohort is still the wake's unread mail: a late result over mail
	// that drained says nothing about the cohort being asked now.
	if cohort := wakePiBridgeDoorbellFailureCohort(ids); cohort != cfg.piBridgeFailureCohort {
		return
	}
	if cfg.piBridgeFailed || cfg.piBridgeFailureCounted[attemptID] {
		return
	}
	cfg.piBridgeFailureCounted[attemptID] = true
	cfg.piBridgeFailures++
	delete(cfg.piBridgeAttemptCohort, attemptID)
}

// notePiBridgeFailureByKey counts a failure whose cohort key was recorded
// when the ask was published, for an attempt whose cohort record is already
// spent. It counts only while that key is still the unread cohort.
func (cfg *wakeConfig) notePiBridgeFailureByKey(cohortKey, attemptID string) {
	if cfg.piBridgeFailureCounted == nil {
		cfg.piBridgeFailureCounted = map[string]bool{}
	}
	if cohortKey != cfg.piBridgeFailureCohort {
		delete(cfg.piBridgeAttemptCohort, attemptID)
		return
	}
	if cfg.piBridgeFailed || cfg.piBridgeFailureCounted[attemptID] {
		delete(cfg.piBridgeAttemptCohort, attemptID)
		return
	}
	cfg.piBridgeFailureCounted[attemptID] = true
	cfg.piBridgeFailures++
	delete(cfg.piBridgeAttemptCohort, attemptID)
}

// collectPiBridgeResults records the doorbell attempts whose evidence
// arrived after the claim. It runs on ordinary wake ticks, not only when
// mail is being delivered, and each result is attributed to the cohort its
// own claim named — never to the mail a later delivery happens to carry.
// The presentation is persisted first, and a result is recorded only after
// its attempt's presentation landed and only when its protocol and attempt
// name match the claim it answers. A result is marked seen only after its
// ledger record landed, so a failed recording is retried on a later tick.
// Control flow never waits. It reports whether it recorded a claim.
func (cfg *wakeConfig) collectPiBridgeResults() (claimed bool) {
	if cfg == nil {
		return false
	}
	dir := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	if cfg.piBridgeResultsSeen == nil {
		cfg.piBridgeResultsSeen = map[string]bool{}
	}
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	// A drain or changed mail changes the unread cohort: its failure count
	// belongs to the old cohort and resets here, on the same tick that would
	// count new evidence.
	if key := wakePiBridgeDoorbellFailureCohort(cfg.cohortIDs); key != cfg.piBridgeFailureCohort {
		cfg.piBridgeFailureCohort = key
		cfg.piBridgeFailures = 0
		cfg.piBridgeFailed = false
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
		if decision, _, _, _ := readWakePiBridgeDecisionState(dir, id); decision != "claimed" {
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
			cfg.piBridgeAttemptAccounting(cfg.wakeDoorbellNow(), id)
			claimed = true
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
		if decision, _, _, _ := readWakePiBridgeDecisionState(dir, attemptID); decision != "claimed" || !cfg.piBridgeAttemptsProcessed[attemptID] {
			continue
		}
		detail := ""
		if res.Accepted {
			detail = fmt.Sprintf("doorbell attempt %s accepted by pi (message_start)", res.Attempt)
		} else {
			detail = fmt.Sprintf("doorbell attempt %s not delivered: %s", res.Attempt, strings.TrimSpace(res.Reason))
		}
		writer := cfg.notificationWriter()
		prepared, prepareErr := writer.Prepare(ids, wakePiBridgeAttemptMode)
		if prepareErr != nil && !notificationattempt.IsRotationOnly(prepareErr) {
			continue // stays unseen: recorded on a later tick
		}
		if resultErr := writer.Result(prepared, notificationattempt.OutcomeWritten, detail); resultErr != nil {
			continue // stays unseen: recorded on a later tick
		}
		cfg.piBridgeResultsSeen[name] = true
		if res.Accepted {
			if cfg.piBridgeHold.deliveredBy(ids) {
				cfg.endPiBridgeHold("delivered through the Pi bridge")
			}
		} else {
			// pi dropped the claimed doorbell without starting it: one
			// failed turn over this attempt's own cohort, while the
			// collector still has the evidence on disk.
			cfg.notePiBridgeFailure(ids, attemptID)
		}
	}
	// A claimed turn's ended attestation is the other drop evidence. The
	// collector reads it before the prune below spends the group, so a turn
	// longer than one collection interval still counts.
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".turn.json") {
			continue
		}
		attemptID := strings.TrimSuffix(name, ".turn.json")
		if cfg.piBridgeFailureCounted[attemptID] {
			continue
		}
		turn, err := readWakePiBridgeTurnFile(filepath.Join(dir, name))
		if err != nil || turn == nil || turn.Phase != "ended" {
			continue
		}
		ids, idsErr := readWakePiBridgeCohort(dir, attemptID)
		if idsErr == nil && len(ids) > 0 {
			cfg.notePiBridgeFailure(ids, attemptID)
			continue
		}
		// The group is already spent (its acceptance was recorded): the
		// ended attestation outlives it, and attribution falls back to the
		// key recorded when the ask was published.
		if cohort, ok := cfg.piBridgeAttemptCohort[attemptID]; ok {
			cfg.notePiBridgeFailureByKey(cohort, attemptID)
		}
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
	for id := range cfg.piBridgeFailureCounted {
		_, reqErr := os.Stat(filepath.Join(dir, id+".json"))
		_, turnErr := os.Stat(filepath.Join(dir, id+".turn.json"))
		if reqErr != nil && turnErr != nil {
			delete(cfg.piBridgeFailureCounted, id)
		}
	}
	for id := range cfg.piBridgeAttemptCohort {
		_, reqErr := os.Stat(filepath.Join(dir, id+".json"))
		_, turnErr := os.Stat(filepath.Join(dir, id+".turn.json"))
		if reqErr != nil && turnErr != nil {
			delete(cfg.piBridgeAttemptCohort, id)
		}
	}
	now := cfg.wakeDoorbellNow()
	keepLiveAsk := cfg.piBridgeInspectLiveness(now).State == piBridgeLivenessAbsent
	pruneWakePiBridgeAttemptsWithKeep(dir, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, keepLiveAsk, cfg.piBridgeParkedAttempts, now)
	return claimed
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
// request never published, since no result can name it. An expired refusal
// also retires once a newer ask for the same bridge identity exists. An undecided
// request and an unreadable decision stay: the ask still owes them a wake
// action, and the retention cap never evicts an outstanding group.
func pruneWakePiBridgeAttempts(dir string, seen map[string]bool, processed, parked map[string]bool, now time.Time) {
	pruneWakePiBridgeAttemptsWithKeep(dir, seen, processed, false, parked, now)
}

func pruneWakePiBridgeAttemptsWithKeep(dir string, seen map[string]bool, processed map[string]bool, keepNewestLiveProcess bool, parked map[string]bool, now time.Time) {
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
		refused  bool
	}
	groups := map[string]*group{}
	var order []string
	hasRefusal := false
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
			decision, _, _, _ := readWakePiBridgeDecisionState(dir, id)
			switch decision {
			case "refused", "failed", "withdrawn":
				g.finished = processed != nil && processed[id]
				g.refused = decision == "refused"
				hasRefusal = hasRefusal || g.refused
			case "claimed":
				g.finished = seen != nil && seen[id+".result.json"]
			}
		case name == id+".json":
			g.request = true
		}
	}
	if hasRefusal {
		type generation struct {
			id, processStart string
			pid              int
		}
		newest := map[generation]string{}
		requests := map[string]wakePiBridgeRequest{}
		key := func(req wakePiBridgeRequest) generation {
			return generation{req.Generation, req.ProcessStart, req.PID}
		}
		for _, id := range order {
			if !groups[id].request {
				continue
			}
			req := readWakePiBridgeRequest(dir, id)
			if req.Generation == "" || req.PID <= 0 {
				continue
			}
			requests[id] = req
			if target := key(req); newerPiBridgeAttempt(id, newest[target]) {
				newest[target] = id
			}
		}
		// Retire a superseded refusal before its successor can be forgotten.
		// The request stays ineligible for bridge claims after its deadline.
		for id, req := range requests {
			successor := newest[key(req)]
			if !groups[id].refused || id == successor {
				continue
			}
			deadline, err := time.Parse(time.RFC3339Nano, req.Deadline)
			if err != nil || now.UnixMilli() <= deadline.UnixMilli() || !removeWakePiBridgeGroup(dir, id, seen, processed, parked) {
				groups[id].finished = false
				groups[successor].finished = false
				continue
			}
			delete(groups, id)
		}
		order = slices.DeleteFunc(order, func(id string) bool { return groups[id] == nil })
	}
	// R10: when bridge.liveness is absent, keep the newest ask whose named
	// process is still alive so both the wake and inspectWakeHolds retain its
	// process identity until the heartbeat returns or the process exits.
	keepID := ""
	if keepNewestLiveProcess {
		newestID := ""
		for _, id := range order {
			if groups[id].request && newerPiBridgeAttempt(id, newestID) {
				newestID = id
			}
		}
		if newestID != "" {
			req := readWakePiBridgeRequest(dir, newestID)
			proc := piBridgeProcessID{PID: req.PID, ProcessStart: req.ProcessStart}
			if status, _ := inspectPiBridgeProcessAlive(proc); status == piBridgeProcessAlive || status == piBridgeProcessUnverified {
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
		delete(parked, g.id)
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

func readWakePiBridgeAcceptedAt(doorbellDir, attemptID string, now time.Time) (time.Time, bool) {
	data, err := os.ReadFile(filepath.Join(doorbellDir, attemptID+".result.json"))
	if err != nil {
		return time.Time{}, false
	}
	var res struct {
		Protocol string `json:"protocol"`
		Accepted bool   `json:"accepted"`
		Attempt  string `json:"attempt"`
		At       string `json:"at"`
	}
	if json.Unmarshal(data, &res) != nil || res.Protocol != wakePiBridgeProtocol || res.Attempt != attemptID || !res.Accepted {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, res.At)
	if err != nil || at.After(now.Add(wakeDialogRecheck)) {
		return time.Time{}, false
	}
	return at.UTC(), true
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
		cfg.piBridgeAttemptAccounting(now, attemptID)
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
	writer := cfg.notificationWriter()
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
