package cli

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/inventory"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

type doctorOpsResult struct {
	Root           opsRoot           `json:"root"`
	Agents         []opsAgent        `json:"agents"`
	OperatorGate   *opsOperatorGate  `json:"operator_gate,omitempty"`
	WakeLocks      []opsWakeLock     `json:"wake_locks,omitempty"`
	WakeQuarantine opsWakeQuarantine `json:"wake_quarantine"`
	Companions     []opsCompanion    `json:"companions,omitempty"`
	Hints          []opsHint         `json:"hints"`
}

// companionSupervisedAdapter is the keepalive-registry adapter name used by
// amq-remote up (mirrors internal/keepalive/app's constant; cli does not
// import the keepalive app).
const companionSupervisedAdapter = "remote"

// opsCompanion is the doctor's projection of one companion-supervised
// registry entry (adapter "remote", registered by amq-remote up).
type opsCompanion struct {
	Root     string `json:"root"`
	Agent    string `json:"agent"`
	Adapter  string `json:"adapter"`
	Target   string `json:"target"`
	State    string `json:"state"`
	LastSeen string `json:"last_seen,omitempty"`
	// Lock is the lifetime-lock probe result for the entry: "held" (a live
	// companion), "not-held" (no process holds it - the row is stale), or
	// "unknown" (the probe failed; see ProbeError). The registry state alone
	// says "active" for a kill -9ed companion; only the lock tells the truth.
	// One mechanism, both doctor faces.
	Lock string `json:"lock,omitempty"`
	// ProbeError carries the probe failure when Lock is "unknown".
	ProbeError string `json:"probe_error,omitempty"`
}

type opsWakeQuarantine struct {
	Count            int      `json:"count"`
	NewestAgeSeconds *float64 `json:"newest_age_seconds"`
	Error            string   `json:"error,omitempty"`
}

type opsRoot struct {
	Path   string `json:"path"`
	Source string `json:"source"`
}

type opsAgent struct {
	Handle                 string  `json:"handle"`
	UnreadCount            int     `json:"unread_count"`
	OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds"`
	// UnreadCountError is set when the inbox could not be inspected; the
	// count is then unknown, not zero.
	UnreadCountError string `json:"unread_count_error,omitempty"`
	// EligibleCount and PassiveCount split UnreadCount by the wake rule:
	// eligible mail may start a turn, passive mail never rings. When
	// UnreadCountError is set, both stay zero and mean nothing.
	EligibleCount int `json:"eligible_count"`
	PassiveCount  int `json:"passive_count"`
	// OldestEligibleUnreadAgeSeconds is the age of the oldest eligible
	// unread message, computed in the same pass as OldestUnreadAgeSeconds.
	// Only eligible mail marks a seat stalled, so the board reads this
	// field, not the union age. Zero when no eligible mail is present.
	OldestEligibleUnreadAgeSeconds float64 `json:"oldest_eligible_unread_age_seconds"`
	DLQCount                       int     `json:"dlq_count"`
	OldestDLQAgeSeconds            float64 `json:"oldest_dlq_age_seconds"`
	// DLQCountError is UnreadCountError for the DLQ.
	DLQCountError string `json:"dlq_count_error,omitempty"`
	// Absolute message and presence times let clients derive ages from their
	// own clocks. Relative fields remain available to older readers.
	OldestUnreadAt         time.Time `json:"oldest_unread_at,omitzero"`
	OldestEligibleUnreadAt time.Time `json:"oldest_eligible_unread_at,omitzero"`
	PresenceAt             time.Time `json:"presence_at,omitzero"`
	LastSentAt             time.Time `json:"last_sent_at,omitzero"`
	LastReadAt             time.Time `json:"last_read_at,omitzero"`
	// LastSentAgeSeconds is the age of the newest message in the agent's
	// outbox/sent, from the send time its id carries; a time ahead of now is
	// ignored. Absent when none remains.
	LastSentAgeSeconds *float64 `json:"last_sent_age_seconds,omitempty"`
	// LastReadAgeSeconds is the age of the agent's newest drained or dlq
	// receipt: every consumer writes one when it moves mail out of
	// inbox/new, so its file time is the last read. Other records in
	// receipts/ do not count, and removing old receipts does not move it; a
	// time ahead of now is ignored. Absent when none remains.
	LastReadAgeSeconds *float64 `json:"last_read_age_seconds,omitempty"`
	// Follow-ups this agent armed as a sender: all of them, those already
	// due, and the earliest due time.
	FollowUpsPending int    `json:"follow_ups_pending,omitempty"`
	FollowUpsOverdue int    `json:"follow_ups_overdue,omitempty"`
	NextFollowUpDue  string `json:"next_follow_up_due,omitempty"`
	agentRegistrationJSON
	PresenceStatus       string                   `json:"presence_status"`
	HookActivity         *presence.HookActivity   `json:"hook_activity,omitempty"`
	PresenceAgeSeconds   float64                  `json:"presence_age_seconds"`
	PresenceSource       string                   `json:"presence_source,omitempty"`
	NotifierStatus       string                   `json:"notifier_status,omitempty"`
	NotifierMode         string                   `json:"notifier_mode,omitempty"`
	NotifierReason       string                   `json:"notifier_reason,omitempty"`
	DoorbellParked       bool                     `json:"doorbell_parked,omitempty"`
	InputHold            string                   `json:"input_hold,omitempty"`
	InputHoldUntil       time.Time                `json:"input_hold_until,omitzero"`
	PiBridge             string                   `json:"pi_bridge,omitempty"`
	DoorbellDelivery     *wakeDoorbellDelivery    `json:"doorbell_delivery,omitempty"`
	Doorbell             *managedDoorbell         `json:"doorbell,omitempty"`
	DoorbellAttempts     uint                     `json:"doorbell_attempts,omitempty"`
	NotificationAttempts []opsNotificationAttempt `json:"notification_attempts,omitempty"`
	// Dialog is the seat's harness dialog state, read through the wake's
	// own dialog reader; see doctor_ops_dialog_unix.go. Absent on builds
	// without the dialog reader.
	Dialog *opsAgentDialog `json:"dialog,omitempty"`
}

type opsNotificationAttempt struct {
	AttemptID    string   `json:"attempt_id"`
	State        string   `json:"state"`
	MessageIDs   []string `json:"message_ids"`
	Mode         string   `json:"mode"`
	RecordedAt   string   `json:"recorded_at"`
	Sequence     uint64   `json:"sequence,omitempty"`
	Detail       string   `json:"detail,omitempty"`
	RetryPending bool     `json:"retry_pending,omitempty"`
}

type opsOperatorGate struct {
	OpenCount            int       `json:"open_count"`
	OldestGateAgeSeconds float64   `json:"oldest_gate_age_seconds"`
	OldestGateAt         time.Time `json:"oldest_gate_at,omitzero"`
}

