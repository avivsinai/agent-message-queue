// The pi bridge doorbell: one wake delivery face for a pi seat whose bridge
// (integrations/pi/amq-bridge.ts, revision 9) serves the doorbell exchange.
// A seat with a live bridge is never typed into: idle or busy, the bridge
// claims the doorbell for its generation and hands it to pi with followUp
// delivery (R1). When bridge state is uncertain while the pi process is alive,
// the wake holds input and exposes the hold through inspectWakeHolds (R2).
// Only a pi-family seat with no bridge loaded or whose pi process has exited
// reaches the terminal path, once per cohort and with a named bypass reason
// in both the wake log and attempt ledger (R3, R4). See
// docs/pi-bridge-protocol.md and docs/wake-doorbell-acknowledgement.md.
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
	// is the adapter's staleness bound, and the wake uses the same.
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

// errWakePiOwnerExited lets unit tests distinguish a dead pi owner process
// from a missing/failed owner proof while pi is still alive.
var errWakePiOwnerExited = errors.New("wake owner pid exited")

// wakePiBridgeLivenessState classifies bridge.liveness on disk so the wake can
// tell "no bridge loaded" (R3) from "uncertain/stale bridge" (R2).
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

// wakePiBridgeOutcome is the named decision of one pi-bridge doorbell pass.
// There is no silent zero-value fall-through to terminal typing (R4).
type wakePiBridgeOutcome uint8

const (
	wakePiBridgeNotApplicable   wakePiBridgeOutcome = iota // non-pi harness or unsupported transport
	wakePiBridgeAskOpen                                    // ask published or awaiting bridge decision
	wakePiBridgePresented                                  // bridge claimed the doorbell
	wakePiBridgeBusyHold                                   // bridge live with queued or running doorbell
	wakePiBridgeUncertainHold                              // R2: bridge uncertain or older busy bridge while pi is alive
	wakePiBridgeTerminalAllowed                            // R3: no bridge loaded or pi exited; terminal write carries reason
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

// hasPiBridgeEvidence reports whether this mailbox has a pi bridge (on disk,
// previously seen live in this wake, or via test seam), regardless of what
// --harness says (a renamed pi build can run with --harness other).
func hasPiBridgeEvidence(cfg *wakeConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.piBridgeEverLive || cfg.piBridgeLivenessRead != nil {
		return true
	}
	path := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "bridge.liveness")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return true
	}
	return false
}

// isPiNamedSeat reports whether the seat is explicitly named as pi (used only
// when no bridge exists on disk so R3/R4 apply to bridgeless pi seats without
// touching non-pi harnesses per R5).
func isPiNamedSeat(cfg *wakeConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.harness != "" {
		return cfg.harness == harness.Pi
	}
	if identity, err := agentidentity.Read(cfg.root, cfg.me); err == nil && identity.Harness == harness.Pi {
		return true
	}
	return false
}

// piBridgeReadLiveness inspects bridge.liveness through the test seam when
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
		if cfg.piBridgeEverLive {
			return wakePiBridgeLiveness{State: piBridgeLivenessStale, Detail: "heartbeat stale"}
		}
		return wakePiBridgeLiveness{State: piBridgeLivenessAbsent, Detail: "bridge.liveness absent"}
	}
	return inspectWakePiBridgeLiveness(cfg.root, cfg.me, now)
}

func (cfg *wakeConfig) piBridgeOwnerProofFor(pid int) error {
	if cfg.piBridgeOwnerProof != nil {
		return cfg.piBridgeOwnerProof(pid)
	}
	owner := cfg.wakeOwner
	if owner == nil {
		return fmt.Errorf("no wake owner")
	}
	if pid != owner.PID {
		return fmt.Errorf("bridge pid %d is not the wake owner pid %d", pid, owner.PID)
	}
	holder := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
	if state, why := launch.InspectHolder(holder); state != launch.LeaseValid {
		return fmt.Errorf("wake owner pid %d is no longer that process: %s", owner.PID, why)
	}
	return nil
}

