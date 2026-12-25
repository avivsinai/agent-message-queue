package cli

// The wake asks for at most one fixed urgent steer for each group of unread
// urgent mail, while pi holds a claimed followUp doorbell of this seat. That
// doorbell can belong to earlier mail: the bridge holds one, and refuses the
// ask for later mail until it starts. The live bridge's urgent_steer decides
// whether the wake may ask, not the seat's harness name: a host application
// that embeds pi runs under its own name. The bridge owns delivery and
// evidence; this path never inspects message bodies, aborts work, or retries
// an uncertain delivery. Normal mail remains on the ordinary wake path.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const wakePiBridgeUrgentSteerRevision = 10

func wakeUrgentMessageIDs(messages []wakeMsgInfo) []string {
	seen := map[string]bool{}
	var ids []string
	for _, m := range messages {
		if m.id != "" && m.priority == format.PriorityUrgent && !seen[m.id] {
			seen[m.id] = true
			ids = append(ids, m.id)
		}
	}
	sort.Strings(ids)
	return ids
}

func wakePiBridgeUrgentCohort(ids []string) string {
	h := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
	return fmt.Sprintf("%x", h[:8])
}

// Each generation has its own one-shot namespace. A session boundary cannot
// make a persistent uncertain result suppress the new session's urgent mail.
func wakePiBridgeUrgentSteerDir(root, me, generation string) string {
	return filepath.Join(fsq.AgentBase(root, me), "extensions", "pi-bridge", "urgent-steer", generation)
}

type wakePiBridgeUrgentSteerRequest struct {
	Protocol        string   `json:"protocol"`
	Op              string   `json:"op"`
	Generation      string   `json:"generation"`
	DoorbellAttempt string   `json:"doorbell_attempt"`
	MessageIDs      []string `json:"message_ids"`
	CreatedAt       string   `json:"created_at"`
	HeldReason      string   `json:"held_reason"`
	BridgeRevision  int      `json:"bridge_revision"`
}

type wakePiBridgeUrgentSteerResult struct {
	Protocol    string `json:"protocol"`
	Op          string `json:"op"`
	Generation  string `json:"generation"`
	Cohort      string `json:"cohort"`
	SubmittedAt string `json:"submitted_at,omitempty"`
	ObservedAt  string `json:"observed_at,omitempty"`
}

func readWakePiBridgeUrgentSteerResult(dir, cohort string) *wakePiBridgeUrgentSteerResult {
	data, err := os.ReadFile(filepath.Join(dir, cohort+".result.json"))
	if err != nil {
		return nil
	}
	var res wakePiBridgeUrgentSteerResult
	if json.Unmarshal(data, &res) != nil || res.Protocol != wakePiBridgeProtocol || res.Op != "urgent_steer" || res.Cohort != cohort || res.Generation == "" {
		return nil
	}
	if observed, err := os.ReadFile(filepath.Join(dir, cohort+".observed.json")); err == nil {
		var record struct {
			ObservedAt string `json:"observed_at"`
		}
		if json.Unmarshal(observed, &record) == nil {
			res.ObservedAt = record.ObservedAt
		}
	}
	return &res
}

// askPiUrgentSteerAtClaim asks for the urgent line in the delivery pass that
// recorded pi's claim. That record moves the next doorbell attempt a full
// retry away, and a short tool ends before it. The checks are those of an
// attempt. A closed gate changes no schedule: the next attempt asks.
func (cfg *wakeConfig) askPiUrgentSteerAtClaim(now time.Time) {
	if !cfg.piBridgeTerminalTransport() || cfg.settings.attended {
		return
	}
	if state, _ := cfg.dialogState(); state != wakeDialogClosed {
		return
	}
	if _, held := cfg.preAttemptHold(now, false, cfg.cohortIDs); held {
		return
	}
	cfg.maybePublishPiUrgentSteer(wakePiBridgeDoorbellResult{outcome: wakePiBridgePresented}, now)
}