type opsHint struct {
	Code                    string                          `json:"code"`
	Status                  string                          `json:"status"`
	Message                 string                          `json:"message"`
	Backlog                 *opsBacklog                     `json:"backlog,omitempty"`
	WakeBinary              *opsWakeBinaryHint              `json:"wake_binary,omitempty"`
	UnreadBacklogNoNotifier *opsUnreadBacklogNoNotifierHint `json:"unread_backlog_no_notifier,omitempty"`
	ManagedDoorbell         *opsManagedDoorbellHint         `json:"doorbell,omitempty"`
}

type opsBacklog struct {
	Root           string `json:"root"`
	CurrentSession string `json:"current_session"`
	Agent          string `json:"agent"`
	Pending        int    `json:"pending"`
	Command        string `json:"command"`
}

type opsWakeBinaryHint struct {
	Agent  string `json:"agent"`
	PID    int    `json:"pid"`
	Reason string `json:"reason,omitempty"`
	Remedy string `json:"remedy"`
}

type opsManagedDoorbellHint struct {
	Agent  string `json:"agent"`
	Reason string `json:"reason"`
	Remedy string `json:"remedy"`
}

type opsUnreadBacklogNoNotifierHint struct {
	Agent                  string  `json:"agent"`
	UnreadCount            int     `json:"unread_count"`
	OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds"`
	Command                string  `json:"command"`
	Remedy                 string  `json:"remedy"`
}

type opsWakeLock struct {
	Status                   string `json:"status"`
	Agent                    string `json:"agent"`
	Root                     string `json:"root"`
	Lock                     string `json:"lock"`
	PID                      int    `json:"pid,omitempty"`
	TTY                      string `json:"tty,omitempty"`
	Started                  string `json:"started,omitempty"`
	Reason                   string `json:"reason,omitempty"`
	Fix                      string `json:"fix,omitempty"`
	Removed                  bool   `json:"removed,omitempty"`
	Target                   string `json:"target,omitempty"`
	TargetPresent            bool   `json:"target_present,omitempty"`
	TargetReason             string `json:"target_reason,omitempty"`
	Repair                   string `json:"repair,omitempty"`
	RepairAvailable          bool   `json:"repair_available,omitempty"`
	RepairReason             string `json:"repair_reason,omitempty"`
	CanStartHere             bool   `json:"can_start_here"`
	StartMode                string `json:"start_mode,omitempty"`
	StartReason              string `json:"start_reason,omitempty"`
	RunningImagePath         string `json:"running_image_path,omitempty"`
	RunningVersion           string `json:"running_version,omitempty"`
	CurrentImagePath         string `json:"current_image_path,omitempty"`
	CurrentVersion           string `json:"current_version,omitempty"`
	ImageStatus              string `json:"image_status,omitempty"`
	HealthStatus             string `json:"health_status,omitempty"`
	HealthDetail             string `json:"health_detail,omitempty"`
	RestartCapability        string `json:"restart_capability,omitempty"`
	RestartStagePath         string `json:"restart_stage_path,omitempty"`
	RestartStageStatus       string `json:"restart_stage_status,omitempty"`
	RestartStageReason       string `json:"restart_stage_reason,omitempty"`
	OperatorTerminalRequired bool   `json:"operator_terminal_required"`
	NextAction               string `json:"next_action,omitempty"`
	InspectionError          string `json:"inspection_error,omitempty"`
	CurrentTerminal          bool   `json:"-"`
	NotifierAbsent           bool   `json:"-"`

	WakeCheckDecision *wakeCheckDecision `json:"-"`
	Mutation          *opsWakeMutation   `json:"-"`
}

type opsWakeMutation struct {
	Status  string
	Reason  string
	Removed bool
}

func runOpsChecksWithSchema(
	root string,
	rootSource string,
	fixWakeLocks bool,
	jsonSchema int,
	explicitBaseRoot ...string,
) *doctorOpsResult {
	return runOpsChecksWithDeliveryRoot(root, rootSource, fixWakeLocks, jsonSchema, nil, new(harnessidentity.ExecCurrentScan), explicitBaseRoot...)
}