// piBridgeOwnerAlive reports whether the seat's pi process is still alive (or
// cannot be proven exited — fail-closed for R2).
func (cfg *wakeConfig) piBridgeOwnerAlive() (bool, string) {
	owner := cfg.wakeOwner
	if owner == nil {
		return false, "no wake owner"
	}
	if cfg.piBridgeOwnerProof != nil {
		err := cfg.piBridgeOwnerProof(owner.PID)
		if err == nil {
			return true, fmt.Sprintf("owner pid %d alive", owner.PID)
		}
		if errors.Is(err, errWakePiOwnerExited) || strings.Contains(strings.ToLower(err.Error()), "exited") {
			return false, err.Error()
		}
		// Proof failure while process absence is unproven: fail closed (alive/uncertain).
		return true, fmt.Sprintf("owner proof failed (%v)", err)
	}
	holder := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
	state, why := launch.InspectHolder(holder)
	switch state {
	case launch.LeaseValid:
		return true, fmt.Sprintf("owner pid %d alive", owner.PID)
	case launch.LeaseStale:
		return false, fmt.Sprintf("owner pid %d exited (%s)", owner.PID, why)
	default:
		return true, fmt.Sprintf("owner pid %d uncertain (%s)", owner.PID, why)
	}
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

// writeWakePiBridgeWithdrawn publishes the wake's decision for one attempt
// with create-new semantics, and reports whether this call created it: the
// create result is the only authority to take the terminal path. A decision
// is never deleted or rewritten.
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
// call, and the call never waits. Every return path carries a named outcome
// (R4): non-pi seats return wakePiBridgeNotApplicable; a live bridge claims
// idle or busy (R1); an uncertain bridge while the pi process is alive returns
// wakePiBridgeUncertainHold (R2); only a pi seat with no bridge loaded or whose
// pi process has exited returns wakePiBridgeTerminalAllowed with a structured
// reason naming the branch, heartbeat age, and owner-proof result (R3, R4).
func (cfg *wakeConfig) runPiBridgeDoorbellAttempt(output wakePayload) wakePiBridgeDoorbellResult {
	if cfg == nil || cfg.injectVia != "" ||
		(cfg.injectMode != wakeInjectModeRaw && cfg.injectMode != wakeInjectModePaste) ||
		(!hasPiBridgeEvidence(cfg) && !isPiNamedSeat(cfg)) {
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeNotApplicable}
	}
	now := cfg.wakeDoorbellNow()
	live := cfg.piBridgeInspectLiveness(now)
	liveFresh := live.State == piBridgeLivenessLive
	if liveFresh {
		cfg.piBridgeEverLive = true
	}
	askOpen := wakePiBridgeDoorbellResult{outcome: wakePiBridgeAskOpen}
	dir := filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge")
	ids := append([]string(nil), cfg.cohortIDs...)
	sort.Strings(ids)
	cohortKey := strings.Join(ids, "\x00")
	doorbellDir := filepath.Join(dir, "doorbell")
	if cfg.piBridgeAttemptsProcessed == nil {
		cfg.piBridgeAttemptsProcessed = map[string]bool{}
	}
	if cfg.piBridgeCadenceDone == nil {
		cfg.piBridgeCadenceDone = map[string]bool{}
	}

	// An issued ask is authoritative whatever the mail and liveness gates
	// say: reconcile it from disk before any new-ask gate runs.
	pending, found := newestWakePiBridgeCohortAttempt(doorbellDir, wakePiBridgeAttemptPrefix(ids))
	if found {
		return cfg.reconcilePiBridgeAsk(dir, doorbellDir, pending, cohortKey, live, liveFresh, now, output)
	}

	alive, proofDetail := cfg.piBridgeOwnerAlive()
	if !liveFresh {
		// R3: no bridge ever loaded on this seat.
		if live.State == piBridgeLivenessAbsent && !cfg.piBridgeEverLive {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeTerminalAllowed,
				reason:  formatPiBridgeReason("no_bridge", live, proofDetail),
			}
		}
		// R3: pi process has exited (replaced by a shell or gone).
		if !alive && (cfg.wakeOwner != nil || live.State == piBridgeLivenessShutdown) {
			return wakePiBridgeDoorbellResult{
				outcome:  wakePiBridgeTerminalAllowed,
				fullLine: true,
				reason:   formatPiBridgeReason("pi_exited", live, proofDetail),
			}
		}
		// R2: bridge state is uncertain (stale, unreadable, incompatible, or
		// shut down mid-reload) while the pi process is alive (or missing owner
		// proof with a live/stale bridge record present): HOLD, type nothing.
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeUncertainHold,
			reason:  formatPiBridgeReason("bridge_"+string(live.State), live, proofDetail),
		}
	}
	if err := cfg.piBridgeOwnerProofFor(live.PID); err != nil {
		// R2: fresh bridge heartbeat but owner proof failed/missing: HOLD, type nothing.
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeUncertainHold,
			reason:  formatPiBridgeReason("owner_proof_failed", live, err.Error()),
		}
	}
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