func (cfg *wakeConfig) maybePublishPiUrgentSteer(bridge wakePiBridgeDoorbellResult, now time.Time) {
	if bridge.outcome == wakePiBridgeNotApplicable || len(cfg.cohortUrgentIDs) == 0 {
		return
	}
	ids := append([]string(nil), cfg.cohortIDs...)
	sort.Strings(ids)
	facts := cfg.piBridgeDoorbellFacts(ids, now)
	live := facts.Liveness
	cohort := wakePiBridgeUrgentCohort(cfg.cohortUrgentIDs)
	dir := wakePiBridgeUrgentSteerDir(cfg.root, cfg.me, live.Generation)
	if readWakePiBridgeUrgentSteerResult(dir, cohort) != nil {
		return
	}
	if live.State == piBridgeLivenessLive && live.BridgeRevision < wakePiBridgeUrgentSteerRevision && bridge.outcome == wakePiBridgeBusyHold && !cfg.piBridgeUrgentHoldOnce {
		cfg.piBridgeUrgentHoldOnce = true
		_ = writeWakeDiagnostic(cfg, "amq wake: urgent steer unavailable: bridge revision %d\n", live.BridgeRevision)
	}
	if !facts.OwnerBound || live.State != piBridgeLivenessLive || live.Generation == "" ||
		facts.ProcessStatus != piBridgeProcessAlive || facts.OwnerProofErr != nil {
		return
	}
	if live.QueuedDoorbell == nil || live.UrgentSteer < wakePiBridgeUrgentSteerRevision {
		return
	}
	// Reuse the pure claim decision without executing its one-shot cadence.
	// Fresh process/owner proof and an unfinished current claim remain
	// mandatory; an already presented claim must not become a BusyHold here.
	attempt := live.QueuedDoorbell.Attempt
	claim := readPiBridgeAskSnapshot(filepath.Join(fsq.AgentBase(cfg.root, cfg.me), "extensions", "pi-bridge", "doorbell"), attempt, now)
	facts.CohortAsk = claim
	if claim.HasResult || claim.Decision != "claimed" || claim.Req.Generation != live.Generation || claim.Req.PID != live.PID ||
		decidePiBridge(facts).action != piBridgeActionPresentClaim {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	req := wakePiBridgeUrgentSteerRequest{
		Protocol: wakePiBridgeProtocol, Op: "urgent_steer", Generation: live.Generation,
		DoorbellAttempt: attempt, MessageIDs: cfg.cohortUrgentIDs,
		CreatedAt: now.UTC().Format(time.RFC3339Nano), HeldReason: "pi urgent steer outcome pending; manual amq drain remains available",
		BridgeRevision: wakePiBridgeUrgentSteerRevision,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return
	}
	created, err := fsq.CreateNewFile(filepath.Join(dir, cohort+".json"), payload, 0o600)
	if err != nil {
		_ = writeWakeDiagnostic(cfg, "amq wake: urgent steer pending outcome is unknown; not resent (%v)\n", err)
		return
	}
	if created {
		_ = writeWakeDiagnostic(cfg, "amq wake: asked the Pi bridge to steer this seat to its urgent mail (cohort %s)\n", cohort)
	}
}

func (cfg *wakeConfig) notePiBridgeUrgentSteerResult(live wakePiBridgeLiveness) {
	if !cfg.piBridgeTerminalTransport() || live.UrgentSteer < wakePiBridgeUrgentSteerRevision || len(cfg.cohortUrgentIDs) == 0 {
		return
	}
	cohort := wakePiBridgeUrgentCohort(cfg.cohortUrgentIDs)
	res := readWakePiBridgeUrgentSteerResult(wakePiBridgeUrgentSteerDir(cfg.root, cfg.me, live.Generation), cohort)
	if res == nil {
		return
	}
	if seen, ok := cfg.piBridgeUrgentSeen[cohort]; ok && seen == (res.ObservedAt != "") {
		return
	}
	if cfg.piBridgeUrgentSeen == nil {
		cfg.piBridgeUrgentSeen = map[string]bool{}
	}
	cfg.piBridgeUrgentSeen[cohort] = res.ObservedAt != ""
	if res.ObservedAt != "" {
		_ = writeWakeDiagnostic(cfg, "amq wake: pi observed its urgent steer; the drain runs in that seat\n")
	} else {
		_ = writeWakeDiagnostic(cfg, "amq wake: pi took the urgent steer; waiting for its drain (no retry)\n")
	}
}