func runOpsChecksWithDeliveryRoot(
	root string,
	rootSource string,
	fixWakeLocks bool,
	jsonSchema int,
	deliveryRoot *fsq.DeliveryRoot,
	scan *harnessidentity.ExecCurrentScan,
	explicitBaseRoot ...string,
) *doctorOpsResult {
	result := &doctorOpsResult{}
	if deliveryRoot == nil {
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err == nil {
			deliveryRoot, err = fsq.OpenDeliveryRoot(root, identity)
		}
		if err != nil {
			result.Hints = append(result.Hints, opsHint{Code: "doorbell_unavailable", Status: "warn", Message: fmt.Sprintf("Cannot inspect managed-seat doorbells: %v", err)})
		} else {
			defer func() { _ = deliveryRoot.Close() }()
		}
	}
	now := time.Now()

	result.Root = opsRoot{
		Path:   root,
		Source: rootSource,
	}
	var quarantineErr error
	result.WakeQuarantine, quarantineErr = checkWakeQuarantine(root, now)
	if quarantineErr != nil {
		result.WakeQuarantine.Error = quarantineErr.Error()
		result.Hints = append(result.Hints, opsHint{
			Code:    "wake_quarantine_scan_error",
			Status:  "error",
			Message: fmt.Sprintf("Cannot scan wake quarantine: %v", quarantineErr),
		})
	}
	result.OperatorGate = checkOperatorGate(root, now)
	companions, companionHints := checkCompanions(root)
	result.Companions = companions
	result.Hints = append(result.Hints, companionHints...)
	result.Hints = append(result.Hints, checkLinkedWorktreeLocalHint(root, rootSource)...)
	result.Hints = append(result.Hints, checkMailboxRemovalHints(root)...)

	// Load the active root's config, falling back to the base config for normal
	// session layouts where coop init owns the single config.json. These
	// configured handles keep their role as the wake-lock inspection set.
	agents, err := loadOpsAgents(root, fixWakeLocks, explicitBaseRoot...)
	if err != nil {
		result.Hints = append(result.Hints, opsHint{
			Code:    "config_error",
			Status:  "error",
			Message: fmt.Sprintf("Cannot load config: %v", err),
		})
		agents = nil
	}

	for _, handle := range agents {
		// Configured handles are untrusted input. Validate before deriving any
		// mailbox/presence paths so traversal-like values cannot escape root.
		if err := fsq.ValidateHandle(handle); err != nil {
			result.Hints = append(result.Hints, opsHint{
				Code:    "config_error",
				Status:  "error",
				Message: fmt.Sprintf("Ignoring invalid configured agent handle %q: %v", handle, err),
			})
			continue
		}
		if err := validateWakeLockAgent(root, handle); err != nil {
			result.Hints = append(result.Hints, opsHint{Code: "config_error", Status: "error", Message: fmt.Sprintf("Ignoring unsafe configured agent handle %q: %v", handle, err)})
			continue
		}
	}

	// Agent rows: every declared handle (with or without a mailbox) and every
	// mailbox of this root, so an unrostered agent's backlog is reported.
	scope := inventoryDeliveryRoot(root, opsDeclarationBase(root, explicitBaseRoot...))
	for _, row := range opsAgentRows(root, scope) {
		handle := row.Handle
		if hint, ok := codexStartupHoldHint(root, handle); ok {
			result.Hints = append(result.Hints, hint)
		}
		if reason, err := launch.CodexTerminalOnlyReason(root, handle); err != nil {
			result.Hints = append(result.Hints, opsHint{Code: "launch_execution_unreadable", Status: "warn", Message: fmt.Sprintf("%s: cannot read launch approval capability: %v", handle, err)})
		} else if reason != "" {
			result.Hints = append(result.Hints, opsHint{Code: "codex_terminal_approvals", Status: "warn", Message: fmt.Sprintf("%s: Buzz approvals: terminal only: %s", handle, reason)})
		}
		agent, hint := readOpsAgentFacts(root, deliveryRoot, row, now, scan)
		if agent.Doorbell != nil && agent.Doorbell.State == doorbellNoWake {
			remedy := "remedy: " + wakeInspectRemedy(deliveryRoot.Base(), handle).String()
			result.Hints = append(result.Hints, opsHint{
				Code:   "no_wake",
				Status: "warn",
				Message: fmt.Sprintf(
					"Agent %s is running without a doorbell (%s); %s",
					handle, agent.Doorbell.Reason, remedy,
				),
				ManagedDoorbell: &opsManagedDoorbellHint{Agent: handle, Reason: agent.Doorbell.Reason, Remedy: remedy},
			})
		}
		if hint != nil {
			result.Hints = append(result.Hints, *hint)
		}
		if agent.Identity != nil && agent.Identity.Harness == harness.Pi && agent.PiBridge == "" &&
			inspectWakePiBridgeLiveness(root, handle, now).State != piBridgeLivenessLive && roster.For(root, "").Declares(handle) {
			if notice := launch.PiBridgeNotice(root, handle); notice != "" {
				agent.PiBridge = "not_loaded"
				result.Hints = append(result.Hints, opsHint{Code: "pi_bridge_not_loaded", Status: "warn", Message: fmt.Sprintf("seat %s: %s%s", handle, notice, launch.PiBridgeRemedy(cliVersion))})
			}
		}
		opsFollowUps(&agent, root, now)
		agent.NotificationAttempts, err = readOpsNotificationAttempts(root, handle)
		if err != nil {
			result.Hints = append(result.Hints, opsHint{
				Code:    "notification_attempt_ledger_error",
				Status:  "warn",
				Message: fmt.Sprintf("Cannot read notification attempt ledger for %s: %v", handle, err),
			})
		}

		result.Agents = append(result.Agents, agent)
		if agent.DoorbellParked && agent.UnreadCount > 0 &&
			agent.PresenceSource == presenceSourceNotifierLive {
			result.Hints = append(result.Hints, opsHint{
				Code:   "doorbell_parked",
				Status: "warn",
				Message: fmt.Sprintf(
					"Agent %s doorbell is parked after %d attempts with unread messages (oldest unread %.0fs); a pi bridge retries in 15 minutes; other input may be stranded at the prompt, and a manual Enter in its pane can recover it",
					agent.Handle,
					agent.DoorbellAttempts,
					agent.OldestUnreadAgeSeconds,
				),
			})
		}
		if agent.InputHold != "" && agent.UnreadCount > 0 {
			result.Hints = append(result.Hints, opsHint{
				Code:   "input_hold",
				Status: "warn",
				Message: fmt.Sprintf(
					"Agent %s input hold: %s until %s (the owner may be typing)",
					agent.Handle,
					wakeInputHoldText(agent.InputHold),
					agent.InputHoldUntil.UTC().Format("15:04:05")+" UTC",
				),
			})
		}
		for _, attempt := range agent.NotificationAttempts {
			if !attempt.RetryPending {
				continue
			}
			result.Hints = append(result.Hints, opsHint{
				Code:   "notification_deferred",
				Status: "warn",
				Message: fmt.Sprintf(
					"Agent %s notification attempt %s is %s; the unread cohort is retained and the existing wake retry loop will try again",
					agent.Handle,
					attempt.AttemptID,
					attempt.State,
				),
			})
		}
	}

	// Configured live agents require canonical handles. Discovery additionally
	// retains legacy-safe on-disk handles for read-only wake diagnostics;
	// checkWakeLocks repeats that inspection boundary for untrusted callers.
	var wakeHints []opsHint
	result.WakeLocks, wakeHints = checkProjectWakeLocksOps(root, strings.Join(explicitBaseRoot, ""), fixWakeLocks, jsonSchema)

	// Operational and integration hints
	result.Hints = append(result.Hints, wakeHints...)
	result.Hints = append(result.Hints, checkUnreadBacklogNoNotifierHints(root, result.Agents, result.WakeLocks)...)
	rowHandles := make([]string, 0, len(result.Agents))
	for _, agent := range result.Agents {
		rowHandles = append(rowHandles, agent.Handle)
	}
	result.Hints = append(result.Hints, checkSiblingBacklogHints(root)...)
	result.Hints = append(result.Hints, checkBaseBacklogHints(root)...)
	result.Hints = append(result.Hints, checkWorktreeDivergenceHints(root, rowHandles)...)
	result.Hints = append(result.Hints, checkGlobalRootHint()...)

	return result
}