// reconcilePiBridgeAsk finishes one issued ask from its on-disk decision:
// a claim holds until its result lands or the claim is proven lost, a refusal
// on a live bridge holds (never falling back to terminal typing), an expired
// silence withdraws and holds while pi is alive (falling back only if pi
// exited), and an unreadable decision holds with zero typing.
func (cfg *wakeConfig) reconcilePiBridgeAsk(dir, doorbellDir, pending, cohortKey string, live wakePiBridgeLiveness, liveFresh bool, now time.Time, _ wakePayload) wakePiBridgeDoorbellResult {
	askOpen := wakePiBridgeDoorbellResult{outcome: wakePiBridgeAskOpen}
	alive, proofDetail := cfg.piBridgeOwnerAlive()
	decision, reason, present := readWakePiBridgeDecisionState(doorbellDir, pending)
	if !present {
		// The ask is still open. Past the request deadline the exclusive
		// create of "withdrawn" settles this attempt. If it loses the
		// race, honor the bridge's decision.
		if !wakePiBridgeRequestExpired(filepath.Join(doorbellDir, pending+".json"), now) {
			return askOpen
		}
		created, err := writeWakePiBridgeWithdrawn(dir, pending)
		if created {
			cfg.piBridgeAttemptsProcessed[pending] = true
			if alive || cfg.piBridgeTurnHoldsBusy(live, liveFresh, now) {
				return wakePiBridgeDoorbellResult{
					outcome: wakePiBridgeUncertainHold,
					reason:  formatPiBridgeReason("ask_withdrawn_pi_alive", live, proofDetail),
				}
			}
			return wakePiBridgeDoorbellResult{
				outcome:  wakePiBridgeTerminalAllowed,
				fullLine: true,
				reason:   formatPiBridgeReason("ask_withdrawn_pi_exited", live, proofDetail),
			}
		}
		if err != nil {
			return askOpen
		}
		decision, reason = readWakePiBridgeDecision(doorbellDir, pending)
		present = decision != ""
	}
	if !present {
		// A decision file exists but proves no winner (unreadable,
		// foreign): type nothing this pass; the decision is never rewritten.
		cfg.piBridgeAttemptsProcessed[pending] = true
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeUncertainHold,
			reason:  formatPiBridgeReason("unreadable_decision", live, proofDetail),
		}
	}
	switch decision {
	case "claimed":
		return cfg.reconcilePiBridgeClaim(doorbellDir, pending, cohortKey, live, liveFresh, alive, proofDetail, now)
	case "refused", "failed":
		cfg.piBridgeAttemptsProcessed[pending] = true
		// R1: rev-9 bridge already has a queued doorbell for this generation,
		// or pi attests the doorbell's own turn is still running — healthy
		// quiet hold with zero terminal writes.
		if strings.Contains(strings.ToLower(reason), "already queued") {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeBusyHold,
				reason:  "pi bridge already has a queued doorbell",
			}
		}
		if cfg.piBridgeTurnHoldsBusy(live, liveFresh, cfg.wakeDoorbellNow()) {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeBusyHold,
				reason:  "pi's doorbell turn is still running",
			}
		}
		// R1 & R2: the 15 s terminal fallback is removed for a live bridge.
		// An older (rev <= 8) bridge that refuses busy, or any refusal/failure
		// while pi is alive, holds via R2 with zero terminal writes.
		if alive || liveFresh {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeUncertainHold,
				reason:  formatPiBridgeReason("bridge_"+decision, live, proofDetail),
			}
		}
		return wakePiBridgeDoorbellResult{
			outcome:  wakePiBridgeTerminalAllowed,
			fullLine: true,
			reason:   formatPiBridgeReason("bridge_"+decision+"_pi_exited", live, proofDetail),
		}
	default:
		cfg.piBridgeAttemptsProcessed[pending] = true
		return askOpen
	}
}

// reconcilePiBridgeClaim holds a claimed ask until its result lands: the
// claim, not the request deadline, is the ask's clock, because pi's turn
// may take far longer than the decision deadline to reach its
// message_start. When the hold passes or liveness stays stale past
// wakePiBridgeStaleRelease, the unresolved claim's group is retired; while the
// pi process is alive it stays in an R2 hold instead of falling back to typing.
func (cfg *wakeConfig) reconcilePiBridgeClaim(doorbellDir, attemptID, cohortKey string, live wakePiBridgeLiveness, liveFresh, alive bool, proofDetail string, now time.Time) wakePiBridgeDoorbellResult {
	if piBridgeClaimLost(doorbellDir, attemptID, now) || !cfg.piBridgeLiveFresh(cohortKey, liveFresh, now) {
		removeWakePiBridgeGroup(doorbellDir, attemptID, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed)
		if alive {
			return wakePiBridgeDoorbellResult{
				outcome: wakePiBridgeUncertainHold,
				reason:  formatPiBridgeReason("claim_lost_pi_alive", live, proofDetail),
			}
		}
		return wakePiBridgeDoorbellResult{
			outcome: wakePiBridgeBusyHold,
			reason:  "pi's doorbell claim retired after pi exited",
		}
	}
	if cfg.piBridgeAttemptsProcessed[attemptID] && cfg.piBridgeCadenceDone[attemptID] {
		// Presented, recorded, and on the cohort's cadence; hold until the
		// result arrives.
		return wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold, reason: "pi holds the doorbell"}
	}
	if cfg.piBridgeCadenceDone == nil {
		cfg.piBridgeCadenceDone = map[string]bool{}
	}
	cfg.piBridgeCadenceDone[attemptID] = true
	return wakePiBridgeDoorbellResult{outcome: wakePiBridgePresented, attemptID: attemptID}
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