// readOpsAgentFacts reads the activity, mailbox, wake and managed-seat
// doorbell facts shared by full diagnostics and the project-wide read-only
// facts view. A nil deliveryRoot reports no doorbell.
func readOpsAgentFacts(root string, deliveryRoot *fsq.DeliveryRoot, row inventoryAgent, now time.Time, scan *harnessidentity.ExecCurrentScan) (opsAgent, *opsHint) {
	handle := row.Handle
	agent := opsAgent{Handle: handle, agentRegistrationJSON: row.Registration.JSON()}
	var hint *opsHint
	mailboxPresent := dirExists(fsq.AgentBase(root, handle))
	inboxNew := fsq.AgentInboxNew(root, handle)
	unreadSplit := &unreadBacklogSplit{dir: inboxNew}
	agent.UnreadCount, agent.OldestUnreadAgeSeconds, agent.UnreadCountError = opsMailboxCount(inboxNew, mailboxPresent, now, unreadSplit.count)
	agent.EligibleCount, agent.PassiveCount = unreadSplit.eligible, unreadSplit.passive
	agent.OldestUnreadAt = unreadSplit.oldestMod.UTC()
	agent.OldestEligibleUnreadAt = unreadSplit.oldestEligibleMod.UTC()
	if !unreadSplit.oldestEligibleMod.IsZero() {
		age := now.Sub(unreadSplit.oldestEligibleMod).Seconds()
		if age < 0 {
			age = 0
		}
		agent.OldestEligibleUnreadAgeSeconds = age
	}
	agent.DLQCount, agent.OldestDLQAgeSeconds, agent.DLQCountError = opsMailboxCount(fsq.AgentDLQNew(root, handle), mailboxPresent, now, nil)
	agent.LastSentAt = opsLastSentAt(fsq.AgentOutboxSent(root, handle), now)
	agent.LastSentAgeSeconds = opsAge(agent.LastSentAt, now)
	agent.LastReadAt = opsLastReadAt(fsq.AgentReceipts(root, handle), handle, now)
	agent.LastReadAgeSeconds = opsAge(agent.LastReadAt, now)

	// Presence
	recentActivity := false
	p, err := presence.Read(root, handle)
	if err == nil {
		agent.PresenceStatus = p.Status
		agent.HookActivity = inventory.CurrentHookActivity(root, handle, p.HookActivity)
		agent.NotifierStatus = p.NotifierStatus
		agent.NotifierMode = p.NotifierMode
		agent.NotifierReason = p.NotifierReason
		agent.DoorbellParked = p.DoorbellParked
		agent.DoorbellAttempts = p.DoorbellAttempts
		if t, err := time.Parse(time.RFC3339Nano, p.LastSeen); err == nil {
			agent.PresenceAt = t.UTC()
			agent.PresenceAgeSeconds = now.Sub(t).Seconds()
			recentActivity = agent.PresenceAgeSeconds < (10 * time.Minute).Seconds()
		}
	} else {
		agent.PresenceStatus = "unknown"
	}
	inspection := inspectWakeLock(root, handle)
	agent.PresenceSource = inspection.presenceSource(root, handle, recentActivity)
	if agent.PresenceSource == presenceSourceNotifierLive {
		agent.InputHold, agent.InputHoldUntil = activeWakeInputHold(p.InputHold, p.InputHoldUntil, now)
	}
	if agent.PresenceSource == presenceSourceNotifierLive {
		live := inspectWakePiBridgeLiveness(root, handle, now)
		proc := resolvePiBridgeProcess(live, nil, nil)
		seatIsPi := agent.Identity != nil && agent.Identity.Harness == harness.Pi
		facts := piBridgeSeatFacts(seatIsPi, live, proc, inspection.Lock.Owner, nil)
		if decidePiBridge(facts).branch == "bridge_unloaded" {
			agent.PiBridge = "unloaded"
			remedy := strings.TrimSpace(sanitizeForTTY(live.Upgrade))
			if remedy == "" {
				remedy = "reload the pi session"
			}
			hint = &opsHint{
				Code: "pi_bridge_unloaded", Status: "warn",
				Message: fmt.Sprintf("Agent %s: the pi bridge is not loaded since %s; new mail is typed in the terminal once per mail group and not repeated. Remedy: %s", handle, live.Age.Round(time.Second), remedy),
			}
		} else {
			agent.DoorbellDelivery = inspectOpsPiBridgeDelivery(root, handle, now)
			if agent.DoorbellDelivery != nil && agent.DoorbellDelivery.State == "held" && agent.DoorbellDelivery.Event != "bridge_busy" {
				hint = &opsHint{
					Code: "pi_bridge_held", Status: "warn",
					Message: fmt.Sprintf("Agent %s: %s", handle, agent.DoorbellDelivery.Summary),
				}
			}
		}
	}
	agent.Dialog = opsAgentDialogFor(&agent, root, handle, now)
	agent.Doorbell = inspectManagedSeatDoorbell(deliveryRoot, handle, scan)
	// Round to reasonable precision
	agent.OldestUnreadAgeSeconds = math.Round(agent.OldestUnreadAgeSeconds)
	agent.OldestEligibleUnreadAgeSeconds = math.Round(agent.OldestEligibleUnreadAgeSeconds)
	agent.OldestDLQAgeSeconds = math.Round(agent.OldestDLQAgeSeconds)
	agent.PresenceAgeSeconds = math.Round(agent.PresenceAgeSeconds)

	return agent, hint
}

func readOpsNotificationAttempts(root, agent string) ([]opsNotificationAttempt, error) {
	attempts, err := notificationattempt.List(root, agent, "")
	if err != nil {
		return nil, err
	}
	if len(attempts) == 0 {
		return nil, nil
	}
	result := make([]opsNotificationAttempt, 0, len(attempts))
	for _, attempt := range attempts {
		recordedAt := attempt.Prepared.RecordedAt
		sequence := attempt.Prepared.Sequence
		detail := ""
		if attempt.Result != nil {
			recordedAt = attempt.Result.RecordedAt
			sequence = attempt.Result.Sequence
			detail = attempt.Result.Detail
		}
		result = append(result, opsNotificationAttempt{
			AttemptID:  attempt.Prepared.AttemptID,
			State:      attempt.State,
			MessageIDs: append([]string{}, attempt.Prepared.MessageIDs...),
			Mode:       attempt.Prepared.Mode,
			RecordedAt: recordedAt,
			Sequence:   sequence,
			Detail:     detail,
			RetryPending: attempt.State == notificationattempt.StateDeferred ||
				attempt.State == notificationattempt.StateRetried,
		})
	}
	return result, nil
}

func checkUnreadBacklogNoNotifierHints(root string, agents []opsAgent, wakeLocks []opsWakeLock) []opsHint {
	notifierAbsent := make(map[string]bool, len(wakeLocks))
	for _, lock := range wakeLocks {
		// Project-wide ops contains sibling rows, but these agents and their
		// remedies belong to the selected root. Another session's same handle
		// must neither suppress nor relabel this root's backlog hint.
		if absPath(resolveRoot(lock.Root)) != absPath(resolveRoot(root)) {
			continue
		}
		notifierAbsent[lock.Agent] = wakeLockProvesNotifierAbsent(lock)
	}

	var hints []opsHint
	for _, agent := range agents {
		if agent.UnreadCount == 0 {
			continue
		}
		absent, lockExists := notifierAbsent[agent.Handle]
		// Missing, proven-stale, and removed locks prove notifier absence.
		// Unverified and live rows stay with their existing fail-closed signals.
		if lockExists && !absent {
			continue
		}

		messageWord := "messages"
		if agent.UnreadCount == 1 {
			messageWord = "message"
		}
		command := newWakeRemedy(
			"amq", "wake", "check", "--root", root, "--me", agent.Handle,
		).String()
		remedy := "drain from the owning session"
		hints = append(hints, opsHint{
			Code:   "unread_backlog_no_notifier",
			Status: "warn",
			Message: fmt.Sprintf(
				"%s has %d unread %s, oldest %.0fs; run %s for restart capability; %s",
				agent.Handle,
				agent.UnreadCount,
				messageWord,
				agent.OldestUnreadAgeSeconds,
				command,
				remedy,
			),
			UnreadBacklogNoNotifier: &opsUnreadBacklogNoNotifierHint{
				Agent:                  agent.Handle,
				UnreadCount:            agent.UnreadCount,
				OldestUnreadAgeSeconds: agent.OldestUnreadAgeSeconds,
				Command:                command,
				Remedy:                 remedy,
			},
		})
	}
	return hints
}

func wakeLockProvesNotifierAbsent(lock opsWakeLock) bool {
	return lock.NotifierAbsent
}

func loadOpsAgents(root string, fixWakeLocks bool, explicitBaseRoot ...string) ([]string, error) {
	if len(explicitBaseRoot) > 0 && strings.TrimSpace(explicitBaseRoot[0]) != "" {
		cfg, err := config.LoadConfig(filepath.Join(explicitBaseRoot[0], "meta", "config.json"))
		if err != nil {
			return nil, err
		}
		return cfg.Agents, nil
	}
	cfg, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
	if err == nil {
		return cfg.Agents, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}

	// Under fix the base is the classified one, never a display guess.
	base := ""
	if fixWakeLocks {
		base = classifyRoot(root)
		if base == "" {
			return nil, err
		}
	} else {
		base = baseRootOfForDisplay(root)
	}
	if absPath(resolveRoot(base)) == absPath(resolveRoot(root)) {
		return nil, err
	}
	baseCfg, baseErr := config.LoadConfig(filepath.Join(base, "meta", "config.json"))
	if baseErr != nil {
		return nil, baseErr
	}
	return baseCfg.Agents, nil
}

// opsDeclarationBase is the resolved base whose roster applies to root: the
// explicit --base-root, else the classified base, never a display guess.
func opsDeclarationBase(root string, explicitBaseRoot ...string) string {
	if len(explicitBaseRoot) > 0 && strings.TrimSpace(explicitBaseRoot[0]) != "" {
		return explicitBaseRoot[0]
	}
	return classifyRoot(root)
}

// opsAgentRows returns one row per declared handle, in roster order, then
// one per mailbox that no roster declares. Declared handles that are not
// valid live handles, or whose mailbox path is unsafe, are left to the
// config_error hints.
func opsAgentRows(root string, scope agentInventoryScope) []inventoryAgent {
	byHandle := make(map[string]inventoryAgent, len(scope.Agents))
	for _, row := range scope.Agents {
		byHandle[row.Handle] = row
	}
	seen := make(map[string]bool)
	var rows []inventoryAgent
	for _, declared := range scope.Declarations {
		for _, handle := range declared.Agents {
			if seen[handle] || fsq.ValidateHandle(handle) != nil || validateWakeLockAgent(root, handle) != nil {
				continue
			}
			seen[handle] = true
			row, ok := byHandle[handle]
			if !ok {
				row = inventoryAgent{Handle: handle, Registration: roster.ClassifyAt(scope.Declarations, root, handle)}
			}
			rows = append(rows, row)
		}
	}
	for _, row := range scope.Agents {
		if !seen[row.Handle] {
			seen[row.Handle] = true
			rows = append(rows, row)
		}
	}
	return rows
}

// opsFollowUps fills the follow-up fields of agent's row. It only reads; a
// mailbox whose timers cannot be read reports none.
func opsFollowUps(agent *opsAgent, root string, now time.Time) {
	if _, err := os.Lstat(fsq.AgentFollowUps(root, agent.Handle)); err != nil {
		return
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return
	}
	defer func() { _ = deliveryRoot.Close() }()
	timers, err := followup.List(deliveryRoot, agent.Handle)
	if err != nil || len(timers) == 0 {
		return
	}
	agent.FollowUpsPending = len(timers)
	for _, t := range timers {
		if !t.Due.After(now) {
			agent.FollowUpsOverdue++
		}
	}
	agent.NextFollowUpDue = timers[0].Due.Format(time.RFC3339)
}

// followUpRowNote is the follow-up part of an agent's ops text row.
func followUpRowNote(a opsAgent, now time.Time) string {
	if a.FollowUpsPending == 0 {
		return ""
	}
	if a.FollowUpsOverdue > 0 {
		return fmt.Sprintf(", %d follow-ups (%d overdue)", a.FollowUpsPending, a.FollowUpsOverdue)
	}
	due, err := time.Parse(time.RFC3339, a.NextFollowUpDue)
	if err != nil {
		return fmt.Sprintf(", %d follow-ups", a.FollowUpsPending)
	}
	wait := due.Sub(now).Round(time.Second).String()
	if due.Sub(now) >= time.Minute {
		wait = strings.TrimSuffix(due.Sub(now).Round(time.Minute).String(), "0s")
	}
	return fmt.Sprintf(", %d follow-ups (next due in %s)", a.FollowUpsPending, wait)
}

// unreadBacklogSplit classifies unread mail during the one opsMailboxCount
// pass. Eligible and passive split by the wake rule over the header only:
// eligible mail may start a turn, passive mail never rings. An unreadable or
// corrupt header stays eligible, as wakeEligible preserves it for
// notification. The split also tracks the oldest eligible message's age,
// because only eligible mail marks a seat stalled.
type unreadBacklogSplit struct {
	dir               string
	eligible          int
	passive           int
	oldestMod         time.Time
	oldestEligibleMod time.Time
}

func (s *unreadBacklogSplit) count(e os.DirEntry, info os.FileInfo) {
	if info != nil && (s.oldestMod.IsZero() || info.ModTime().Before(s.oldestMod)) {
		s.oldestMod = info.ModTime()
	}
	header, err := format.ReadHeaderFile(filepath.Join(s.dir, e.Name()))
	if err == nil && !wakeEligible(header) {
		s.passive++
		return
	}
	s.eligible++
	if info != nil && (s.oldestEligibleMod.IsZero() || info.ModTime().Before(s.oldestEligibleMod)) {
		s.oldestEligibleMod = info.ModTime()
	}
}