// piBridgeClaimLost reports a claim that produced no result within the ask
// hold past its own request deadline. The deadline lives inside the
// request, so the bound follows the wake clock the request was published
// with, not file timestamps.
func piBridgeClaimLost(doorbellDir, attemptID string, now time.Time) bool {
	data, err := os.ReadFile(filepath.Join(doorbellDir, attemptID+".json"))
	if err != nil {
		return false
	}
	var req wakePiBridgeRequest
	if json.Unmarshal(data, &req) != nil || req.Protocol != wakePiBridgeProtocol {
		return false
	}
	deadline, err := time.Parse(time.RFC3339Nano, req.Deadline)
	if err != nil {
		return false
	}
	return now.After(deadline.Add(wakePiBridgeAskHold))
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

// newestWakePiBridgeCohortAttempt returns the cohort's newest request on
// disk, decided or not, acted on or not: the ask this tick reconciles.
func newestWakePiBridgeCohortAttempt(dir string, prefix string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	newest := ""
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		if strings.HasSuffix(name, ".decision.json") || strings.HasSuffix(name, ".result.json") ||
			strings.HasSuffix(name, ".cohort.json") || strings.HasSuffix(name, ".turn.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if id > newest {
			newest = id
		}
	}
	return newest, newest != ""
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
// directly from existing on-disk state (bridge.liveness, doorbell/*, inbox/new,
// and .wake.lock) in inspectWakeHolds — no separate hold file is written.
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

// wakePiBridgeAcceptedTurn is the wake's memory of the latest accepted
// doorbell attempt.
type wakePiBridgeAcceptedTurn struct {
	attemptID string
}

// piBridgeTurnHoldsBusy reports whether pi attests the accepted
// doorbell's turn is still running.
func (cfg *wakeConfig) piBridgeTurnHoldsBusy(live wakePiBridgeLiveness, ok bool, now time.Time) bool {
	if !ok || cfg.piBridgeLastAccepted == nil {
		return false
	}
	turn, err := readWakePiBridgeTurnState(
		filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell"),
		cfg.piBridgeLastAccepted.attemptID,
	)
	if err != nil || turn == nil || turn.Phase != "running" {
		return false
	}
	if turn.Generation != live.Generation || turn.PID != live.PID {
		return false // the running turn belongs to a process that is gone
	}
	return now.Before(turn.UpdatedAt.Add(wakePiBridgeAskHold))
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
			// Unreadable or not this attempt's result: nothing here is
			// evidence yet, so nothing is recorded and the file stays on
			// disk unseen.
			continue
		}
		ids, idsErr := readWakePiBridgeCohort(dir, attemptID)
		if idsErr != nil || len(ids) == 0 {
			// No cohort record names this result: it cannot be attributed,
			// and attributing it to the current mail is exactly the defect.
			// The file stays on disk unseen — a record written before the
			// ask was observable means only a crash window lands here — and
			// a later cohort write (a raced publisher finishing) is picked
			// up.
			continue
		}
		if decision, _, _ := readWakePiBridgeDecisionState(dir, attemptID); decision != "claimed" || !cfg.piBridgeAttemptsProcessed[attemptID] {
			// The presentation row must land first.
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
		if res.Accepted {
			cfg.piBridgeLastAccepted = &wakePiBridgeAcceptedTurn{attemptID: attemptID}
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
	pruneWakePiBridgeAttempts(dir, cfg.piBridgeResultsSeen, cfg.piBridgeAttemptsProcessed, cfg.wakeDoorbellNow())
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
	for _, id := range order {
		g := groups[id]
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

func wakePiBridgeRequestExpired(path string, now time.Time) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var req wakePiBridgeRequest
	if json.Unmarshal(data, &req) != nil || req.Protocol != wakePiBridgeProtocol {
		return false
	}
	deadline, err := time.Parse(time.RFC3339Nano, req.Deadline)
	if err != nil {
		return false
	}
	return !now.Before(deadline)
}

// readWakePiBridgeTurnState reads pi's turn attestation for an accepted
// attempt: the extension writes phase running when the doorbell's turn
// begins and phase ended when it completes. A missing file is an older
// extension or a turn that never attested; both are no hold.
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

func readWakePiBridgeTurnState(dir, attemptID string) (*wakePiBridgeTurnState, error) {
	if !wakePiBridgeAttemptShape(attemptID) {
		return nil, fmt.Errorf("bad attempt id %q", attemptID)
	}
	turn, err := readWakePiBridgeTurnFile(filepath.Join(dir, attemptID+".turn.json"))
	if err != nil {
		return nil, err
	}
	if turn.Attempt != attemptID {
		return nil, fmt.Errorf("turn attestation for %q names attempt %q", attemptID, turn.Attempt)
	}
	return turn, nil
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
	// The claim's cohort association is written at publish time, so the
	// later-arriving result already names the mail this claim presented,
	// whatever a later delivery carries.
	ids, err := readWakePiBridgeCohort(
		filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell"), attemptID,
	)
	if err != nil || len(ids) == 0 {
		ids = cfg.cohortIDs
	}
	if cfg.recordPiBridgePresentedRow(
		filepath.Join(cfg.root, "agents", cfg.me, "extensions", "pi-bridge", "doorbell"), attemptID, ids,
	) {
		// Exactly once per attempt, on the row landing: the collector may
		// already have recorded this row and advanced the cadence on an
		// earlier tick.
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