// opsMailboxCount counts the messages of one mailbox directory and the age of
// the oldest. A missing directory of a missing mailbox counts zero; any other
// failure returns an error string, so the zero is never mistaken for empty.
// For the inbox the caller classifies each unread message with classify:
// eligible mail may start a turn and passive never rings, by the wake rule
// over the header only; an unreadable header stays eligible, as wakeEligible
// preserves it for notification.
func opsMailboxCount(dir string, mailboxPresent bool, now time.Time, classify func(os.DirEntry, os.FileInfo)) (int, float64, string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) && !mailboxPresent {
			return 0, 0, ""
		}
		return 0, 0, err.Error()
	}
	count, oldest := 0, 0.0
	for _, e := range entries {
		if !opsMessageEntry(e) {
			continue
		}
		count++
		var info os.FileInfo
		if fi, err := e.Info(); err == nil {
			info = fi
			if age := now.Sub(fi.ModTime()).Seconds(); age > oldest {
				oldest = age
			}
		}
		if classify != nil {
			classify(e, info)
		}
	}
	return count, oldest, ""
}

// opsLastSentAt is the newest send time among the ids that
// name an outbox's message files, as opsMailboxCount counts them. A time
// ahead of now (clock skew, a restored copy) is no evidence; zero when no
// other remains.
func opsLastSentAt(dir string, now time.Time) time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}
	}
	var newest time.Time
	for _, e := range entries {
		if !opsMessageEntry(e) {
			continue
		}
		if at, ok := fsq.IDTime(strings.TrimSuffix(e.Name(), ".md")); ok && at.After(newest) && !at.After(now) {
			newest = at
		}
	}
	return newest.UTC()
}

// opsLastReadAt is the timestamp of the newest receipt agent wrote as a consumer:
// a regular, non-hidden file named for a drained or dlq stage. The directory
// also holds other records, such as the wake's notification attempts, which
// are not reads. A time ahead of now is no evidence; nil when no other
// remains.
func opsLastReadAt(dir, agent string, now time.Time) time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}
	}
	drained := receipt.Filename("", agent, receipt.StageDrained)
	dlq := receipt.Filename("", agent, receipt.StageDLQ)
	var newest time.Time
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, drained) && !strings.HasSuffix(name, dlq) {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(newest) && !info.ModTime().After(now) {
			newest = info.ModTime()
		}
	}
	return newest.UTC()
}

// opsAge is the age of at in whole seconds. A missing time, or one ahead of
// now (clock skew, a restored copy), is no evidence: nil.
func opsAge(at, now time.Time) *float64 {
	if at.IsZero() || at.After(now) {
		return nil
	}
	age := math.Round(now.Sub(at).Seconds())
	return &age
}

// opsMessageEntry reports whether a mailbox entry is a message file: a
// regular, non-hidden .md file, as amq list counts them.
func opsMessageEntry(e os.DirEntry) bool {
	name := e.Name()
	return e.Type().IsRegular() && !strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".md")
}

// checkSiblingBacklogHints reports pending messages in every sibling
// session's mailboxes, including handles that have no mailbox here.
func checkSiblingBacklogHints(root string) []opsHint {
	current := siblingContext(root)
	var hints []opsHint
	for _, backlog := range findAllSiblingBacklogs(root) {
		hints = append(hints, opsHint{
			Code:    "sibling_backlog",
			Status:  "warn",
			Message: formatSiblingBacklogHint(backlog.siblingBacklog, backlog.Agent, current),
		})
	}
	return hints
}

// checkBaseBacklogHints reports pending messages in every healthy mailbox
// of the base queue.
func checkBaseBacklogHints(root string) []opsHint {
	base := classifyRoot(absPath(resolveRoot(root)))
	if base == "" {
		return nil
	}
	handles, err := fsq.ListAgents(base)
	if err != nil {
		return nil
	}
	var hints []opsHint
	for _, backlog := range findBaseBacklogs(root, handles) {
		hints = append(hints, opsHint{
			Code:    "base_backlog",
			Status:  "warn",
			Message: formatBaseBacklogHint(backlog),
			Backlog: &opsBacklog{
				Root:           backlog.Root,
				CurrentSession: backlog.Session,
				Agent:          backlog.Agent,
				Pending:        backlog.Pending,
				Command:        baseBacklogInspectionCommand(backlog),
			},
		})
	}
	return hints
}

// checkCompanions reads the keepalive companion registry and projects the
// companion-supervised entries (adapter "remote", registered by amq-remote
// up) for this root. A registry read error is surfaced as a hint, never a
// doctor failure: companion visibility is diagnostic, not a gate.
func checkCompanions(root string) ([]opsCompanion, []opsHint) {
	regPath, err := registry.DefaultPath()
	if err != nil {
		// A refused keepalive home (for example, both homes exist) is
		// shown with its paths, not hidden as "no companions".
		return nil, []opsHint{{
			Code:    "companion_registry_unreadable",
			Status:  "warn",
			Message: fmt.Sprintf("Cannot resolve companion registry: %v", err),
		}}
	}
	// LoadSnapshot is genuinely read-only: a passive diagnostic must not
	// create the registry directory or lock. A missing file is an
	// empty registry; other read errors are surfaced as a hint instead of
	// being silently treated as "no companions".
	file, err := registry.New(regPath).LoadSnapshot()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		// A read error must not masquerade as "no companions":
		// surface it as a warn hint; companion visibility is diagnostic,
		// never a doctor failure.
		return nil, []opsHint{{
			Code:    "companion_registry_unreadable",
			Status:  "warn",
			Message: fmt.Sprintf("Cannot read companion registry: %v", err),
		}}
	}
	canonical, err := registry.CanonicalRoot(root)
	if err != nil {
		canonical = root
	}
	var out []opsCompanion
	for _, entry := range file.Entries {
		if entry.Adapter != companionSupervisedAdapter || entry.Root != canonical {
			continue
		}
		companion := opsCompanion{
			Root:    entry.Root,
			Agent:   entry.Agent,
			Adapter: entry.Adapter,
			Target:  entry.Target,
			State:   string(entry.State),
		}
		// Probe the entry's process-lifetime lock. A registry row is only as
		// alive as the lock its supervisor holds;
		// a kill -9ed up leaves an "active" row behind. A not-held lock
		// downgrades the projected state to stale - the same classification
		// amq-keepalive doctor --ops prints, so the two faces of doctor
		// agree. A probe error never invents a verdict: the state stays as
		// recorded and the failure is surfaced as unknown.
		held, probeErr := registry.ProbeLifetimeLock(regPath, entry.ID)
		switch {
		case probeErr != nil:
			companion.Lock = "unknown"
			companion.ProbeError = probeErr.Error()
		case held:
			companion.Lock = "held"
		default:
			companion.Lock = "not-held"
			companion.State = "stale"
		}
		if !entry.LastSeenBySupervisor.IsZero() {
			companion.LastSeen = entry.LastSeenBySupervisor.UTC().Format(time.RFC3339)
		} else if !entry.LastAttach.IsZero() {
			companion.LastSeen = entry.LastAttach.UTC().Format(time.RFC3339)
		}
		out = append(out, companion)
	}
	return out, nil
}

func checkOperatorGate(root string, now time.Time) *opsOperatorGate {
	inboxNew := fsq.AgentInboxNew(root, reservedHumanHandle)
	entries, err := os.ReadDir(inboxNew)
	if err != nil {
		return nil
	}
	gate := &opsOperatorGate{}
	for _, entry := range entries {
		if !opsMessageEntry(entry) {
			continue
		}
		gate.OpenCount++
		info, err := entry.Info()
		if err != nil {
			continue
		}
		at := info.ModTime()
		if gate.OldestGateAt.IsZero() || at.Before(gate.OldestGateAt) {
			gate.OldestGateAt = at.UTC()
		}
	}
	if !gate.OldestGateAt.IsZero() {
		gate.OldestGateAgeSeconds = math.Round(max(0, now.Sub(gate.OldestGateAt).Seconds()))
	}
	return gate
}

func discoveredWakeLockAgents(root string, configured []string) []string {
	seen := make(map[string]struct{}, len(configured))
	agents := make([]string, 0, len(configured))
	for _, agent := range configured {
		if validateWakeLockAgentForInspection(root, agent) != nil {
			continue
		}
		if _, ok := seen[agent]; ok {
			continue
		}
		seen[agent] = struct{}{}
		agents = append(agents, agent)
	}

	discovered, err := fsq.ListAgents(root)
	if err != nil {
		return agents
	}
	for _, agent := range discovered {
		if _, ok := seen[agent]; ok {
			continue
		}
		if err := validateWakeLockAgentForInspection(root, agent); err != nil {
			continue
		}
		seen[agent] = struct{}{}
		agents = append(agents, agent)
	}
	return agents
}

type wakeRepairAssessment struct {
	TargetPresent   bool
	TargetReason    string
	RepairAvailable bool
	RepairReason    string
	Repair          string
}

type wakeTargetReader func() (wakeTarget, bool, error)
type wakeRepairFloorValidator func(wakeTarget) error

func assessWakeRepair(
	root, agent string,
	inspection wakeLockInspection,
	readTarget wakeTargetReader,
	validateFloor wakeRepairFloorValidator,
) wakeRepairAssessment {
	var assessment wakeRepairAssessment
	target, exists, targetErr := readTarget()
	assessment.TargetPresent = exists
	if targetErr != nil {
		assessment.TargetReason = targetErr.Error()
	} else if exists {
		if err := validateWakeTarget(target, root, agent); err != nil {
			assessment.TargetReason = err.Error()
		} else if err := validateWakeTargetMatchesLock(inspection.Lock, target); err != nil {
			assessment.TargetReason = err.Error()
		}
	}

	ownerBound := classifyWakeClaimForGenericTransition(inspection) == wakeClaimAuthoritative
	if inspection.Status != wakeLockStale || ownerBound ||
		!assessment.TargetPresent || assessment.TargetReason != "" ||
		validateWakeLockRepairable(inspection) != nil {
		return assessment
	}
	if err := validateFloor(target); err != nil {
		assessment.RepairReason = err.Error()
		return assessment
	}
	if err := checkWakeStart(root); err != nil {
		assessment.RepairReason = err.Error()
		return assessment
	}
	assessment.RepairAvailable = true
	assessment.Repair = wakeRepairCommand(root, agent)
	return assessment
}

func checkWakeLocksWithHints(root string, agents []string, fix bool) ([]opsWakeLock, []opsHint) {
	return checkWakeLocksWithHintsSchema(root, agents, fix, wakeCheckSchemaV1)
}

func checkWakeLocksWithHintsSchema(
	root string,
	agents []string,
	fix bool,
	jsonSchema int,
) ([]opsWakeLock, []opsHint) {
	var locks []opsWakeLock
	var hints []opsHint
	appendLock := func(
		agent string,
		lock opsWakeLock,
		inspection wakeLockInspection,
		staleBinary bool,
		stage wakeRestartStageDiagnostic,
	) {
		fixCommand := lock.Fix
		decorateOpsWakeLockWithWakeCheck(
			root,
			agent,
			&lock,
			inspection,
			staleBinary,
			jsonSchema == wakeCheckSchemaV2,
		)
		lock.RestartStagePath = stage.Path
		lock.RestartStageStatus = stage.Status
		lock.RestartStageReason = stage.Reason
		applyWakeBinaryDirGoneOpsReason(&lock, inspection, stage)
		// A structurally stale or owner-bound lock cannot be removed by the
		// generic doctor command it was given above or by any shadow branch;
		// do not direct a repeat of a refused fix. Authoritative claims retain
		// recover-owner instead.
		if inspection.Status == wakeLockStale &&
			strings.HasPrefix(lock.Fix, "amq doctor ") &&
			(!wakeLockStaleFromProcessExamination(inspection) ||
				classifyWakeClaimForGenericTransition(inspection) == wakeClaimAuthoritative) {
			lock.Fix = ""
		}
		if lock.HealthStatus == wakeHealthUnresponsive || lock.HealthStatus == wakeHealthDegraded {
			hints = append(hints, opsHint{
				Code:   "wake_loop_" + lock.HealthStatus,
				Status: "warn",
				Message: fmt.Sprintf("%s notification loop is %s: %s; %s",
					agent, lock.HealthStatus, lock.HealthDetail, lock.NextAction),
			})
		}
		if fixCommand != "" && (stage.Status != "" || lock.Reason == wakeReasonBinaryDirGone) {
			lock.Fix = fixCommand
		}
		if lock.WakeCheckDecision != nil && lock.WakeCheckDecision.Platform.WakeSupported {
			status := lock.WakeCheckDecision.Wake.Status
			lock.NotifierAbsent = status == string(wakeLockMissing) || status == string(wakeLockStale)
		} else {
			lock.NotifierAbsent = !inspection.Exists || inspection.Status == wakeLockStale
		}
		locks = append(locks, lock)
	}
	for _, agent := range agents {
		if validateWakeLockAgentForInspection(root, agent) != nil {
			continue
		}
		mutationAuthorized := fsq.ValidateHandle(agent) == nil
		inspection := inspectWakeLock(root, agent)
		stage := diagnoseWakeRestartStage(root, agent, inspection)
		if !inspection.Exists {
			if stage.Status == "" {
				continue
			}
			lock := opsWakeLock{
				Status: string(wakeLockMissing),
				Agent:  agent,
				Root:   inspection.Root,
				Lock:   inspection.LockPath,
				Reason: inspection.Reason,
				Fix:    doctorRootCommandForOS(root, "", runtime.GOOS, "--fix-wake-locks"),
			}
			if fix {
				fixErr := fixWakeRestartResidueWithoutLock(root, agent)
				inspection = inspectWakeLock(root, agent)
				stage = diagnoseWakeRestartStage(root, agent, inspection)
				if fixErr != nil {
					lock.Status = "error"
					lock.Reason = fixErr.Error()
				} else {
					lock.Fix = ""
					lock.Status = "fixed"
					lock.Reason = ""
					lock.Removed = true
				}
				lock.Mutation = &opsWakeMutation{
					Status:  lock.Status,
					Reason:  lock.Reason,
					Removed: lock.Removed,
				}
			}
			appendLock(agent, lock, inspection, false, stage)
			continue
		}
		staleBinary := false
		wakeBinaryInspectionError := ""
		if hint, ok, err := checkStaleWakeBinaryHint(inspection); err != nil {
			wakeBinaryInspectionError = err.Error()
		} else if ok {
			hints = append(hints, hint)
			staleBinary = true
		}
		if hint, ok := outdatedDialogWakeHint(inspection); ok {
			hints = append(hints, hint)
		}

		lock := opsWakeLock{
			Status:          string(inspection.Status),
			Agent:           agent,
			Root:            inspection.Root,
			Lock:            inspection.LockPath,
			PID:             inspection.PID,
			TTY:             strings.TrimSpace(inspection.Lock.TTY),
			Started:         strings.TrimSpace(inspection.Lock.Started),
			Reason:          inspection.Reason,
			InspectionError: wakeBinaryInspectionError,
			CurrentTerminal: doctorWakeLockOnCurrentTerminal(inspection),
		}
		ownerBound := classifyWakeClaimForGenericTransition(inspection) == wakeClaimAuthoritative
		if ownerBound && mutationAuthorized {
			lock.Fix = wakeRecoverOwnerCommand(root, agent)
		}
		if isLiveRawOrphan(inspection) {
			lock.Status = "live-raw-orphan"
			lock.Reason = "live raw wake orphan; stop the owning terminal or launchd supervisor"
		}
		if !mutationAuthorized {
			appendLock(agent, lock, inspection, staleBinary, stage)
			continue
		}
		assessment := assessWakeRepair(
			root,
			agent,
			inspection,
			func() (wakeTarget, bool, error) {
				return readWakeTargetFromStateForInspection(root, agent, inspection)
			},
			func(target wakeTarget) error {
				return validateWakeRepairFloorAvailable(root, agent, inspection, target)
			},
		)
		lock.TargetReason = assessment.TargetReason
		if assessment.TargetPresent {
			lock.Target = wakeTargetPath(root, agent)
			lock.TargetPresent = true
		}
		if inspection.Status == wakeLockStale {
			if !wakeLockStaleFromProcessExamination(inspection) {
				lock.Reason = inspection.Reason + "; not repairable because the process was not examined"
				appendLock(agent, lock, inspection, staleBinary, stage)
				continue
			}
			if ownerBound {
				appendLock(agent, lock, inspection, staleBinary, stage)
				continue
			}
			lock.Fix = doctorRootCommandForOS(root, "", runtime.GOOS, "--fix-wake-locks")
			lock.RepairAvailable = assessment.RepairAvailable
			lock.RepairReason = assessment.RepairReason
			lock.Repair = assessment.Repair
			if fix {
				guardErr := fixStaleWakeLockForDoctor(root, agent, &inspection, &lock)
				// The mutation helper may retain an agent-directory capability across
				// a pathname replacement. Keep its mutation outcome, but classify the
				// notifier from a fresh canonical inspection.
				inspection = inspectWakeLock(root, agent)
				staleBinary = false
				lock.RepairAvailable = false
				lock.Repair = ""
				lock.RepairReason = ""
				if guardErr != nil {
					lock.Status = "error"
					lock.Reason = guardErr.Error()
				}
				lock.Mutation = &opsWakeMutation{
					Status:  lock.Status,
					Reason:  lock.Reason,
					Removed: lock.Removed,
				}
			}
		}
		if fix && wakeForeignGenericLock(inspection) {
			// Doctor has no authority to prove another machine's wake dead; the
			// operator supersedes it by rerunning the original launch with -y.
			lock.Mutation = &opsWakeMutation{
				Status: "preserved",
				Reason: "written on another machine; confirm it no longer uses this root, then rerun the original launch with -y",
			}
		}
		if fix {
			stage = diagnoseWakeRestartStage(root, agent, inspection)
			// With the lock gone and no restart residue left, a repeat of the
			// command has nothing to fix.
			if !inspection.Exists && stage.Status == "" {
				lock.Fix = ""
			}
		}
		appendLock(agent, lock, inspection, staleBinary, stage)
	}
	return locks, hints
}

// validateWakeLockAgent ensures diagnostics cannot follow an agent directory
// symlink (including one pointing outside this AMQ root). Missing directories
// remain valid for configured agents: inspectWakeLock will simply report no
// lock, preserving diagnostics for partially initialized roots.
func validateWakeLockAgent(root, agent string) error {
	if err := fsq.ValidateHandle(agent); err != nil {
		return err
	}
	return validateWakeLockAgentPath(root, agent)
}

func validateWakeLockAgentForInspection(root, agent string) error {
	if err := fsq.ValidateLegacyHandleForInspection(agent); err != nil {
		return err
	}
	return validateWakeLockAgentPath(root, agent)
}

func validateWakeLockAgentPath(root, agent string) error {
	path := fsq.AgentBase(root, agent)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("agent directory is a symlink")
	}
	if !info.IsDir() {
		return fmt.Errorf("agent path is not a directory")
	}
	return nil
}

func wakeRepairCommand(root, agent string) string {
	return wakeRepairRemedy(root, agent).String()
}

func wakeRecoverOwnerCommand(root, agent string) string {
	return wakeRecoverOwnerRemedy(root, agent).String()
}

func shellQuoteArg(value string) string {
	if value == "" {
		return "''"
	}
	if strings.IndexFunc(value, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z':
			return false
		case r >= 'A' && r <= 'Z':
			return false
		case r >= '0' && r <= '9':
			return false
		case strings.ContainsRune("@%_+=:,./-", r):
			return false
		default:
			return true
		}
	}) == -1 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func checkGlobalRootHint() []opsHint {
	_, err := loadGlobalAmqrc()
	if err != nil {
		globalEnv := os.Getenv(envGlobalRoot)
		if globalEnv == "" {
			return []opsHint{{
				Code:    "global_root_missing",
				Status:  "warn",
				Message: "No global AMQ config found (~/.amqrc or AMQ_GLOBAL_ROOT). Agents spawned by external orchestrators may not find AMQ.",
			}}
		}
		return []opsHint{{
			Code:    "global_root_configured",
			Status:  "ok",
			Message: fmt.Sprintf("Global root configured via AMQ_GLOBAL_ROOT=%s", globalEnv),
		}}
	}
	return []opsHint{{
		Code:    "global_root_configured",
		Status:  "ok",
		Message: "Global root configured via ~/.amqrc",
	}}
}
