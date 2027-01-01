package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
	"github.com/avivsinai/agent-message-queue/internal/wakecmd"
)

type wakeConfig struct {
	me            string
	root          string
	session       string
	humanAddress  string
	injectCmd     string
	injectVia     string // external command for injection (replaces TIOCSTI)
	injectArgs    []string
	wakeOwner     *wakeOwner
	settings      wakeSettings                                    // live policy; replaced only by reloadSettings on the loop goroutine
	injectViaHook func(text string) (stderr string, runErr error) // test-only: deterministic inject bypass
	strict        bool
	fallbackWarn  bool
	injectMode    string // auto, raw, paste
	native        wakeNativeNotifier
	nativeScanAt  time.Time
	// harness is the program the wake types into, as coop exec named it
	// (--harness). Empty for a bare amq wake, which guesses from the handle.
	harness                   string
	requestedInjectMode       string
	retryUntil                string
	legacyTIOCSTIDemoted      bool
	debug                     bool
	interruptKey              string
	controlStopReason         func() string
	lastInterrupt             time.Time
	controlStop               <-chan struct{}
	healthRequests            <-chan wakeHealthRequest
	restartSignals            chan os.Signal
	beforeTerminalWrite       func() error
	terminalWrite             func(string, func() error) error
	inspectTerminalGeneration func() wakeLockInspection
	terminalGeneration        string
	terminalImageVersion      string
	terminalTTY               string
	piInputWait               time.Duration
	piInputProbe              func() (bool, error)
	piInputSettled            bool
	selfUpgrade               wakeSelfUpgradeState
	baselineRequested         bool
	baselineInherited         bool
	baselineExisting          map[string]wakeFileIdentity
	inputDelivery             wakeInputDeliveryState
	activeSeatExit            *wakeExitAttempt
	ownTextPending            bool
	ownSubmitPending          bool
	inputGuard                *wakeInputGuard
	reportedInputGuard        string
	reportedDraftSensorOff    bool
	inputRecoveryRequired     bool
	heldHookSubmitted         map[string]wakeFileIdentity
	heldHookSession           string
	doorbell                  wakeDoorbellState
	holds                     map[string]wakeHold    // set by each inbox scan for the doorbell plan
	cohortIDs                 []string               // set by each inbox scan: the header ids of the mail it would announce
	dispatchCohort            map[string]os.FileInfo // eligible physical files authorizing this peer dispatch; nil outside the scan
	cohortUnreadable          bool                   // set by each inbox scan: a pending file has no readable header id
	// settingsSource reads .wake.settings (raw bytes, whether it exists). nil
	// disables live settings: direct loop tests and legacy callers.
	settingsSource            func() ([]byte, bool, error)
	settingsObserved          wakeSettingsObservation
	machineSettingsSource     func() ([]byte, bool, error) // reads ~/.amq/wake.settings with settingsSource; nil = no machine layer
	machineSettingsObserved   wakeSettingsObservation
	machineSettingsPath       string             // resolved machine file path, for messages
	settingsLayers            wakeSettingsLayers // the last good docs cfg.settings is made of
	settingsUnseeded          bool               // an unseeded resume runs argv settings until its seed lands
	settingsTicks             <-chan time.Time
	holdPolicyChanged         bool                                             // consumed by the next inbox scan that builds holds
	attendedChanged           bool                                             // an attended change reset the cohort: the next scan delivers what waits
	reRingChanged             bool                                             // a new re-ring delay needs its pending deadline retimed
	dialogSource              func(now time.Time) (wakeDialogState, error)     // reads .wake.dialog; nil = no dialog guard (direct loop tests)
	piBridgeLivenessRead      func(now time.Time) (wakePiBridgeLiveness, bool) // reads the pi bridge heartbeat; nil = the real file read
	piBridgeOwnerProof        func(pid int) error                              // proves the bridge pid is the wake owner process; nil = the real proof
	piBridgeResultsSeen       map[string]bool                                  // doorbell result files the attempt ledger already recorded
	piBridgeAttemptsProcessed map[string]bool                                  // doorbell attempts whose decision this wake already acted on
	piBridgeParkedAttempts    map[string]bool                                  // attempt ids published as non-stacking offers, retained until their groups retire
	piBridgeCadenceDone       map[string]bool                                  // doorbell attempts whose presentation already advanced the cohort's cadence
	piBridgeFailures          int                                              // consecutive failed doorbell turns for the current unread cohort
	piBridgeFailureCohort     string                                           // id-set key the failure count belongs to; a drain or new mail resets it
	piBridgeFailureCounted    map[string]bool                                  // doorbell attempts already counted as failures
	piBridgeAttemptCohort     map[string]string                                // attempt id -> its publish-time cohort key, until the attempt is counted
	piBridgeFailed            bool                                             // this cohort's one terminal doorbell_turns_failed line already fired
	piBridgeHold              wakePiBridgeHoldLog                              // the last logged hold and its unread cohort
	piBridgeHoldActive        bool                                             // the uncertain bridge owns the held-notice ladder
	lastPiBridgeBypassDetail  string                                           // R4: named reason why the pi bridge was not used on a pi-family terminal write
	commands                  *wakeCommands                                    // the owner command queue the wake types (wakecmd); nil = none
	dialogHold                wakeDialogState                                  // the state last held for, so each change logs once
	dialogHoldBusy            bool                                             // the last hold was a busy harness turn, so a change of cause logs once
	dialogHoldGeneration      string                                           // the marker version the held notice ladder belongs to
	dialogHoldReason          func(time.Time) wakeDialogHoldCause              // why the marker holds input; nil = a generic dialog
	dialogHoldDetail          func(now time.Time) string                       // the marker's event, kind, harness, tool and age for the wake log; nil = none
	desktopNotify             func(title, body string) error                   // the held-doorbell desktop notice; nil = none (direct loop tests)
	startupTrustRelease       func() bool                                      // a Startup marker closed only by the harness's trust record; nil = never
	startupReleaseAttempted   bool                                             // input reached the terminal after a trust release
	startupInputProven        bool                                             // a drain followed a post-release attempt, so the harness accepts input
	// set by each inbox scan alongside cohortIDs; no message body is read
	cohortUrgentIDs               []string
	piBridgeUrgentHoldOnce        bool
	piBridgeUrgentSeen            map[string]bool
	recordSettingsApplied         func(wakeSettingsAppliedStatus) error
	pendingSettingsApplied        *wakeSettingsAppliedStatus
	doorbellNow                   func() time.Time
	lastAttemptAttention          bool
	lastAttemptTransientAttention bool
	lastInjectorOutcome           wakeInjectorOutcome
	lastInjectorDetail            string
	lastPersistedNotifierStatus   string
	skipExternalInjector          bool
	terminalInjectorCohort        []string
	terminalInjectorMode          string
	terminalInjectorPhysical      map[string]*wakeFileIdentity
	notificationAttempt           *notificationattempt.Lifecycle
	notificationAttemptPhysical   map[string]*wakeFileIdentity
	onBaselineReady               func(map[string]wakeFileIdentity) error
	onPrepared                    func(wakeAdmissionWatcher) error
	retainedAgent                 wakeRetainedAgent
	retainedInbox                 wakeInboxReader
	// retainedInboxRebindable marks whether cfg.retainedInbox is the
	// ordinary-recoverable inbox (rebindWatcher can rearm it after a
	// remove/recreate) or a caller-provided retained inbox that cannot be
	// rebound. See wakeInboxCanonicalMismatchError for how it routes a
	// canonical mismatch.
	retainedInboxRebindable       bool
	touchPresence                 func() error
	maintenanceTicks              <-chan time.Time
	maintenanceOutputs            []*os.File
	preconditionCheck             func(*wakeConfig) error
	onPendingNotify               func()
	onNotificationAttemptStart    func()
	onNotificationAttemptComplete func()
	recordNotifierStatus          func(status, mode, reason string) error
	pendingNotifierStatus         *wakeNotifierStatus
	recordDoorbellStatus          func(parked bool, attempts uint, inputHold, inputHoldUntil string) error
	pendingDoorbellStatus         *wakeDoorbellStatus
	reportedDoorbellStatus        wakeDoorbellStatus
	recordAttention               func(wakeAttentionEmission) error
	attentionEnv                  func(string) string
	attentionIsTTY                func() bool
	attentionIsForeground         func() bool // the wake leads the attention terminal's foreground group
	attentionWrite                func([]byte) (int, error)
	logNotices                    *wakeLogNoticeFold // folds repeated notices when attention output is a log
	diagnosticIsTTY               func() bool
	diagnosticIsForeground        func() bool // the wake leads the stderr terminal's foreground group

	publishedChannel wakeChannel
	hookYieldReason  string
}

type wakeNotifierStatus struct {
	status string
	mode   string
	reason string
}

type wakeDoorbellStatus struct {
	parked         bool
	attempts       uint
	inputHold      string
	inputHoldUntil string
}

const maxWakeNotificationSenderClauses = 8

type wakeInjectorOutcome uint8

const (
	wakeInjectorOutcomeNone wakeInjectorOutcome = iota
	wakeInjectorOutcomeAccepted
	wakeInjectorOutcomeDeferred
	wakeInjectorOutcomeUncertain
	wakeInjectorOutcomeFailed
	wakeInjectorOutcomeLegacy
)

type wakeInputDeliveryPhase uint8

const (
	wakeInputDeliveryIdle wakeInputDeliveryPhase = iota
	wakeInputPayloadPending
	wakeInputRawPreludePending
	wakeInputPrimarySubmitPending
	wakeInputRawFirstSubmitQueued
	wakeInputRawRescuePending
	wakeInputRawRescueQueued
	// wakeInputRawPayloadQueued: the raw text is written; the submit key
	// waits until the terminal reader has taken it.
	wakeInputRawPayloadQueued
)

type wakeInputDeliveryState struct {
	phase   wakeInputDeliveryPhase
	mode    string
	payload string
	// guardInput is fixed when the delivery starts, so turning the
	// input_guard setting on applies from the next delivery. Turning it off
	// applies at once: every guard decision also reads the setting.
	guardInput bool
	// oneSubmit marks the owner's command: it sends no rescue Enter (the
	// command can open a picker, and a second Enter would choose in it),
	// and its Enter is sent only while the command still verifies.
	oneSubmit           bool
	acceptedBytes       int
	acceptanceUncertain bool
}

func (state *wakeInputDeliveryState) reset() {
	*state = wakeInputDeliveryState{}
}

func (state wakeInputDeliveryState) pending() bool {
	return state.phase != wakeInputDeliveryIdle
}

func (state wakeInputDeliveryState) confirmedInput() bool {
	return state.acceptedBytes > 0 ||
		(state.phase != wakeInputDeliveryIdle &&
			state.phase != wakeInputPayloadPending)
}

func (state wakeInputDeliveryState) blocksDemotion() bool {
	return state.confirmedInput() || state.acceptanceUncertain
}

type wakeAdmissionWatcher interface {
	Errors() <-chan error
}

// wakeNativeNotifier sends advisory doorbells through the bound harness queue.
// It never grants terminal input authority.
type wakeNativeNotifier interface {
	Notify(map[string]os.FileInfo, time.Time, func() error) (bool, error)
	Observe() (bool, error)
	Close() error
}

type wakeRetainedAgent interface {
	isWakeRetainedAgent()
}

type wakeInboxReader interface {
	ReadDir() ([]os.DirEntry, error)
	ReadHeader(name string) (format.Header, error)
}

type wakeInboxFileInfoReader interface {
	FileInfo(name string) (os.FileInfo, error)
}

type wakeInboxScanError struct {
	err error
}

func (err *wakeInboxScanError) Error() string {
	return err.err.Error()
}

func (err *wakeInboxScanError) Unwrap() error {
	return err.err
}

// wakeOwnershipLossError signals the retained wake inbox/agent directory no
// longer matches the canonical namespace (a directory swap detached it).
// classifyWakeFailure routes it as wakeFailureFatal so the caller exits /
// re-admits instead of looping in ordinary scan retry. Defined here
// (platform-agnostic) so notifyNewMessages can return it on every GOOS.
type wakeOwnershipLossError struct {
	reason string
}

func (err *wakeOwnershipLossError) Error() string {
	return err.reason
}

func newWakeOwnershipLoss(reason string) error {
	return &wakeOwnershipLossError{reason: reason}
}

// errWakeDirectoryRevoked signals that a retained wake directory's vnode was
// revoked, as when its volume is force-detached. A revoked descriptor never
// heals, and reopening the directory by path would claim ownership outside the
// acquire protocol, so the wake exits instead of rearming.
var errWakeDirectoryRevoked = errors.New("wake directory was revoked: its volume was detached")

// wakeInboxCanonicalMismatchError signals that the retained wake inbox no
// longer matches the canonical namespace (a directory swap detached it). It
// carries the one rule for canonical authority loss:
//   - It is DISTINCT from wakeInboxScanError. The loop routes
//     wakeInboxScanError to ordinary scan retry without invalidating the
//     watcher, so a mismatch reported as a scan error would loop on the same
//     detached inbox. Ordinary transient read failures (EIO/ESTALE) stay
//     wakeInboxScanError.
//   - The loop handles it before the scan-retry path, and
//     classifyCanonicalMismatch routes it by rebindability. A rebindable
//     inbox drops the watcher and the retained inbox, so rebindWatcher
//     re-arms from the canonical path on the next scan-retry tick: a
//     legitimate remove/recreate is a rearm. A caller-provided retained inbox
//     cannot be rebound, so the mismatch is fatal (classifyWakeFailure ->
//     wakeFailureFatal), as in rebindWatcher's retained-authority handling.
type wakeInboxCanonicalMismatchError struct {
	detachedPath string
	cause        error
}

func (err *wakeInboxCanonicalMismatchError) Error() string {
	if err.cause != nil {
		return fmt.Sprintf("wake inbox %s no longer matches retained authority: %v", err.detachedPath, err.cause)
	}
	return fmt.Sprintf("wake inbox %s no longer matches retained authority", err.detachedPath)
}

func (err *wakeInboxCanonicalMismatchError) Unwrap() error { return err.cause }

// canonicalMismatchDisposition describes how the caller (attemptNotification)
// routes a wakeInboxCanonicalMismatchError detected by notifyNewMessages.
type canonicalMismatchDisposition int

const (
	canonicalMismatchNone canonicalMismatchDisposition = iota
	// canonicalMismatchRebindableRearm: the retained inbox is rebindable
	// (ordinary-recoverable). Invalidate the watcher + retained inbox so
	// rebindWatcher re-arms from the canonical path on the next inbox-scan-
	// retry tick, then ordinary scan retry. A legitimate remove/recreate is a
	// rearm, not a fatal swap.
	canonicalMismatchRebindableRearm
	// canonicalMismatchFatal: the retained inbox cannot be rebound. Terminal
	// exit (mirrors rebindWatcher's retained-authority handling).
	canonicalMismatchFatal
)

// classifyCanonicalMismatch decides how the caller routes a canonical inbox
// mismatch (see wakeInboxCanonicalMismatchError). err must be (or wrap)
// *wakeInboxCanonicalMismatchError; if not, it returns canonicalMismatchNone.
//
// This is the testable core of the routing decision extracted from
// attemptNotification (a closure); the full loop applies the watcher
// invalidation/rearm side effects based on this disposition.
func classifyCanonicalMismatch(err error, rebindable bool) canonicalMismatchDisposition {
	var mismatch *wakeInboxCanonicalMismatchError
	if !errors.As(err, &mismatch) {
		return canonicalMismatchNone
	}
	if rebindable {
		return canonicalMismatchRebindableRearm
	}
	return canonicalMismatchFatal
}

type wakeTerminalPartialProgressError struct {
	err error
}

func (err *wakeTerminalPartialProgressError) Error() string {
	return err.err.Error()
}

func (err *wakeTerminalPartialProgressError) Unwrap() error {
	return err.err
}

func isWakeTerminalPartialProgress(err error) bool {
	var partial *wakeTerminalPartialProgressError
	return errors.As(err, &partial)
}

type wakeInputDemotionBlockedError struct {
	err error
}

func (err *wakeInputDemotionBlockedError) Error() string {
	return "terminal input has confirmed or uncertain progress; refusing to discard its exact completion debt: " + err.err.Error()
}

func (err *wakeInputDemotionBlockedError) Unwrap() error {
	return err.err
}

func isWakeInputDemotionBlocked(err error) bool {
	var blocked *wakeInputDemotionBlockedError
	return errors.As(err, &blocked)
}

type wakeTerminalProgressUncertainError struct {
	err error
}

func (err *wakeTerminalProgressUncertainError) Error() string {
	return "terminal input acceptance is uncertain; refusing to replay: " + err.err.Error()
}

func (err *wakeTerminalProgressUncertainError) Unwrap() error {
	return err.err
}

func isWakeTerminalProgressUncertain(err error) bool {
	var uncertain *wakeTerminalProgressUncertainError
	return errors.As(err, &uncertain)
}

type wakeTerminalAcceptedProgress interface {
	wakeAcceptedBytes() int
}

const defaultInjectTimeout = 5 * time.Second
const (
	wakeInjectModeAuto         = "auto"
	wakeInjectModeRaw          = "raw"
	wakeInjectModePaste        = "paste"
	wakeInjectModeNone         = "none"
	wakeInjectModeClaudeNative = "claude-native"
	wakeRetryUntilDrained      = "drained"
	wakeRetryUntilInjected     = "injected"

	coopWakeDoorbell = harness.Doorbell

	rawInjectDrainTimeout      = 2 * time.Second
	rawInjectDrainPollInterval = 10 * time.Millisecond
	// rawInjectCRDrainTimeout bounds the wait for the submit CR itself to be
	// consumed before deciding whether the second rescue CR is safe to send.
	rawInjectCRDrainTimeout = 1 * time.Second
	// Three samples require two follow-up confirmations after the first quiet
	// observation, while adding at most two poll intervals to a real idle
	// transition. Any active sample resets the evidence.
	requiredInputQuietSamples = 3

	wakeInputRecoveryNotice = "AMQ terminal input delivery is incomplete; inspect the composer, run amq drain --include-body, then restart this agent session"
	// codexTUIEnterSuppressWindow mirrors codex-tui's
	// PASTE_ENTER_SUPPRESS_WINDOW (codex-rs/tui/src/bottom_pane/paste_burst.rs,
	// verified at rust-v0.144.1 and main): an Enter arriving within this window
	// after the last rapid-input char is inserted as a pasted newline instead
	// of submitting, and RE-EXTENDS the window by the same amount. Re-pin this
	// value if upstream codex-tui changes.
	codexTUIEnterSuppressWindow = 120 * time.Millisecond
	// rawInjectSettleDelay holds the submit CR after the notification text has
	// drained. A drained queue only proves the TUI read the bytes, not that its
	// paste-burst window expired: fast readers (codex-tui) consume injected
	// bytes within microseconds, and a CR landing inside the suppress window is
	// swallowed. The settle must clear the window with margin for scheduler and
	// timer jitter; the rescue CR uses the same spacing because a swallowed
	// Enter re-extends the window. Claude Code's Ink fork has no timing
	// heuristic (bracketed-paste markers only) and accepts any delay.
	rawInjectSettleDelay = codexTUIEnterSuppressWindow + 30*time.Millisecond
	// pasteSubmitReadCycleDelay keeps a paste-mode Enter out of the read that
	// takes the paste payload.
	pasteSubmitReadCycleDelay = 25 * time.Millisecond
)

func normalizeWakeRetryUntil(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return wakeRetryUntilDrained, nil
	}
	switch value {
	case wakeRetryUntilDrained, wakeRetryUntilInjected:
		return value, nil
	default:
		return "", fmt.Errorf(
			"invalid retry-until %q (supported: drained, injected)",
			raw,
		)
	}
}

// validateStoredWakeRetryUntil accepts only exact persisted wire values.
// CLI input may still use normalizeWakeRetryUntil; stored .wake.target /
// .wake.state bytes must be "", "drained", or "injected" with no whitespace/case folding.
func validateStoredWakeRetryUntil(raw string) error {
	switch raw {
	case "", wakeRetryUntilDrained, wakeRetryUntilInjected:
		return nil
	default:
		return fmt.Errorf(
			"noncanonical retry-until %q (stored values: empty, drained, injected)",
			raw,
		)
	}
}

var (
	tiocstiInject          = func(text string) error { return tiocsti.Inject(text) }
	waitForRawInputDrained = waitForTTYInputDrain
	waitForWakeInputQuiet  = waitForTTYInputQuiet
	rawInjectSleep         = time.Sleep
)

type wakeMsgInfo struct {
	filename string
	id       string
	from     string
	subject  string
	priority string
	labels   []string
}

type wakePayloadProvenance string

const (
	wakePayloadSystemFixed  wakePayloadProvenance = "system_fixed"
	wakePayloadPeerHeaders  wakePayloadProvenance = "peer_headers"
	wakePayloadOperatorFlag wakePayloadProvenance = "operator_flag"
	// wakePayloadOwnerCommand is a slash command from the owner's command
	// queue; only serveWakeCommands builds it.
	wakePayloadOwnerCommand wakePayloadProvenance = "owner_command"
)

type wakePayload struct {
	text       string
	provenance wakePayloadProvenance
	humanTitle string
	humanBody  string
}

type wakeNotification struct {
	recordInputDecision func(string, wakeInputDecision)
	input               wakePayload
	output              wakePayload
	submitOnly          bool
}

func peerWakeNotification(output string) wakeNotification {
	return wakeNotification{
		input: wakePayload{
			text:       coopWakeDoorbell,
			provenance: wakePayloadSystemFixed,
		},
		output: wakePayload{
			text:       output,
			provenance: wakePayloadPeerHeaders,
		},
	}
}

func validCoopWakeDoorbell(prompt string) bool {
	return prompt == coopWakeDoorbell
}

func operatorWakeNotification(text string) wakeNotification {
	payload := wakePayload{
		text:       text,
		provenance: wakePayloadOperatorFlag,
	}
	return wakeNotification{input: payload, output: payload}
}

type ttyInputState struct {
	pendingBytes int
	lastRead     time.Time
	hasLastRead  bool
}

func (s ttyInputState) active(now time.Time, quietFor time.Duration) (bool, string) {
	if s.pendingBytes > 0 {
		return true, "pending terminal input"
	}
	if quietFor <= 0 || !s.hasLastRead {
		return false, ""
	}
	age := now.Sub(s.lastRead)
	if age < 0 || age < quietFor {
		return true, "recent terminal input"
	}
	return false, ""
}

func inputDeferralDelay(state ttyInputState, now, deadline time.Time, quietFor, pollInterval time.Duration) time.Duration {
	delay := pollInterval
	if delay <= 0 {
		delay = 200 * time.Millisecond
	}

	if state.pendingBytes == 0 && state.hasLastRead && quietFor > 0 {
		untilQuiet := state.lastRead.Add(quietFor).Sub(now)
		if untilQuiet > 0 && untilQuiet < delay {
			delay = untilQuiet
		}
	}

	if remaining := deadline.Sub(now); remaining > 0 && remaining < delay {
		delay = remaining
	}
	if delay <= 0 {
		return 0
	}
	return delay
}

func waitForInputQuiet(
	sample func() (ttyInputState, error),
	nowFn func() time.Time,
	sleepFn func(time.Duration, ttyInputState, string),
	quietFor, maxHold, pollInterval time.Duration,
) (allowInjection bool, activeReason string, err error) {
	if maxHold <= 0 {
		return true, "", nil
	}

	deadline := nowFn().Add(maxHold)
	quietSamples := 0
	for {
		now := nowFn()
		state, sampleErr := sample()
		if sampleErr != nil {
			return true, "", sampleErr
		}

		active, reason := state.active(now, quietFor)
		if active {
			quietSamples = 0
		} else {
			quietSamples++
			if quietSamples >= requiredInputQuietSamples {
				return true, "", nil
			}
			reason = "quiet confirmation incomplete"
		}
		if !now.Before(deadline) {
			return false, reason, nil
		}

		delay := inputDeferralDelay(state, now, deadline, quietFor, pollInterval)
		if delay <= 0 {
			return false, reason, nil
		}
		sleepFn(delay, state, reason)
	}
}

func shouldDeferBeforeInject(cfg *wakeConfig, deferForInput bool) bool {
	return deferForInput && cfg.settings.deferWhileInput && cfg.injectVia == "" && cfg.injectMode != wakeInjectModeNone
}

// wakePendingMessages separates notification scheduling from evidence of
// what physically remains in the inbox.
type wakePendingMessages struct {
	eligible map[string]os.FileInfo
	physical map[string]os.FileInfo
	messages []wakeMsgInfo
}

func notifyNewMessages(cfg *wakeConfig) (result error) {
	if cfg.heldHookSession != "" {
		if state, _ := cfg.dialogState(); state == wakeDialogClosed || cfg.settings.attended {
			if err := cfg.finishHeldHook(); err != nil {
				return err
			}
		}
	}
	inboxNew := fsq.AgentInboxNew(cfg.root, cfg.me)
	if err := validateDispatchInbox(inboxNew, cfg.retainedInbox); err != nil {
		return err
	}
	// Only after the canonical check: a change is in force for this scan.
	cfg.reloadSettings()

	var entries []os.DirEntry
	var err error
	if cfg.retainedInbox != nil {
		entries, err = cfg.retainedInbox.ReadDir()
	} else {
		entries, err = os.ReadDir(inboxNew)
	}
	if err != nil {
		return &wakeInboxScanError{
			err: fmt.Errorf("read wake inbox %s: %w", inboxNew, err),
		}
	}

	var messages []wakeMsgInfo
	var interruptMessages []wakeMsgInfo
	interruptFiles := make(map[string]os.FileInfo)
	interruptCounts := make(map[string]int)
	physicalPending := make(map[string]os.FileInfo)
	currentPending := make(map[string]os.FileInfo)
	unreadable := false
	// Every message gets a hold, priority holds or not: the doorbell reads
	// an addition's urgency from it. A zero policy makes each hold due at
	// arrival, which holds nothing.
	holds := make(map[string]wakeHold)
	scanTime := cfg.wakeDoorbellNow()
	cfg.nativeScanAt = scanTime

	var keptSubmissions map[string]wakeFileIdentity
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
			continue
		}
		var fileInfo os.FileInfo
		var infoErr error
		if retained, ok := cfg.retainedInbox.(wakeInboxFileInfoReader); ok {
			fileInfo, infoErr = retained.FileInfo(name)
		} else {
			fileInfo, infoErr = entry.Info()
		}
		pendingInfo := fileInfo
		if infoErr != nil {
			pendingInfo = nil
		}
		if id, possible := cfg.heldHookSubmitted[name]; possible && (infoErr != nil || matchesWakeFileIdentity(id, fileInfo)) {
			if keptSubmissions == nil {
				keptSubmissions = make(map[string]wakeFileIdentity)
			}
			keptSubmissions[name] = id
			continue
		}
		if baselineIdentity, ignored := cfg.baselineExisting[name]; ignored {
			if infoErr == nil && matchesWakeFileIdentity(baselineIdentity, fileInfo) {
				continue
			}
			delete(cfg.baselineExisting, name)
		}
		// Baseline mail is in neither view: it never triggered a notice, so
		// it is no evidence about recovery either (as before passive mail).
		physicalPending[name] = pendingInfo

		var header format.Header
		if cfg.retainedInbox != nil {
			header, err = cfg.retainedInbox.ReadHeader(name)
		} else {
			header, err = format.ReadHeaderFile(filepath.Join(inboxNew, name))
		}
		if err != nil && os.IsNotExist(err) {
			delete(physicalPending, name)
			continue
		}
		if err == nil && !wakeEligible(header) {
			continue
		}
		currentPending[name] = pendingInfo
		// A corrupt header has no priority and counts as normal.
		holdPriority := ""
		if err == nil {
			holdPriority = header.Priority
		}
		holds[name] = newWakeHold(cfg.settings.holdPolicy(), holdPriority, pendingInfo, scanTime)
		if err != nil || header.ID == "" {
			// Its id is not a header id, so no hook can announce it.
			unreadable = true
		}
		if err != nil {
			// Count corrupt messages too
			messages = append(messages, wakeMsgInfo{filename: name, id: strings.TrimSuffix(name, filepath.Ext(name)), from: "unknown", subject: "(parse error)"})
			continue
		}

		from := strings.TrimSpace(header.From)
		if from == "" {
			from = "unknown"
		}
		subject := strings.TrimSpace(header.Subject)
		subject = sanitizeForTTY(subject)
		from = sanitizeForTTY(from)
		priority := strings.TrimSpace(header.Priority)

		info := wakeMsgInfo{
			filename: name,
			id:       header.ID,
			from:     from,
			subject:  subject,
			priority: priority,
			labels:   header.Labels,
		}

		messages = append(messages, info)

		if cfg.settings.interrupt && isInterruptMessage(info, cfg) {
			interruptFiles[name] = pendingInfo
			interruptMessages = append(interruptMessages, info)
			interruptCounts[from]++
		}
	}

	if cfg.injectMode == wakeInjectModeClaudeNative {
		if cfg.native == nil {
			return errors.New("native wake transport is unavailable; terminal fallback is prohibited")
		}
		consumed, err := cfg.native.Observe()
		if err != nil {
			return err
		}
		if consumed {
			cfg.doorbell.reset()
		}
	}
	cfg.holds = holds
	cleared := len(cfg.heldHookSubmitted) > 0 && len(keptSubmissions) == 0
	cfg.heldHookSubmitted = keptSubmissions
	if cleared {
		noteWakeSettingsApplied(cfg, cfg.settingsLayers.appliedStatus(cfg.settingsObserved, cfg.machineSettingsObserved))
	}
	cfg.cohortIDs = wakeMessageIDs(messages)
	cfg.cohortUrgentIDs = wakeUrgentMessageIDs(messages)
	cfg.cohortUnreadable = unreadable
	if cfg.notificationAttempt != nil && !wakeCohortStillEligible(cfg.notificationAttemptPhysical, currentPending) {
		cfg.closeCancelledProviderAttempt()
	}
	if cfg.holdPolicyChanged {
		// A live hold change re-times a held cohort from the same scan's holds,
		// before planHeld reads the deadline.
		cfg.doorbell.reholdForPolicy(currentPending, holds)
		cfg.holdPolicyChanged = false
	}
	if cfg.reRingChanged {
		cfg.doorbell.retimeUndrainedReRing(scanTime, cfg.settings.reRingAfter)
		cfg.reRingChanged = false
	}
	if cfg.attendedChanged {
		// A live attended change reset the cohort: this scan delivers one
		// notice for what waits under the new setting even with no inbox
		// event; the recorded cohort makes every later scan quiet again.
		// The normal path below delivers it if eligible mail waits.
		cfg.attendedChanged = false
	}
	if cfg.inputRecoveryRequired &&
		dischargeWakeInputRecoveryAfterProgress(cfg, physicalPending) &&
		len(messages) == 0 {
		return nil
	}
	if len(messages) == 0 {
		cfg.reconcilePiBridgeHold(physicalPending)
		if cfg.inputRecoveryRequired {
			// Filtering a still-present trigger is no evidence that the
			// consumer cleared uncertain input. Keep the recovery cohort
			// without scheduling attention for an ineligible backlog.
			cfg.doorbell.recoveryPending = false
			return nil
		}
		if cfg.startupReleaseAttempted && wakeCohortDrained(cfg.doorbell.cohort, physicalPending) {
			cfg.startupInputProven = true
		}
		if cfg.inputDelivery.acceptanceUncertain || cfg.inputDelivery.oneSubmit || !cfg.inputDelivery.pending() {
			cfg.doorbell.reset()
			persistWakeDoorbellStatusBestEffort(cfg)
			return cfg.inputDelivery.checkAcceptanceAfterInboxProgress()
		}
		cfg.cancelPeerDoorbell()
		dischargeWakeInputRecoveryAfterProgress(cfg, physicalPending)
		return nil
	}

	cfg.dispatchCohort = currentPending
	defer func() {
		cfg.dispatchCohort = nil
		if errors.Is(result, errWakeDoorbellStale) {
			cfg.cancelPeerDoorbell()
			result = nil
		}
	}()
	pending := wakePendingMessages{eligible: currentPending, physical: physicalPending, messages: messages}
	if cfg.injectMode != wakeInjectModeClaudeNative && cfg.settings.interrupt && len(interruptMessages) > 0 {
		cfg.dispatchCohort = interruptFiles
		interruptText := buildInterruptText(cfg.session, interruptMessages, interruptCounts, cfg.settings.previewLen, cfg.settings.interruptNotice)
		notice := peerWakeNotification(interruptText)
		if cfg.settings.interruptNotice != "" {
			notice = operatorWakeNotification(interruptText)
		}
		if cfg.inputRecoveryRequired {
			return deliverWithNotificationLedger(cfg, wakeMessageIDs(interruptMessages), notice, false, pending)
		}
		if cfg.injectMode == wakeInjectModeNone {
			return deliverWithNotificationLedger(cfg, wakeMessageIDs(interruptMessages), notice, false, pending)
		}
		if done, err := injectWakeInterruptKey(cfg, wakeMessageIDs(interruptMessages), currentPending); done {
			return err
		}
		return deliverWithNotificationLedger(cfg, wakeMessageIDs(interruptMessages), notice, false, pending)
	}

	var notice wakeNotification
	if cfg.injectCmd != "" {
		// Power user mode: inject the operator-authored command.
		text := "\n" + sanitizeForTTY(cfg.injectCmd) + "\n"
		notice = operatorWakeNotification(text)
	} else {
		notice = peerWakeNotification(
			buildNotificationText(cfg.session, messages, cfg.settings.previewLen),
		)
	}

	return deliverWithNotificationLedger(cfg, wakeMessageIDs(messages), notice, true, pending)
}

// injectWakeInterruptKey sends the configured interrupt key ahead of an
// interrupt notification when the interrupt window allows it. It reports
// whether the scan must end here, and with what result.
func injectWakeInterruptKey(
	cfg *wakeConfig,
	messageIDs []string,
	currentPending map[string]os.FileInfo,
) (bool, error) {
	now := time.Now()
	if _, held := cfg.hookYield(cfg.wakeDoorbellNow(), cfg.cohortIDs); held {
		return false, nil
	}
	if !cfg.settings.attended &&
		!usesCoopDoorbell(cfg) &&
		cfg.interruptKey != "" &&
		shouldInterruptNow(cfg, now) {
		if cfg.injectVia != "" {
			if terminalInjectorForCohort(cfg, messageIDs, currentPending) {
				// A failed injector is terminal for this unchanged cohort; the
				// notification step applies the same latch.
				return false, nil
			}
			allowed, guardErr := authorizeTerminalWrite(cfg)
			if guardErr != nil {
				return true, guardErr
			}
			if allowed {
				err := injectVia(cfg, cfg.interruptKey)
				if isWakeDispatchRefusal(err) {
					return true, err
				}
				cfg.lastInjectorOutcome = classifyWakeInjectorOutcome(err)
				if err != nil {
					cfg.lastInjectorDetail = err.Error()
				}
				switch cfg.lastInjectorOutcome {
				case wakeInjectorOutcomeAccepted, wakeInjectorOutcomeLegacy:
					// A legacy zero exit is transport success for compatibility;
					// only the accepted marker claims provider acceptance.
					cfg.lastInterrupt = now
					time.Sleep(50 * time.Millisecond)
				case wakeInjectorOutcomeDeferred:
					// Provider-side busy/transition is replayable, but must not
					// fall back to a second notification in this scan. Record the
					// deferral exactly like the notification path: arm the cohort
					// if this was its first attempt and advance the input retry
					// ladder with backoff, so the doorbell deadline stays armed
					// (no silent stall) and the injector is not re-invoked hot
					// against a provider that just declared busy. The ledger keeps
					// tracking the payload notification, not this control effect.
					recordWakeAttempt(cfg, cfg.wakeDoorbellNow(), currentPending, err)
					return true, err
				case wakeInjectorOutcomeUncertain:
					// The key may have landed. Hold the exact completion debt
					// and use recovery attention; never replay it.
					cfg.inputDelivery.acceptanceUncertain = true
					cfg.fallbackWarn = false
					return true, enterWakeInputRecovery(
						cfg,
						currentPending,
						&wakeInputDemotionBlockedError{err: err},
					)
				case wakeInjectorOutcomeFailed:
					// Terminal for this cohort, exactly as a failed payload
					// attempt: latch it so later scans do not rerun the injector,
					// and let the notification step run under the latch.
					cfg.terminalInjectorCohort = append([]string{}, messageIDs...)
					cfg.terminalInjectorMode = notificationAttemptMode(cfg)
					cfg.terminalInjectorPhysical = snapshotWakeFileIdentities(currentPending)
				}
			}
		} else {
			wrote, writeErr := writeTerminalChunk(cfg, cfg.interruptKey, wakeTerminalWriteInterrupt)
			if writeErr != nil {
				if isWakeDispatchRefusal(writeErr) {
					return true, writeErr
				}
				var authorityErr *wakeTerminalAuthorityError
				if errors.As(writeErr, &authorityErr) {
					return true, writeErr
				}
			}
			// The raw path can require positive terminal-write evidence
			// instead of inferring acceptance from a process exit status.
			if writeErr == nil && wrote {
				cfg.lastInterrupt = now
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	return false, nil
}

// wakeMessageIDs collects the non-empty IDs from a slice of wakeMsgInfo.
// Corrupt messages (parse error) use the filename stem as a fallback ID so
// they are still represented in the notification attempt ledger.
func wakeMessageIDs(messages []wakeMsgInfo) []string {
	ids := make([]string, 0, len(messages))
	for _, m := range messages {
		if m.id != "" {
			ids = append(ids, m.id)
		}
	}
	return ids
}

// bindWakeHumanNotice adds the person's notice for the scanned cohort. The
// harness text and its provenance stay as they are, so operator-configured
// input never replaces what the person reads.
func bindWakeHumanNotice(cfg *wakeConfig, output wakePayload, messages []wakeMsgInfo) wakePayload {
	if len(messages) > 0 {
		output.humanTitle, output.humanBody = wakeHumanNotice(cfg.humanAddress, messages, cfg.settings.previewLen)
	}
	return output
}

// deliverWithNotificationLedger wraps deliverNewMessageNotification with a
// durable notification attempt record. Raw TIOCSTI and attention-only paths
// retain the v1 byte-write record. External injectors use the v2 lifecycle so
// deferred provider dispatch keeps one AttemptID until it is accepted or
// terminally failed. The ledger NEVER blocks delivery.
func deliverWithNotificationLedger(
	cfg *wakeConfig,
	messageIDs []string,
	notice wakeNotification,
	deferForInput bool,
	pending wakePendingMessages,
) error {
	currentPending := pending.eligible
	notice.output = bindWakeHumanNotice(cfg, notice.output, pending.messages)

	if cfg.injectMode == wakeInjectModeClaudeNative {
		// Native delivery owns its strict pre-write uncertainty record.
		return deliverNewMessageNotification(cfg, notice, deferForInput, pending)
	}
	if len(messageIDs) == 0 {
		// No message IDs (e.g. an operator-injected command with no parsed
		// messages) — deliver without recording. The ledger records attempts
		// to notify about specific messages.
		return deliverNewMessageNotification(cfg, notice, deferForInput, pending)
	}
	if cfg.inputRecoveryRequired && cfg.notificationAttempt == nil {
		// Recovery attention is not a new provider attempt. Avoid creating an
		// orphaned prepared record while the exact terminal-input debt is held.
		return deliverNewMessageNotification(cfg, notice, deferForInput, pending)
	}
	if terminalInjectorForCohort(cfg, messageIDs, currentPending) {
		// A provider failure is terminal for the injector, but the existing
		// attention cadence may still remind the operator. Suppress only the
		// provider replay for this unchanged cohort; a new message cohort clears
		// this latch in ensureNotificationAttempt and can try the provider.
		previousSkip := cfg.skipExternalInjector
		cfg.skipExternalInjector = true
		defer func() { cfg.skipExternalInjector = previousSkip }()
		return deliverNewMessageNotification(cfg, notice, deferForInput, pending)
	}
	writer := cfg.notificationWriter()
	if cfg.injectVia == "" || cfg.injectMode == wakeInjectModeNone {
		var prepared notificationattempt.Record
		notice.recordInputDecision = func(status string, decision wakeInputDecision) {
			prepared.InputGuard = wakeInputGuardValue(status)
			if prepared.InputGuard != inputGuardOff {
				prepared.InputDecision = string(decision)
			}
		}
		var prepareErr error
		attempted := false
		previousAttemptStart := cfg.onNotificationAttemptStart
		cfg.onNotificationAttemptStart = func() {
			if previousAttemptStart != nil {
				previousAttemptStart()
			}
			attempted = true
			prepared, prepareErr = writer.Prepare(messageIDs, notificationAttemptMode(cfg))
			if notificationattempt.IsRotationOnly(prepareErr) {
				// The prepared record persisted; only journal rotation failed.
				if cfg.debug {
					_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: notification journal rotation: %v\n", prepareErr)
				}
				prepareErr = nil
			}
		}
		defer func() { cfg.onNotificationAttemptStart = previousAttemptStart }()
		deliverErr := deliverNewMessageNotification(cfg, notice, deferForInput, pending)
		if !attempted {
			return deliverErr
		}
		if prepareErr != nil {
			// The prepared write failed. Record a failed result so trace can
			// surface "recording failed" rather than a silent hole.
			if resultErr := writer.WriteFailure(prepared.AttemptID, messageIDs, notificationAttemptMode(cfg), prepareErr); resultErr != nil && cfg.debug {
				_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification attempt result: %v\n", resultErr)
			}
			return deliverErr
		}
		outcome := notificationattempt.OutcomeFailed
		detail := ""
		if deliverErr != nil {
			detail = deliverErr.Error()
		}
		if cfg.lastPiBridgeBypassDetail != "" {
			if detail == "" {
				detail = cfg.lastPiBridgeBypassDetail
			} else {
				detail = cfg.lastPiBridgeBypassDetail + "; " + detail
			}
		}
		switch {
		case deliverErr == nil, errors.Is(deliverErr, errWakeRescueSkipped):
			outcome = notificationattempt.OutcomeWritten
		case errors.Is(deliverErr, errWakeDoorbellStale), errors.Is(deliverErr, errWakePiBridgeWriteHeld):
			outcome = notificationattempt.StateCancelled
		}
		if resultErr := writer.Result(prepared, outcome, detail); resultErr != nil && cfg.debug {
			_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification attempt result: %v\n", resultErr)
		}
		if errors.Is(deliverErr, errWakePiBridgeWriteHeld) {
			return nil
		}
		return deliverErr
	}

	cfg.lastInjectorOutcome = wakeInjectorOutcomeNone
	var lifecycle *notificationattempt.Lifecycle
	var prepareErr error
	previousAttemptStart := cfg.onNotificationAttemptStart
	cfg.onNotificationAttemptStart = func() {
		if previousAttemptStart != nil {
			previousAttemptStart()
		}
		if lifecycle != nil || prepareErr != nil {
			return
		}
		lifecycle, prepareErr = ensureNotificationAttempt(cfg, writer, messageIDs, currentPending)
	}
	defer func() { cfg.onNotificationAttemptStart = previousAttemptStart }()
	deliverErr := deliverNewMessageNotification(cfg, notice, deferForInput, pending)
	if isTerminalInjectorOutcome(cfg.lastInjectorOutcome) {
		cfg.terminalInjectorCohort = append([]string{}, messageIDs...)
		cfg.terminalInjectorMode = notificationAttemptMode(cfg)
		cfg.terminalInjectorPhysical = snapshotWakeFileIdentities(currentPending)
	}
	if prepareErr != nil {
		if cfg.debug {
			_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification attempt: %v\n", prepareErr)
		}
		if lifecycle != nil && lifecycle.AttemptID != "" {
			// Best-effort requirement-3 marker: record that an attempt was
			// made but its prepared record could not be persisted, so trace
			// reports "recording failed" instead of "no attempt recorded".
			if resultErr := writer.WriteFailure(lifecycle.AttemptID, lifecycle.MessageIDs, lifecycle.Mode, prepareErr); resultErr != nil && cfg.debug {
				_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification attempt result: %v\n", resultErr)
			}
		}
		return deliverErr
	}
	if lifecycle == nil || cfg.lastInjectorOutcome == wakeInjectorOutcomeNone {
		return deliverErr
	}

	if lifecycle.State == notificationattempt.StateDeferred {
		if err := writer.Transition(lifecycle, notificationattempt.StateRetried, "provider retry attempted"); err != nil && cfg.debug {
			_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification retry: %v\n", err)
		}
	}
	state, detail := notificationAttemptLifecycleResult(cfg, deliverErr)
	if state == "" {
		return deliverErr
	}
	if state == notificationattempt.OutcomeWritten {
		// A legacy external injector wrote bytes but did not declare the v2
		// protocol. Preserve the byte-write taxonomy without claiming provider
		// acceptance.
		prepared := notificationattempt.Record{
			Schema:     notificationattempt.SchemaVersion,
			AttemptID:  lifecycle.AttemptID,
			Phase:      notificationattempt.PhasePrepared,
			MessageIDs: append([]string{}, lifecycle.MessageIDs...),
			Agent:      lifecycle.Agent,
			Mode:       lifecycle.Mode,
			State:      notificationattempt.StateAttempt,
		}
		if err := writer.Result(prepared, notificationattempt.OutcomeWritten, detail); err != nil && cfg.debug {
			_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist legacy notification result: %v\n", err)
		}
		cfg.notificationAttempt = nil
		cfg.notificationAttemptPhysical = nil
		return deliverErr
	}
	if err := writer.Transition(lifecycle, state, detail); err != nil && cfg.debug {
		_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: persist notification lifecycle: %v\n", err)
	}
	if state != notificationattempt.StateDeferred {
		cfg.notificationAttempt = nil
		cfg.notificationAttemptPhysical = nil
	}
	return deliverErr
}

func ensureNotificationAttempt(
	cfg *wakeConfig,
	writer *notificationattempt.Writer,
	messageIDs []string,
	currentPending map[string]os.FileInfo,
) (*notificationattempt.Lifecycle, error) {
	mode := notificationAttemptMode(cfg)
	if cfg.notificationAttempt != nil &&
		cfg.notificationAttempt.Agent == cfg.me &&
		cfg.notificationAttempt.Mode == mode &&
		sameWakeMessageIDs(cfg.notificationAttempt.MessageIDs, messageIDs) &&
		sameKnownWakeCohort(cfg.notificationAttemptPhysical, currentPending) &&
		cfg.notificationAttempt.State != notificationattempt.StateAccepted &&
		cfg.notificationAttempt.State != notificationattempt.StateFailed {
		return cfg.notificationAttempt, nil
	}
	lifecycle, err := writer.Begin(messageIDs, mode)
	if notificationattempt.IsRotationOnly(err) && lifecycle != nil {
		// The lifecycle record persisted; only journal rotation failed. This
		// IS a live attempt — cache it and continue, or a later transition
		// would begin a duplicate AttemptID for the same cohort.
		if cfg.debug {
			_, _ = fmt.Fprintf(os.Stderr, "amq wake [debug]: notification journal rotation: %v\n", err)
		}
		err = nil
	}
	if err != nil {
		// Begin may return the built identity with the error (append failure).
		// Pass it through so the caller can record "recording failed",
		// but do NOT cache an unpersisted lifecycle.
		return lifecycle, err
	}
	cfg.notificationAttempt = lifecycle
	cfg.notificationAttemptPhysical = snapshotWakeFileIdentities(currentPending)
	return lifecycle, nil
}

func terminalInjectorForCohort(
	cfg *wakeConfig,
	messageIDs []string,
	currentPending map[string]os.FileInfo,
) bool {
	return cfg != nil &&
		cfg.injectVia != "" &&
		len(cfg.terminalInjectorCohort) > 0 &&
		cfg.terminalInjectorMode == notificationAttemptMode(cfg) &&
		sameWakeMessageIDs(cfg.terminalInjectorCohort, messageIDs) &&
		sameKnownWakeCohort(cfg.terminalInjectorPhysical, currentPending)
}

func isTerminalInjectorOutcome(outcome wakeInjectorOutcome) bool {
	return outcome == wakeInjectorOutcomeFailed || outcome == wakeInjectorOutcomeUncertain
}

func classifyWakeInjectorOutcome(err error) wakeInjectorOutcome {
	if err == nil {
		return wakeInjectorOutcomeAccepted
	}
	// Legacy wraps the same terminal-progress detail as uncertain. Check it
	// first so marker-less exit zero keeps its compatibility meaning.
	if isWakeInjectorLegacy(err) {
		return wakeInjectorOutcomeLegacy
	}
	if isWakeInjectorDeferred(err) {
		return wakeInjectorOutcomeDeferred
	}
	if isWakeTerminalProgressUncertain(err) {
		return wakeInjectorOutcomeUncertain
	}
	return wakeInjectorOutcomeFailed
}

func sameWakeMessageIDs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	leftCopy := append([]string{}, left...)
	rightCopy := append([]string{}, right...)
	sort.Strings(leftCopy)
	sort.Strings(rightCopy)
	for i := range leftCopy {
		if strings.TrimSpace(leftCopy[i]) != strings.TrimSpace(rightCopy[i]) {
			return false
		}
	}
	return true
}

func notificationAttemptLifecycleResult(cfg *wakeConfig, deliveryErr error) (string, string) {
	detail := ""
	if deliveryErr != nil {
		detail = deliveryErr.Error()
	} else {
		detail = cfg.lastInjectorDetail
	}
	switch cfg.lastInjectorOutcome {
	case wakeInjectorOutcomeAccepted:
		return notificationattempt.StateAccepted, detail
	case wakeInjectorOutcomeDeferred:
		return notificationattempt.StateDeferred, detail
	case wakeInjectorOutcomeLegacy:
		if detail == "" {
			detail = "injector exited 0 without AMQ_INJECT_PROGRESS=accepted; provider acceptance is uncertain"
		}
		return notificationattempt.OutcomeWritten, detail
	case wakeInjectorOutcomeUncertain:
		if detail == "" {
			detail = "provider acceptance is uncertain; replay is prohibited"
		}
		return notificationattempt.StateFailed, detail
	case wakeInjectorOutcomeFailed:
		return notificationattempt.StateFailed, detail
	default:
		return "", detail
	}
}

// notificationAttemptMode returns a human-readable label for the injection
// mode used, recorded in the ledger for trace.
func notificationAttemptMode(cfg *wakeConfig) string {
	if cfg.injectMode == wakeInjectModeNone {
		return "stderr"
	}
	if cfg.injectVia != "" {
		return "external"
	}
	return effectiveInjectMode(cfg)
}

func deliverNewMessageNotification(
	cfg *wakeConfig,
	notice wakeNotification,
	deferForInput bool,
	pending wakePendingMessages,
) error {
	if len(pending.eligible) > 0 && cfg.root != "" {
		if err := checkWakeRecovery(cfg.root); err != nil {
			return err
		}
	}
	cfg.lastPiBridgeBypassDetail = ""
	currentPending := pending.eligible
	// Doorbell results are evidence that arrives later and is recorded on
	// ordinary ticks; the delivery path collects too, before any early
	// return, so a delivery tick never skips a result that already landed.
	cfg.reconcilePiBridgeHold(pending.physical)
	claimed := cfg.collectPiBridgeResults()
	if cfg.settings.attended {
		cfg.endPiBridgeHold("cause changed (seat became attended)")
	}
	if cfg.inputRecoveryRequired {
		if !dischargeWakeInputRecoveryAfterProgress(cfg, pending.physical) {
			return deliverWakeInputRecoveryAttention(cfg, currentPending)
		}
		if len(currentPending) == 0 {
			return nil
		}
	}
	if cfg.injectMode == wakeInjectModeNone {
		if cfg.inputDelivery.blocksDemotion() {
			return &wakeInputDemotionBlockedError{
				err: errors.New("input mode became none before retained terminal input completed"),
			}
		}
		clearWakeInputState(cfg)
	}
	now := cfg.wakeDoorbellNow()
	previousCohort := cfg.doorbell.cohort
	plan := promoteParkedTerminalOffer(cfg, cfg.doorbell.planHeld(now, currentPending, cfg.holds))
	if plan.progress && cfg.startupReleaseAttempted && wakeCohortDrained(previousCohort, pending.physical) {
		cfg.startupInputProven = true
	}
	persistWakeDoorbellStatusBestEffort(cfg)
	// The attended check comes before the dialog hold and the native
	// branch: a held-notice ladder and a native doorbell frame both reach
	// the person the attended notice does not, so an attended seat routes
	// every attempt to the same notice. The cohort state gates it: an
	// announced cohort is not an attempt.
	if plan.attempt && !plan.nonStackingOnly && cfg.settings.attended {
		return cfg.deliverAttended(notice.output, currentPending)
	}
	if !plan.attempt {
		if claimed {
			cfg.askPiUrgentSteerAtClaim(now)
		}
		return nil
	}
	if plan.progress && cfg.inputDelivery.pending() && wakeCohortProgressed(previousCohort, pending.physical) {
		if err := reconcileWakeInputAfterProgress(cfg, wakeCohortStillEligible(previousCohort, currentPending)); err != nil {
			return err
		}
		if cfg.inputDelivery.pending() {
			return nil
		}
	}
	if cfg.injectMode == wakeInjectModeClaudeNative && !plan.nonStackingOnly {
		if cfg.native == nil {
			return errors.New("native wake transport is unavailable; terminal fallback is prohibited")
		}
		if shouldDeferBeforeInject(cfg, deferForInput) && !waitForWakeInputQuiet(cfg) {
			cfg.doorbell.recordDialogHold(now, wakeDialogRecheck)
			return nil
		}
		outstanding, err := cfg.native.Notify(currentPending, cfg.nativeScanAt, cfg.checkPeerDispatch)
		if isWakeDispatchRefusal(err) {
			return err
		}
		if outstanding {
			cfg.doorbell.parkCurrentCohort(now)
		} else {
			cfg.doorbell.recordDialogHold(now, wakeDialogRecheck)
		}
		persistWakeDoorbellStatusBestEffort(cfg)
		return err
	}
	if cfg.injectMode != wakeInjectModeNone {
		// Hold before the attempt starts, so a hold is neither a
		// ledger record nor an input attempt.
		state, readErr := cfg.dialogState()
		if state != wakeDialogClosed {
			if plan.nonStackingOnly || plan.promotedParkedOffer {
				cfg.doorbell.recordDialogHold(now, wakeDialogRecheck)
				persistWakeDoorbellStatusBestEffort(cfg)
				return nil
			}
			return holdWakeForDialog(cfg, state, readErr, notice.output, currentPending)
		}
		if cfg.heldHookSession != "" && !plan.nonStackingOnly {
			return cfg.finishHeldHook()
		}
		if cfg.dialogHold != wakeDialogClosed {
			cfg.doorbell.endHeldNotice()
		}
		cfg.dialogHold, cfg.dialogHoldBusy, cfg.dialogHoldGeneration = wakeDialogClosed, false, ""
	}
	reminder := (plan.submitOnly || plan.promotedParkedOffer) && shouldDeferBeforeInject(cfg, deferForInput)
	if wait, held := cfg.preAttemptHold(now, reminder, cfg.cohortIDs); held {
		cfg.doorbell.recordDialogHold(now, wait)
		persistWakeDoorbellStatusBestEffort(cfg)
		return nil
	}
	// The pi bridge doorbell runs after the attended, native, dialog-hold and
	// pre-attempt gates: it is one more delivery face for the same attempt
	// decision, and it types nothing. A live bridge is never typed into (R1);
	// an uncertain bridge while the pi process is alive holds via the shared
	// hold inspection (R2); only a pi seat with no bridge loaded or whose pi
	// process has exited reaches the terminal path, always with a named reason
	// in both the wake log and attempt ledger (R3, R4). Non-pi seats return
	// wakePiBridgeNotApplicable and keep existing behavior untouched (R5).
	// An unpromoted parked offer skips the attended, native, held-hook and
	// terminal delivery paths. Only the one-queued-ask bridge can take it.
	bridge := cfg.runPiBridgeDoorbellAttempt(notice.output)
	if bridge.holdCause == "doorbell_turns_failed" && bridge.outcome == wakePiBridgeBusyHold {
		// The cohort's failure budget spent: log once like a hold transition,
		// hold the notice ladder, and never re-ask until the mail drains.
		cfg.notePiBridgeHold(bridge, pending)
		cfg.endPiBridgeHoldNotice()
		cfg.doorbell.recordDialogHold(cfg.wakeDoorbellNow(), wakeDialogRecheck)
		persistWakeDoorbellStatusBestEffort(cfg)
		return nil
	}
	cfg.notePiBridgeHold(bridge, pending)
	cfg.maybePublishPiUrgentSteer(bridge, now)
	cfg.notePiBridgeUrgentSteerResult(cfg.piBridgeInspectLiveness(now))
	switch bridge.outcome {
	case wakePiBridgeError:
		return bridge.err
	case wakePiBridgePresented:
		cfg.endPiBridgeHoldNotice()
		cfg.recordPiBridgePresented(cfg.wakeDoorbellNow(), currentPending, bridge.attemptID)
		return nil
	case wakePiBridgeAskOpen:
		cfg.doorbell.recordDialogHold(cfg.wakeDoorbellNow(), wakeDialogRecheck)
		persistWakeDoorbellStatusBestEffort(cfg)
		return nil
	case wakePiBridgeBusyHold:
		cfg.endPiBridgeHoldNotice()
		cfg.doorbell.recordDialogHold(cfg.wakeDoorbellNow(), wakeDialogRecheck)
		persistWakeDoorbellStatusBestEffort(cfg)
		return nil
	case wakePiBridgeUncertainHold:
		return cfg.holdPiBridgeUncertain(notice.output, currentPending, cfg.wakeDoorbellNow(), bridge.holdText)
	case wakePiBridgeTerminalAllowed:
		cfg.endPiBridgeHoldNotice()
	case wakePiBridgeNotApplicable:
		cfg.endPiBridgeHold("cause changed (Pi bridge delivery no longer applies)")
	}
	if plan.nonStackingOnly {
		// A typed or non-applicable delivery pays one cheap recheck at the
		// existing attention bound. It never consumes the typed budget.
		cfg.doorbell.nextParkedOffer = cfg.wakeDoorbellNow().Add(wakeDoorbellAttentionRetryMax)
		persistWakeDoorbellStatusBestEffort(cfg)
		return nil
	}
	forceFullLine := bridge.fullLine || cfg.doorbell.reRingPending()
	guardedReminder := reminder && cfg.guardedInputEnabled() && !cfg.inputGuard.lastOwnRead.IsZero()
	// A harness released from its trust dialog by its trust record alone
	// may not accept input yet, so a write then does not confirm the
	// doorbell: the retry ladder types the full doorbell again, not a bare
	// Enter, until a drain that follows such an attempt proves the harness
	// accepts input. A drain before the release, such as one from another
	// terminal, or an inbox file replaced in place proves nothing.
	startupUnconfirmed := cfg.injectMode != wakeInjectModeNone && !cfg.startupInputProven &&
		cfg.startupTrustRelease != nil && cfg.startupTrustRelease()
	if err := cfg.checkPeerDispatch(); err != nil {
		return err
	}
	if cfg.onNotificationAttemptStart != nil {
		cfg.onNotificationAttemptStart()
	}
	ownerBound := usesCoopDoorbell(cfg)
	if cfg.injectMode != wakeInjectModeNone {
		retainedInputPending := cfg.inputDelivery.pending()
		if ownerBound {
			notice.input = wakePayload{
				text:       plan.prompt,
				provenance: wakePayloadSystemFixed,
			}
		}
		notice.submitOnly = plan.submitOnly && !forceFullLine
		deliveryErr := deliverWakeNotification(cfg, notice, deferForInput)
		if errors.Is(deliveryErr, errWakePiBridgeWriteHeld) {
			cfg.doorbell.recordDialogHold(cfg.wakeDoorbellNow(), wakeDialogRecheck)
			persistWakeDoorbellStatusBestEffort(cfg)
			return deliveryErr
		}
		if bridge.outcome == wakePiBridgeTerminalAllowed {
			if wakeInputAttemptConfirmed(cfg, deliveryErr) {
				cfg.endPiBridgeHold("delivered through the terminal")
				// The one doorbell_turns_failed line is spent only once the
				// terminal accepted it: a write hold or a deferral leaves
				// the signal armed for a later pass.
				if bridge.branch == "doorbell_turns_failed" {
					cfg.piBridgeFailed = true
				}
			} else {
				cfg.endPiBridgeHold("cause changed (terminal path available)")
			}
		}
		if isWakeInputDemotionBlocked(deliveryErr) {
			return enterWakeInputRecovery(cfg, currentPending, deliveryErr)
		}
		if cfg.injectMode == wakeInjectModeNone {
			clearWakeInputState(cfg)
			if shouldRecordWakeAttempt(deliveryErr) {
				recordWakeAttempt(
					cfg,
					cfg.wakeDoorbellNow(),
					currentPending,
					deliveryErr,
				)
			}
			return deliveryErr
		}
		if shouldRecordWakeAttempt(deliveryErr) {
			// Only input that reached the terminal can make a later drain
			// a readiness proof; a deferral or attention fallback types
			// nothing.
			if startupUnconfirmed && wakeInputAttemptConfirmed(cfg, deliveryErr) {
				cfg.startupReleaseAttempted = true
			}
			if !plan.submitOnly && !startupUnconfirmed &&
				(!plan.contentChange || !retainedInputPending) &&
				wakeInputAttemptConfirmed(cfg, deliveryErr) {
				cfg.doorbell.confirmPresentation()
			}
			recordWakeAttempt(
				cfg,
				cfg.wakeDoorbellNow(),
				currentPending,
				deliveryErr,
			)
			if (guardedReminder || cfg.lastPiBridgeBypassDetail != "") && wakeInputAttemptConfirmed(cfg, deliveryErr) {
				// A guarded reminder is a second full doorbell, and a busy
				// agent takes it as one more message. One recovers a first
				// doorbell the editor did not take; more would only repeat it.
				if cfg.lastPiBridgeBypassDetail != "" && !cfg.doorbell.reRingUsed {
					// A bridgeless Pi terminal write may precede the editor. Allow
					// one delayed full re-ring while the message stays undrained,
					// then park the cohort instead of repeating without a bound.
					delay := cfg.settings.reRingAfter
					cfg.doorbell.scheduleUndrainedReRing(cfg.wakeDoorbellNow(), delay)
					if delay > 0 {
						_ = writeWakeDiagnostic(cfg, "amq wake: undrained terminal doorbell re-rings once at %s\n", cfg.doorbell.nextAttempt.UTC().Format(time.RFC3339))
					}
				} else {
					cfg.doorbell.parkCurrentCohort(cfg.wakeDoorbellNow())
				}
				persistWakeDoorbellStatusBestEffort(cfg)
			}
		}
		return deliveryErr
	}

	deliveryErr := deliverWakeNotification(cfg, notice, deferForInput)
	if isWakeInputDemotionBlocked(deliveryErr) {
		return enterWakeInputRecovery(cfg, currentPending, deliveryErr)
	}
	if shouldRecordWakeAttempt(deliveryErr) {
		recordWakeAttempt(
			cfg,
			cfg.wakeDoorbellNow(),
			currentPending,
			deliveryErr,
		)
	}
	return deliveryErr
}

func wakeInputAttemptConfirmed(cfg *wakeConfig, deliveryErr error) bool {
	return deliveryErr == nil &&
		cfg.injectMode != wakeInjectModeNone &&
		!cfg.inputDelivery.pending() &&
		!cfg.lastAttemptAttention &&
		!cfg.lastAttemptTransientAttention
}

func recordWakeAttempt(
	cfg *wakeConfig,
	now time.Time,
	currentPending map[string]os.FileInfo,
	deliveryErr error,
) {
	if len(cfg.doorbell.cohort) == 0 {
		cfg.doorbell.arm(currentPending)
	}
	if cfg.retryUntil == wakeRetryUntilInjected &&
		!cfg.inputDelivery.guardInput &&
		deliveryErr == nil &&
		!cfg.lastAttemptAttention &&
		!cfg.lastAttemptTransientAttention &&
		(cfg.injectVia == "" ||
			cfg.lastInjectorOutcome == wakeInjectorOutcomeAccepted ||
			cfg.lastInjectorOutcome == wakeInjectorOutcomeLegacy) {
		cfg.doorbell.recordInjected(currentPending)
		return
	}
	if isWakeInjectorDeferred(deliveryErr) {
		// Provider-side busy/transition is a silent transport deferral. Keep
		// the existing cohort and its normal input retry ladder; do not spend
		// the reminder budget or emit attention output. Reconcile an
		// announced/parked cohort first: the interrupt path records before
		// plan() runs, and unseen additions must re-arm the ladder.
		cfg.doorbell.reconcileDeferredCohort(currentPending, cfg.holds)
		cfg.doorbell.recordDeferredInputAttempt(now)
		persistWakeDoorbellStatusBestEffort(cfg)
		return
	}
	var attentionErr *wakeAttentionDeliveryError
	if cfg.lastAttemptTransientAttention {
		// Input deferral emitted attention but made no synthetic-input attempt,
		// so it advances cadence without consuming the finite injection budget.
		cfg.doorbell.recordDeferredInputAttempt(now)
		cfg.retryWhenInputStale(now)
	} else if cfg.lastAttemptAttention || errors.As(deliveryErr, &attentionErr) {
		cfg.doorbell.recordAttentionAttempt(now)
	} else {
		cfg.doorbell.recordAttempt(now)
	}
	persistWakeDoorbellStatusBestEffort(cfg)
}

func shouldRecordWakeAttempt(err error) bool {
	if err == nil {
		return true
	}
	return !isWakeDispatchRefusal(err) && !isWakeTerminalAuthorityLoss(err) &&
		!isWakeTerminalPartialProgress(err) &&
		!isWakeInputDemotionBlocked(err) &&
		!isWakeTerminalProgressUncertain(err)
}

func deliverWakeInputRecoveryAttention(
	cfg *wakeConfig,
	currentPending map[string]os.FileInfo,
) error {
	now := cfg.wakeDoorbellNow()
	if !cfg.doorbell.planRecoveryAttention(now, currentPending) {
		return nil
	}
	cfg.doorbell.recordRecoveryRequired(now, currentPending)
	persistWakeDoorbellStatusBestEffort(cfg)
	if err := emitWakeAttention(cfg, wakePayload{
		text:       wakeInputRecoveryNotice,
		provenance: wakePayloadSystemFixed,
	}); err != nil {
		return err
	}
	cfg.doorbell.recordRecoveryAttentionDelivered()
	if len(currentPending) == 0 {
		cfg.doorbell.noteRecoveryInboxEmpty()
	}
	return nil
}

func enterWakeInputRecovery(
	cfg *wakeConfig,
	currentPending map[string]os.FileInfo,
	cause error,
) error {
	markWakeInputRecoveryRequired(cfg, cause)
	if err := deliverWakeInputRecoveryAttention(cfg, currentPending); err != nil {
		return errors.Join(cause, err)
	}
	return nil
}

func markWakeInputRecoveryRequired(cfg *wakeConfig, cause error) {
	cfg.inputRecoveryRequired = true
	mode := effectiveInjectMode(cfg)
	reason := wakeInputRecoveryNotice
	if cause != nil {
		reason += ": " + cause.Error()
	}
	if err := persistWakeNotifierStatus(
		cfg,
		wakeInputRecoveryRequiredStatus,
		mode,
		reason,
	); err != nil {
		_ = writeWakeDiagnostic(cfg, "amq wake: record input recovery-required status: %v\n", err)
	}
}

func dischargeWakeInputRecoveryAfterProgress(
	cfg *wakeConfig,
	currentPending map[string]os.FileInfo,
) bool {
	if cfg == nil || !cfg.inputRecoveryRequired || cfg.ownSubmitPending {
		return false
	}
	progressed := len(currentPending) == 0
	if !progressed && cfg.doorbell.phase == wakeDoorbellRecoveryRequired {
		progressed = wakeCohortProgressed(cfg.doorbell.cohort, currentPending)
	}
	if !progressed {
		return false
	}

	// Durable consumer progress proves that the composer state changed after
	// the uncertain write. Never resume the old suffix: discard that debt and
	// let any remaining cohort start with one fresh, complete doorbell. This
	// accepts bounded composer noise over a permanently undriven session, while
	// preserving the no-stacking rule for the old partial payload.
	cfg.inputRecoveryRequired = false
	clearWakeInputState(cfg)
	cfg.doorbell.reset()
	persistWakeDoorbellStatusBestEffort(cfg)
	if err := persistWakeNotifierStatus(cfg, "", effectiveInjectMode(cfg), ""); err != nil {
		_ = writeWakeDiagnostic(cfg, "amq wake: clear input recovery-required status: %v\n", err)
	}
	return true
}

func persistWakeNotifierStatus(cfg *wakeConfig, status, mode, reason string) error {
	if cfg == nil || cfg.recordNotifierStatus == nil {
		return nil
	}
	desired := &wakeNotifierStatus{status: status, mode: mode, reason: reason}
	if err := cfg.recordNotifierStatus(status, mode, reason); err != nil {
		cfg.pendingNotifierStatus = desired
		return err
	}
	cfg.pendingNotifierStatus = nil
	cfg.lastPersistedNotifierStatus = status
	return nil
}

func retryPendingWakeNotifierStatus(cfg *wakeConfig) error {
	if cfg == nil || cfg.pendingNotifierStatus == nil {
		return nil
	}
	pending := cfg.pendingNotifierStatus
	return persistWakeNotifierStatus(cfg, pending.status, pending.mode, pending.reason)
}

// clearDegradedWakeNotifierStatus clears a fallback-only "degraded" status
// after successful injection resumes (t64). Checks both the last persisted
// status and any pending (failed-write) degraded status, so a failed degraded
// persistence is not written after recovery.
func clearDegradedWakeNotifierStatus(cfg *wakeConfig) {
	if cfg == nil {
		return
	}
	if cfg.lastPersistedNotifierStatus == "degraded" ||
		(cfg.pendingNotifierStatus != nil && cfg.pendingNotifierStatus.status == "degraded") {
		if err := persistWakeNotifierStatus(cfg, "", effectiveInjectMode(cfg), ""); err != nil {
			_ = writeWakeDiagnostic(cfg, "amq wake: clear degraded status after successful inject: %v\n", err)
		}
	}
}

func persistWakeDoorbellStatusBestEffort(cfg *wakeConfig) {
	if err := persistWakeDoorbellStatus(cfg); err != nil {
		_ = writeWakeDiagnostic(cfg, "amq wake: persist doorbell parked status: %v; retrying\n", err)
	}
}

func persistWakeDoorbellStatus(cfg *wakeConfig) error {
	if cfg == nil || cfg.recordDoorbellStatus == nil {
		return nil
	}
	attempts, parked := cfg.doorbell.parkedReminderAttempts()
	desired := wakeDoorbellStatus{parked: parked, attempts: attempts}
	if !parked {
		desired.attempts = 0
	}
	if cfg.doorbell.phase == wakeDoorbellRetrying && cfg.inputGuard != nil && !cfg.inputGuard.staleAt.IsZero() {
		desired.inputHold = cfg.inputGuard.staleKind
		if desired.inputHold == "" {
			desired.inputHold = "read"
		}
		desired.inputHoldUntil = cfg.inputGuard.staleAt.UTC().Format(time.RFC3339Nano)
	}
	if cfg.pendingDoorbellStatus == nil && desired == cfg.reportedDoorbellStatus {
		return nil
	}
	if err := cfg.recordDoorbellStatus(desired.parked, desired.attempts, desired.inputHold, desired.inputHoldUntil); err != nil {
		cfg.pendingDoorbellStatus = &desired
		return err
	}
	cfg.reportedDoorbellStatus = desired
	cfg.pendingDoorbellStatus = nil
	return nil
}

func retryPendingWakeDoorbellStatus(cfg *wakeConfig) error {
	if cfg == nil || cfg.pendingDoorbellStatus == nil || cfg.recordDoorbellStatus == nil {
		return nil
	}
	pending := *cfg.pendingDoorbellStatus
	if err := cfg.recordDoorbellStatus(pending.parked, pending.attempts, pending.inputHold, pending.inputHoldUntil); err != nil {
		return err
	}
	cfg.reportedDoorbellStatus = pending
	cfg.pendingDoorbellStatus = nil
	return nil
}

func (cfg *wakeConfig) stopReason() string {
	if cfg.controlStopReason == nil {
		return "stop requested"
	}
	return cfg.controlStopReason()
}

func (cfg *wakeConfig) wakeDoorbellNow() time.Time {
	if cfg.doorbellNow != nil {
		return cfg.doorbellNow()
	}
	return time.Now()
}

func snapshotWakeFileIdentities(current map[string]os.FileInfo) map[string]*wakeFileIdentity {
	snapshot := make(map[string]*wakeFileIdentity, len(current))
	for name, info := range current {
		if info == nil {
			snapshot[name] = nil
			continue
		}
		if identity, ok := captureWakeFileIdentity(info); ok {
			snapshot[name] = &identity
			continue
		}
		snapshot[name] = nil
	}
	return snapshot
}

func sameKnownWakeCohort(
	previous map[string]*wakeFileIdentity,
	current map[string]os.FileInfo,
) bool {
	if len(previous) == 0 || len(previous) != len(current) {
		return false
	}
	for name, previousIdentity := range previous {
		info, exists := current[name]
		if !exists || previousIdentity == nil || info == nil {
			return false
		}
		currentIdentity, known := captureWakeFileIdentity(info)
		if !known || currentIdentity != *previousIdentity {
			return false
		}
	}
	return true
}

func buildNotificationText(session string, messages []wakeMsgInfo, previewLen int) string {
	count := len(messages)
	prefix := notificationPrefix("AMQ", session)
	if count == 1 {
		msg := messages[0]
		subject := msg.subject
		if subject == "" {
			subject = "(no subject)"
		}
		return fmt.Sprintf(
			"%s: message from %s - %s. Drain with: amq drain --include-body — then act on it",
			prefix,
			msg.from,
			truncateSubject(subject, previewLen),
		)
	}

	senderCounts := make(map[string]int)
	for _, msg := range messages {
		senderCounts[msg.from]++
	}
	senders := make([]string, 0, len(senderCounts))
	for sender := range senderCounts {
		senders = append(senders, sender)
	}
	sort.Strings(senders)
	return fmt.Sprintf(
		"%s: %d messages - %s. Drain with: amq drain --include-body — then act on it",
		prefix,
		count,
		strings.Join(buildWakeSenderClauses(senders, senderCounts), ", "),
	)
}

func buildInterruptText(session string, messages []wakeMsgInfo, senderCounts map[string]int, previewLen int, custom string) string {
	if custom != "" {
		return sanitizeForTTY(custom)
	}

	count := len(messages)
	prefix := notificationPrefix("AMQ interrupt", session)

	if count == 1 {
		msg := messages[0]
		subject := msg.subject
		if subject == "" {
			subject = "(no subject)"
		}
		subject = truncateSubject(subject, previewLen)
		return fmt.Sprintf("%s: urgent message from %s - %s. Drain with: amq drain --include-body — then act on it",
			prefix, msg.from, subject)
	}

	senders := make([]string, 0, len(senderCounts))
	for s := range senderCounts {
		senders = append(senders, s)
	}
	sort.Strings(senders)
	parts := buildWakeSenderClauses(senders, senderCounts)
	return fmt.Sprintf("%s: %d urgent messages - %s. Drain with: amq drain --include-body — then act on it",
		prefix, count, strings.Join(parts, ", "))
}

func buildWakeSenderClauses(senders []string, senderCounts map[string]int) []string {
	limit := min(len(senders), maxWakeNotificationSenderClauses)
	parts := make([]string, 0, limit+1)
	for _, sender := range senders[:limit] {
		parts = append(parts, fmt.Sprintf("%d from %s", senderCounts[sender], sender))
	}
	if omitted := len(senders) - limit; omitted > 0 {
		label := "senders"
		if omitted == 1 {
			label = "sender"
		}
		parts = append(parts, fmt.Sprintf("%d other %s", omitted, label))
	}
	return parts
}

// notificationPrefix builds "AMQ [session]" or just "AMQ" when session is empty.
func notificationPrefix(base, session string) string {
	if session == "" {
		return base
	}
	return fmt.Sprintf("%s [%s]", base, session)
}

func truncateSubject(subject string, previewLen int) string {
	if previewLen <= 0 {
		return ""
	}
	runes := []rune(subject)
	if len(runes) <= previewLen {
		return subject
	}
	if previewLen <= 3 {
		return string(runes[:previewLen])
	}
	return string(runes[:previewLen-3]) + "..."
}

func isInterruptMessage(info wakeMsgInfo, cfg *wakeConfig) bool {
	if !cfg.settings.interrupt {
		return false
	}
	if cfg.settings.interruptPriority != "" && info.priority != cfg.settings.interruptPriority {
		return false
	}
	if cfg.settings.interruptLabel == "" {
		return false
	}
	for _, label := range info.labels {
		if strings.TrimSpace(label) == cfg.settings.interruptLabel {
			return true
		}
	}
	return false
}

func shouldInterruptNow(cfg *wakeConfig, now time.Time) bool {
	if cfg.settings.interruptCooldown <= 0 {
		return true
	}
	return now.Sub(cfg.lastInterrupt) >= cfg.settings.interruptCooldown
}

// promoteParkedTerminalOffer gives one unchanged parked cohort a single full
// raw/paste reminder at its first parked offer. Ordinary attempt accounting
// spends promotedOffer, so a gate that holds delivery does not consume it.
// Attended, external-injector, native and Pi paths keep their own retry
// behavior. A live Pi bridge derives its non-stacking offer from parked phase.
func promoteParkedTerminalOffer(cfg *wakeConfig, plan wakeDoorbellPlan) wakeDoorbellPlan {
	mode := effectiveInjectMode(cfg)
	// The one doorbell_turns_failed terminal line is the operator signal a
	// parked cohort still owes: promote the parked plan so the line is typed
	// even though a live Pi bridge derives its own non-stacking offer. The
	// line promotes without the promotedOffer or lifetime-attempt caps, but
	// only once per cohort and only while it is unspent: after it fires,
	// every parked offer stays quiet.
	budgetLine := !cfg.piBridgeFailed && cfg.piBridgeFailures >= wakePiBridgeDoorbellFailureBudget
	if !plan.nonStackingOnly {
		return plan
	}
	if cfg.settings.attended || cfg.injectVia != "" ||
		mode != wakeInjectModeRaw && mode != wakeInjectModePaste {
		return plan
	}
	if budgetLine || !isPiNamedSeat(cfg) && !cfg.doorbell.promotedOffer &&
		cfg.doorbell.reminderAttempts < wakeDoorbellLifetimeAttemptCap {
		plan.nonStackingOnly = false
		if !budgetLine {
			plan.promotedParkedOffer = true
		}
		return plan
	}
	return plan
}

func effectiveInjectMode(cfg *wakeConfig) string {
	mode := cfg.injectMode
	if mode == "" || mode == wakeInjectModeAuto {
		// Auto-detect: use raw mode for Claude Code and Codex to avoid bracketed-paste
		// Enter swallowing in some CLIs. Paste mode remains available via flag.
		// Claude Code's Ink framework has buggy bracketed paste handling where CR gets
		// coalesced with the paste-end sequence and swallowed by the input parser.
		if wakeUsesAlternateScreenTUI(cfg) {
			mode = wakeInjectModeRaw
		} else {
			mode = wakeInjectModePaste
		}
	}
	return mode
}

// wakeUsesAlternateScreenTUI reports whether the wake types into a harness
// that owns the screen (Claude Code, Codex), whose Ink composer also drops a
// pasted Enter.
func wakeUsesAlternateScreenTUI(cfg *wakeConfig) bool {
	if cfg.harness != "" {
		return harness.Lookup(cfg.harness).AlternateScreen
	}
	return wakeHandleNames(cfg, launch.ClaudeProvider) || wakeHandleNames(cfg, launch.CodexProvider)
}

// wakeHandleNames is the bare amq wake heuristic, used only without
// --harness: a handle that contains the harness name.
func wakeHandleNames(cfg *wakeConfig, name string) bool {
	return strings.Contains(strings.ToLower(cfg.me), name)
}

func normalizeWakeInjectMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		mode = wakeInjectModeAuto
	}
	switch mode {
	case wakeInjectModeAuto, wakeInjectModeRaw, wakeInjectModePaste, wakeInjectModeNone, wakeInjectModeClaudeNative:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid injection mode %q (supported: auto, raw, paste, none, claude-native)", raw)
	}
}

func deliverWakeNotification(cfg *wakeConfig, notice wakeNotification, deferForInput bool) error {
	if cfg.injectMode == wakeInjectModeClaudeNative {
		return errors.New("native wake cannot use terminal delivery")
	}
	cfg.beginInputAttempt()
	cfg.lastAttemptAttention = false
	cfg.lastAttemptTransientAttention = false
	cfg.lastInjectorOutcome = wakeInjectorOutcomeNone
	cfg.lastInjectorDetail = ""
	ownerBound := usesCoopDoorbell(cfg)
	if ownerBound {
		if notice.submitOnly && notice.input.provenance == wakePayloadSystemFixed {
			// A submit-only reminder is system-created from cohort state. It has
			// no payload text to validate or replace.
		} else if validCoopWakeDoorbell(notice.input.text) {
			// The fixed doorbell is system-created before delivery.
		} else if notice.input.provenance == wakePayloadOwnerCommand && wakecmd.Check(notice.input.text) == nil {
			// The owner's queued command is typed as it is: it passed the
			// command rule, so it is one printable line.
		} else {
			notice.input = wakePayload{
				text:       coopWakeDoorbell,
				provenance: wakePayloadSystemFixed,
			}
		}
	}
	if cfg.injectMode == wakeInjectModeNone {
		return deliverWakeAttentionOnly(cfg, notice.output)
	}

	guardInput := shouldDeferBeforeInject(cfg, deferForInput)
	pending := &cfg.inputDelivery
	// Resume the exact drain or owed Enter. Rebuilding a stale reminder at
	// this point would replay already accepted text.
	resumeGuarded := guardInput && pending.guardInput && pending.pending() && pending.phase != wakeInputPayloadPending
	if guardInput && !resumeGuarded {
		status := cfg.inputGuard.status(cfg.settings)
		decision := cfg.inputDecision(false, status)
		if notice.recordInputDecision != nil {
			notice.recordInputDecision(status, decision)
		}
		switch decision {
		case inputPlain:
			if !waitForWakeInputQuiet(cfg) {
				return deliverWakeTransientAttention(cfg, notice.output, nil)
			}
		case inputUnknown:
			return deliverWakeTransientAttention(cfg, notice.output, nil)
		case inputCleanOwn, inputStale:
			// With the guard on, every Enter follows the wake's own text in
			// the same delivery: a reminder is the full doorbell, never a bare
			// Enter. Keys read inside the settle interval of the last write
			// count as the wake's own, and a bare Enter would submit them.
			notice.submitOnly = false
		}
	}

	inputText := notice.input.text
	if notice.submitOnly {
		inputText = ""
	}
	plainText := inputText
	if notice.submitOnly {
		plainText = "\r"
	}
	// A bell before a command would make it text, not a command.
	bell := cfg.settings.bell && !ownerBound && notice.input.provenance != wakePayloadOwnerCommand
	if bell {
		plainText = "\a" + plainText
	}

	// External injection: delegate to user-specified command instead of TIOCSTI.
	// The command receives the notification text as its last argument. Exit zero
	// is accepted only when the child emits AMQ_INJECT_PROGRESS=accepted.
	// Provider busy/transition is AMQ_INJECT_PROGRESS=deferred; post-dispatch
	// ambiguity is AMQ_INJECT_PROGRESS=uncertain. Neither may replay the
	// payload.
	if cfg.injectVia != "" || cfg.injectViaHook != nil {
		return deliverWakeNotificationViaInjector(cfg, notice, plainText)
	}

	if cfg.inputGuard != nil {
		cfg.inputGuard.ownWrite.Store(true)
		defer cfg.inputGuard.ownWrite.Store(false)
	}
	mode := effectiveInjectMode(cfg)
	if cfg.debug {
		_ = writeWakeDiagnostic(cfg, "amq wake [debug]: mode=%s text_len=%d\n", mode, len(inputText))
	}
	var injectErr error
	inputAccepted := false
	switch mode {
	case wakeInjectModeRaw:
		// Raw mode: inject text and CR separately to avoid paste detection.
		// Ink treats multi-char input as paste, not keypresses. Sending text+CR
		// as one chunk makes Ink see pasted text, not an Enter keypress.
		injectedText := inputText
		if bell {
			injectedText = "\a" + injectedText
		}
		if resumeGuarded {
			inputAccepted, injectErr = resumeWakeInputDelivery(cfg)
		} else if notice.submitOnly {
			inputAccepted, injectErr = injectTerminalSubmitOnly(cfg, wakeInjectModeRaw, guardInput && cfg.guardedInputEnabled())
		} else {
			inputAccepted, injectErr = injectTerminalNotification(cfg, wakeInjectModeRaw, injectedText,
				notice.input.provenance == wakePayloadOwnerCommand, guardInput && cfg.guardedInputEnabled())
		}
		inputAccepted = inputAccepted || cfg.inputDelivery.confirmedInput()

	case wakeInjectModePaste:
		// Paste mode: bracketed paste with delayed CR
		// Works with crossterm/ratatui apps
		// Send paste content first, then CR after short delay to avoid coalescing
		pasteText := inputText
		if !ownerBound {
			pasteText = "\x1b[200~" + inputText + "\x1b[201~"
		}
		if bell {
			pasteText = "\a" + pasteText
		}
		if notice.submitOnly {
			inputAccepted, injectErr = injectTerminalSubmitOnly(cfg, wakeInjectModePaste, guardInput && cfg.guardedInputEnabled())
		} else {
			inputAccepted, injectErr = injectTerminalNotification(
				cfg,
				wakeInjectModePaste,
				pasteText,
				notice.input.provenance == wakePayloadOwnerCommand, guardInput && cfg.guardedInputEnabled(),
			)
		}
		inputAccepted = inputAccepted || cfg.inputDelivery.confirmedInput()

	default:
		// Unknown mode, fall back to raw
		if ownerBound {
			if notice.submitOnly {
				inputAccepted, injectErr = writeTerminalChunk(cfg, "\r", wakeTerminalWriteDoorbell)
			} else {
				wrote, err := writeTerminalChunk(cfg, inputText, wakeTerminalWriteDoorbell)
				inputAccepted = wrote
				if err != nil {
					injectErr = err
				} else if wrote {
					submitted, err := writeTerminalChunk(cfg, "\r", wakeTerminalWriteDoorbell)
					inputAccepted = inputAccepted || submitted
					injectErr = err
				}
			}
		} else {
			injectedText := inputText + "\r"
			if bell {
				injectedText = "\a" + injectedText
			}
			inputAccepted, injectErr = writeTerminalChunk(cfg, injectedText, wakeTerminalWriteDoorbell)
		}
	}

	if isWakeDispatchRefusal(injectErr) {
		return injectErr
	}
	if errors.Is(injectErr, errWakePiBridgeWriteHeld) {
		return injectErr
	}
	if errors.Is(injectErr, errWakeInputHeld) {
		return deliverWakeTransientAttention(cfg, notice.output, nil)
	}
	if injectErr != nil {
		if isWakeTerminalPartialProgress(injectErr) {
			return injectErr
		}
		var uncertain *wakeTerminalProgressUncertainError
		if errors.As(injectErr, &uncertain) {
			cfg.inputDelivery.acceptanceUncertain = true
			_ = writeWakeDiagnostic(cfg, "amq wake: warning: %v\n", uncertain)
			cfg.fallbackWarn = false
			return &wakeInputDemotionBlockedError{err: uncertain}
		}
		if isWakeInputDemotionBlocked(injectErr) {
			return injectErr
		}
		var unsupported *wakeInjectorUnsupportedError
		if errors.As(injectErr, &unsupported) {
			mode := effectiveInjectMode(cfg)
			reason := wakeInjectorUnsupportedReason(mode, injectErr)
			if err := persistWakeNotifierStatus(
				cfg,
				wakeInjectorUnsupportedStatus,
				mode,
				reason,
			); err != nil {
				_ = writeWakeDiagnostic(cfg, "amq wake: record unsupported injector status: %v\n", err)
			}
			if err := disableWakeInput(cfg, injectErr); err != nil {
				return err
			}
			_ = writeWakeDiagnostic(cfg, "amq wake: warning: %s\n", reason)
			cfg.fallbackWarn = false
			return deliverWakeAttentionOnly(cfg, notice.output)
		}
		var authorityErr *wakeTerminalAuthorityError
		if errors.As(injectErr, &authorityErr) {
			if !cfg.inputDelivery.confirmedInput() {
				return deliverWakeAttentionAfterInputRefusal(
					cfg,
					notice.output,
					injectErr,
				)
			}
			return injectErr
		}
		if cfg.fallbackWarn {
			_ = writeWakeDiagnostic(cfg, "amq wake: TIOCSTI injection failed: %v\n", injectErr)
			_ = writeWakeDiagnostic(cfg, "amq wake: falling back to stderr notification\n")
			cfg.fallbackWarn = false
		}
		// Fallback: use the output-only attention tier; never retry input.
		return deliverWakeAttentionOnly(cfg, notice.output)
	}
	if !inputAccepted {
		return deliverWakeAttentionOnly(cfg, notice.output)
	}

	// Clear fallback-only degradation after successful native injection.
	clearDegradedWakeNotifierStatus(cfg)
	return nil
}

// deliverWakeNotificationViaInjector hands plainText to the external
// --inject-via command and maps its acceptance marker to the delivery result,
// falling back to output-only attention on failure.
func deliverWakeNotificationViaInjector(cfg *wakeConfig, notice wakeNotification, plainText string) error {
	if cfg.skipExternalInjector {
		return deliverWakeAttentionOnly(cfg, notice.output)
	}
	if cfg.inputDelivery.acceptanceUncertain {
		cfg.lastInjectorOutcome = wakeInjectorOutcomeUncertain
		return &wakeInputDemotionBlockedError{
			err: errors.New("a prior terminal write has uncertain acceptance"),
		}
	}
	allowed, guardErr := authorizeTerminalWrite(cfg)
	if guardErr != nil {
		return deliverWakeAttentionAfterInputRefusal(
			cfg,
			notice.output,
			guardErr,
		)
	}
	if !allowed {
		return deliverWakeAttentionOnly(cfg, notice.output)
	}
	if err := injectVia(cfg, plainText); err != nil {
		if isWakeDispatchRefusal(err) {
			return err
		}
		cfg.lastInjectorDetail = err.Error()
		switch classifyWakeInjectorOutcome(err) {
		case wakeInjectorOutcomeDeferred:
			cfg.lastInjectorOutcome = wakeInjectorOutcomeDeferred
			return err
		case wakeInjectorOutcomeLegacy:
			cfg.lastInjectorOutcome = wakeInjectorOutcomeLegacy
			// Preserve the v1 external-injector contract: a marker-less
			// exit-zero command is a successful transport result. The
			// lifecycle ledger records it as written/uncertain, while the
			// wake loop keeps its existing retry-until policy.
			// Clear fallback-only degradation after successful injection
			// resumes.
			clearDegradedWakeNotifierStatus(cfg)
			return nil
		case wakeInjectorOutcomeUncertain:
			var uncertain *wakeTerminalProgressUncertainError
			if !errors.As(err, &uncertain) {
				uncertain = &wakeTerminalProgressUncertainError{err: err}
			}
			cfg.lastInjectorOutcome = wakeInjectorOutcomeUncertain
			cfg.inputDelivery.acceptanceUncertain = true
			_ = writeWakeDiagnostic(cfg, "amq wake: warning: %v\n", uncertain)
			cfg.fallbackWarn = false
			return &wakeInputDemotionBlockedError{err: uncertain}
		default:
			cfg.lastInjectorOutcome = wakeInjectorOutcomeFailed
		}
		if cfg.fallbackWarn {
			_ = writeWakeDiagnostic(cfg, "amq wake: --inject-via failed: %v\n", err)
			_ = writeWakeDiagnostic(cfg, "amq wake: falling back to stderr notification\n")
			cfg.fallbackWarn = false
		}
		return deliverWakeAttentionOnly(cfg, notice.output)
	}
	cfg.lastInjectorOutcome = wakeInjectorOutcomeAccepted
	// Clear fallback-only degradation after successful injection resumes.
	clearDegradedWakeNotifierStatus(cfg)
	return nil
}

func deliverWakeAttentionAfterInputRefusal(
	cfg *wakeConfig,
	payload wakePayload,
	cause error,
) error {
	if isWakeTerminalForegroundPGRPChanged(cause) {
		return deliverWakeTransientAttention(cfg, payload, cause)
	}
	if isWakeTerminalAuthorityLoss(cause) {
		// A replacement wake owns both terminal input and peer-rich attention.
		// Let an inconclusive authority check continue narrating, but never let
		// a conclusively stale driver speak alongside its replacement.
		return cause
	}
	if err := deliverWakeAttentionOnly(cfg, payload); err != nil {
		return errors.Join(cause, err)
	}
	return nil
}

func deliverWakeTransientAttention(
	cfg *wakeConfig,
	payload wakePayload,
	cause error,
) error {
	if err := authorizePeerWakeAttention(cfg, payload); err != nil {
		return err
	}
	// The attempt typed no input whether or not its attention output is
	// due; the throttle gates only the output.
	cfg.lastAttemptTransientAttention = true
	now := cfg.wakeDoorbellNow()
	if !cfg.doorbell.transientAttentionDue(now) {
		return cause
	}
	cfg.doorbell.recordTransientAttentionAttempt(now)
	if err := emitWakeAttention(cfg, payload); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func deliverWakeAttentionOnly(cfg *wakeConfig, payload wakePayload) error {
	if err := deliverWakeAttendedNotice(cfg, payload); err != nil {
		return err
	}
	// Persist degraded status so `amq doctor --ops` can distinguish a
	// fully-injecting wake from one that fell back to attention-only. Without
	// this, doctor reports healthy while the operator only gets a stderr BEL.
	// But don't overwrite a more specific failure status (e.g.
	// injector_unsupported) that was already recorded this cycle — the
	// specific status is more actionable than generic "degraded". Check both
	// the last persisted status and any pending (failed-write) status.
	specificStatus := cfg.lastPersistedNotifierStatus
	if cfg.pendingNotifierStatus != nil &&
		(cfg.pendingNotifierStatus.status == wakeInjectorUnsupportedStatus ||
			cfg.pendingNotifierStatus.status == wakeInputRecoveryRequiredStatus) {
		specificStatus = cfg.pendingNotifierStatus.status
	}
	if specificStatus != wakeInjectorUnsupportedStatus &&
		specificStatus != wakeInputRecoveryRequiredStatus {
		if err := persistWakeNotifierStatus(cfg, "degraded", effectiveInjectMode(cfg), "attention-only fallback"); err != nil {
			_ = writeWakeDiagnostic(cfg, "amq wake: record attention-only degraded status: %v\n", err)
		}
	}
	return nil
}

// deliverAttended is the attended seat's whole delivery: the notice is the
// message, on every transport. It records no degraded notifier status, so
// doctor and wake check do not flag the seat; an earlier degraded status
// from a real fallback is left alone. The cohort is recorded as announced
// (not parked): an addition re-arms it for exactly one more notice with no
// lifetime cap, because the cap bounds synthetic input and an attended
// seat types none.
func (cfg *wakeConfig) deliverAttended(payload wakePayload, currentPending map[string]os.FileInfo) error {
	if err := deliverWakeAttendedNotice(cfg, payload); err != nil {
		return err
	}
	if len(currentPending) > 0 {
		cfg.doorbell.recordInjected(currentPending)
	}
	return nil
}

// deliverWakeAttendedNotice is the designed channel of an attended seat: the
// notice is the delivery, not a fallback. It records no degraded notifier
// status, so doctor and wake check do not flag the seat; an earlier
// degraded status from a real fallback is left alone.
func deliverWakeAttendedNotice(cfg *wakeConfig, payload wakePayload) error {
	if err := authorizePeerWakeAttention(cfg, payload); err != nil {
		return err
	}
	if err := emitWakeAttention(cfg, payload); err != nil {
		return err
	}
	cfg.lastAttemptAttention = true
	return nil
}

func authorizePeerWakeAttention(cfg *wakeConfig, payload wakePayload) error {
	if cfg == nil ||
		payload.provenance == wakePayloadSystemFixed ||
		cfg.root == "" ||
		cfg.me == "" ||
		strings.TrimSpace(cfg.terminalGeneration) == "" {
		return nil
	}
	// Fence notifications fired by mailbox-cohort state, including
	// operator-authored interrupt text. System-fixed notices describe this
	// process's own state and remain available for diagnostics.
	// The platform layer owns the single generation classifier. Its typed
	// error is reserved for a missing or readable-different retained
	// generation; false with no error parks input but keeps attention alive.
	_, _, err := classifyWakeGenerationPlatformState(cfg)
	return err
}

func usesCoopDoorbell(cfg *wakeConfig) bool {
	if cfg.wakeOwner != nil {
		return true
	}
	if cfg.controlStop == nil {
		return false
	}
	// Direct guarded-write tests and injected terminal authorities do not need
	// to synthesize a complete process owner merely to exercise the doorbell.
	// A normal ownerless repair has a rooted control channel but no retained
	// terminal writer and must keep its legacy notification payload.
	return cfg.root == "" ||
		cfg.beforeTerminalWrite != nil ||
		cfg.terminalWrite != nil
}

type wakeTerminalAuthorityError struct {
	err error
}

func (err *wakeTerminalAuthorityError) Error() string {
	return err.err.Error()
}

func (err *wakeTerminalAuthorityError) Unwrap() error {
	return err.err
}

func authorizeTerminalWrite(cfg *wakeConfig) (bool, error) {
	if cfg.controlStop != nil {
		select {
		case <-cfg.controlStop:
			return false, nil
		default:
		}
	}
	if cfg.controlStop != nil &&
		cfg.beforeTerminalWrite == nil &&
		cfg.terminalWrite == nil &&
		cfg.root != "" &&
		cfg.me != "" {
		allowed, err := authorizeTerminalWritePlatformState(cfg)
		if err != nil {
			return false, &wakeTerminalAuthorityError{err: err}
		}
		if !allowed {
			return false, nil
		}
	}
	if cfg.beforeTerminalWrite != nil {
		if err := cfg.beforeTerminalWrite(); err != nil {
			if isWakeTerminalControlStopped(err) {
				return false, nil
			}
			return false, &wakeTerminalAuthorityError{err: err}
		}
	}
	// A dialog that opened after the doorbell was planned parks the next
	// byte, even mid-doorbell. It is read last, right before the write, so
	// a dialog that opens during the checks above still parks it.
	if state, _ := cfg.dialogState(); state != wakeDialogClosed {
		return false, nil
	}
	if cfg.activeSeatExit != nil {
		reason, err := validateWakeSeatExit(cfg, cfg.activeSeatExit.request)
		if reason != "" {
			cfg.activeSeatExit.reason = reason
			return false, &wakeTerminalAuthorityError{err: err}
		}
		reason, err = preflightClaudeExit(cfg.activeSeatExit.request)
		if reason != "" {
			cfg.activeSeatExit.reason = reason
			return false, &wakeTerminalAuthorityError{err: err}
		}
	}
	return true, nil
}

func writeTerminalChunk(cfg *wakeConfig, chunk string, kind wakeTerminalWriteKind) (bool, error) {
	allowed, err := authorizeTerminalWrite(cfg)
	if err != nil || !allowed {
		return false, err
	}
	var bridgeBypass string
	defer func() {
		if bridgeBypass != "" && cfg.lastPiBridgeBypassDetail == "" {
			cfg.lastPiBridgeBypassDetail = bridgeBypass
			_ = writeWakeDiagnostic(cfg, "amq wake: pi bridge not used (%s); using terminal doorbell\n", bridgeBypass)
		}
	}()
	beforeInput := func() error {
		if err := cfg.checkPeerDispatch(); err != nil {
			return err
		}
		var err error
		if bridgeBypass, err = cfg.checkPiBridgeTerminalWrite(kind); err != nil {
			return err
		}
		if cfg.inputGuard != nil {
			cfg.inputGuard.lastOwnRead = time.Time{}
			if kind == wakeTerminalWriteDoorbell {
				cfg.inputGuard.ownBytes.Add(int64(len(chunk)))
				cfg.inputGuard.ownBytesUntil.Store(time.Now().Add(wakeOwnArrivalWindow).UnixNano())
			}
			if kind == wakeTerminalWriteDoorbell {
				cfg.inputGuard.factNeedsSample = true
			}
		}
		return nil
	}
	checkedInput := func() error {
		if err := beforeInput(); err != nil {
			return err
		}
		if cfg.activeSeatExit != nil {
			cfg.activeSeatExit.writeAttempted = true
		}
		if kind == wakeTerminalWriteDoorbell && chunk != "\r" {
			cfg.ownTextPending = true
			cfg.ownSubmitPending = cfg.ownSubmitPending || cfg.inputDelivery.oneSubmit
		}
		return nil
	}
	if cfg.terminalWrite != nil {
		err := cfg.terminalWrite(chunk, checkedInput)
		if kind == wakeTerminalWriteDoorbell && chunk == "\r" && err == nil {
			cfg.ownTextPending = false
			cfg.ownSubmitPending = false
		}
		if err != nil {
			if isWakeDispatchRefusal(err) || errors.Is(err, errWakePiBridgeWriteHeld) {
				return false, err
			}
			if isWakeTerminalControlStopped(err) {
				return false, nil
			}
			var unsupported *wakeInjectorUnsupportedError
			if errors.As(err, &unsupported) {
				return true, err
			}
			return true, &wakeTerminalAuthorityError{err: err}
		}
		return true, nil
	}
	if err := checkedInput(); err != nil {
		return false, err
	}
	err = tiocstiInject(chunk)
	if kind == wakeTerminalWriteDoorbell && chunk == "\r" && err == nil {
		cfg.ownTextPending = false
		cfg.ownSubmitPending = false
	}
	return true, err
}

func writePendingWakeInputChunk(
	cfg *wakeConfig,
	state *wakeInputDeliveryState,
	chunk string,
) (bool, error) {
	if state.acceptanceUncertain {
		return false, &wakeInputDemotionBlockedError{
			err: errors.New("a prior terminal write has uncertain acceptance"),
		}
	}
	if state.acceptedBytes < 0 || state.acceptedBytes > len(chunk) {
		state.acceptanceUncertain = true
		return false, &wakeTerminalProgressUncertainError{
			err: fmt.Errorf(
				"invalid retained input offset %d for %d-byte chunk",
				state.acceptedBytes,
				len(chunk),
			),
		}
	}
	remaining := chunk[state.acceptedBytes:]
	wrote, err := writeTerminalChunk(cfg, remaining, wakeTerminalWriteDoorbell)
	if err == nil {
		if wrote {
			state.acceptedBytes = 0
		} else if state.confirmedInput() {
			return false, &wakeTerminalPartialProgressError{
				err: errors.New("terminal write authorization is temporarily unavailable"),
			}
		}
		return wrote, nil
	}

	var unsupported *wakeInjectorUnsupportedError
	if errors.As(err, &unsupported) {
		if state.blocksDemotion() {
			return wrote, &wakeInputDemotionBlockedError{err: err}
		}
		return wrote, err
	}
	if isWakeDispatchRefusal(err) {
		return false, err
	}
	if !wrote {
		if state.confirmedInput() {
			return false, &wakeTerminalPartialProgressError{err: err}
		}
		return false, err
	}

	var progress wakeTerminalAcceptedProgress
	if !errors.As(err, &progress) {
		if isWakeTerminalAuthorityLoss(err) {
			if state.confirmedInput() {
				return true, &wakeTerminalPartialProgressError{err: err}
			}
			return true, err
		}
		state.acceptanceUncertain = true
		return true, &wakeTerminalProgressUncertainError{err: err}
	}
	accepted := progress.wakeAcceptedBytes()
	if accepted < 0 || accepted >= len(remaining) {
		state.acceptanceUncertain = true
		return true, &wakeTerminalProgressUncertainError{
			err: fmt.Errorf(
				"invalid terminal progress %d for %d-byte suffix: %w",
				accepted,
				len(remaining),
				err,
			),
		}
	}
	state.acceptedBytes += accepted
	if state.confirmedInput() {
		return true, &wakeTerminalPartialProgressError{err: err}
	}
	return true, err
}

// rawSubmitPrelude returns the bytes injected between the drained notification
// text and the settle delay. codex targets get a single LF: codex-tui maps a
// raw 0x0A to Ctrl-J, whose editor binding routes through handle_input_basic,
// which flushes and clears any active paste-burst state before inserting a
// newline (trailing whitespace is trimmed from the submitted payload). In the
// reproduced Ghostty + kitty-enhanced codex-tui wake path a raw \r alone did
// not submit at any tested delay; the LF prelude unlocks the later \r submit.
//
// Everything injected here must stay single-byte control characters. TIOCSTI
// delivers one byte per ioctl, so a multi-byte escape sequence (e.g. the kitty
// CSI-u Enter ESC[13u) can be split by reader scheduling — and a reader that
// sees a lone ESC parses the Escape key, which cancels an active codex turn
// and leaves the sequence tail as literal composer text.
func rawSubmitPrelude(cfg *wakeConfig) string {
	if cfg.harness != "" {
		return harness.Lookup(cfg.harness).SubmitPrelude
	}
	if wakeHandleNames(cfg, launch.CodexProvider) {
		return harness.Lookup(harness.Codex).SubmitPrelude
	}
	return ""
}

// pasteSubmitDelay is the wait between a pasted notification and its submit
// Enter: the harness's own delay when it has one, otherwise enough to put the
// Enter in a separate read cycle from the paste.
func pasteSubmitDelay(cfg *wakeConfig) time.Duration {
	if delay := harness.Lookup(cfg.harness).PasteSubmitDelay; delay > 0 {
		return delay
	}
	return pasteSubmitReadCycleDelay
}

func clearWakeInputState(cfg *wakeConfig) {
	cfg.inputDelivery.reset()
}

func retireWakeInputState(cfg *wakeConfig, cause error) error {
	if cfg.inputDelivery.blocksDemotion() {
		if cause == nil {
			cause = errors.New("input retirement requested before terminal completion")
		}
		return &wakeInputDemotionBlockedError{err: cause}
	}
	cfg.doorbell.reset()
	persistWakeDoorbellStatusBestEffort(cfg)
	clearWakeInputState(cfg)
	return nil
}

func disableWakeInput(cfg *wakeConfig, cause error) error {
	rememberRequestedWakeInputMode(cfg)
	if err := retireWakeInputState(cfg, cause); err != nil {
		return err
	}
	cfg.injectMode = wakeInjectModeNone
	cfg.legacyTIOCSTIDemoted = false
	return nil
}

func disableWakeInputForLegacyTIOCSTI(cfg *wakeConfig, cause error) error {
	rememberRequestedWakeInputMode(cfg)
	if err := retireWakeInputState(cfg, cause); err != nil {
		return err
	}
	cfg.injectMode = wakeInjectModeNone
	cfg.legacyTIOCSTIDemoted = true
	return nil
}

func rememberRequestedWakeInputMode(cfg *wakeConfig) {
	if cfg.requestedInjectMode != "" ||
		cfg.injectMode == "" ||
		cfg.injectMode == wakeInjectModeNone {
		return
	}
	cfg.requestedInjectMode = cfg.injectMode
}

func (state wakeInputDeliveryState) checkAcceptanceAfterInboxProgress() error {
	if state.acceptanceUncertain {
		return &wakeInputDemotionBlockedError{err: errors.New("inbox progressed after a terminal write with uncertain acceptance")}
	}
	return nil
}

func reconcileWakeInputAfterProgress(cfg *wakeConfig, survivor bool) error {
	if err := cfg.inputDelivery.checkAcceptanceAfterInboxProgress(); err != nil {
		return err
	}
	if cfg.inputDelivery.oneSubmit {
		return nil
	}
	if !survivor || cfg.settings.attended {
		// Physical progress retires the old suffix. Replacement mail can
		// start a fresh delivery under its own guard.
		clearWakeInputState(cfg)
		return nil
	}
	if cfg.inputDelivery.phase == wakeInputPayloadPending {
		// Start fresh after progress instead of finishing obsolete doorbell text.
		clearWakeInputState(cfg)
		return nil
	}
	// A surviving member can still authorize the pending submission.
	cfg.beginInputAttempt()
	if _, err := resumeWakeInputDelivery(cfg); err != nil && !errors.Is(err, errWakeInputHeld) {
		return err
	}
	return nil
}

func injectTerminalNotification(
	cfg *wakeConfig,
	mode string,
	payload string,
	oneSubmit, guardInput bool,
) (bool, error) {
	state := &cfg.inputDelivery
	if state.acceptanceUncertain {
		return false, &wakeInputDemotionBlockedError{
			err: errors.New("new terminal input arrived after a write with uncertain acceptance"),
		}
	}
	if state.pending() && (state.mode != mode || state.payload != payload) {
		if state.phase == wakeInputPayloadPending && state.acceptedBytes == 0 {
			// The previous payload never made confirmed progress.
			state.reset()
		} else {
			completed, err := resumeWakeInputDelivery(cfg)
			if err != nil || !completed {
				return false, err
			}
		}
	}
	if !state.pending() {
		*state = wakeInputDeliveryState{
			phase:      wakeInputPayloadPending,
			mode:       mode,
			payload:    payload,
			oneSubmit:  oneSubmit,
			guardInput: guardInput,
		}
	}
	return resumeWakeInputDelivery(cfg)
}

func injectTerminalSubmitOnly(cfg *wakeConfig, mode string, guardInput bool) (bool, error) {
	state := &cfg.inputDelivery
	if state.acceptanceUncertain {
		return false, &wakeInputDemotionBlockedError{
			err: errors.New("submit-only terminal input followed a write with uncertain acceptance"),
		}
	}
	if state.pending() {
		if state.mode != mode || state.payload != "" {
			return false, &wakeInputDemotionBlockedError{
				err: errors.New("submit-only terminal input collided with retained payload delivery"),
			}
		}
		return resumeWakeInputDelivery(cfg)
	}

	// A submit-only reminder carries no fresh text and runs well after the
	// target's paste-burst window. Reusing the Codex LF prelude here would put a
	// literal blank line into an already-empty composer on every retry.
	*state = wakeInputDeliveryState{
		phase:      wakeInputPrimarySubmitPending,
		guardInput: guardInput,
		mode:       mode,
	}
	return resumeWakeInputDelivery(cfg)
}

func resumeWakeInputDelivery(cfg *wakeConfig) (accepted bool, retErr error) {
	primaryWritten := false
	defer func() {
		if accepted && retErr == nil && primaryWritten {
			cfg.sampleOwnRead()
		}
	}()
	state := &cfg.inputDelivery
	for state.pending() {
		switch state.phase {
		case wakeInputPayloadPending:
			if !cfg.waitForPiFirstInput() {
				return false, nil
			}
			if cfg.debug {
				_ = writeWakeDiagnostic(cfg, "amq wake [debug]: injecting %d bytes of text\n", len(state.payload))
			}
			wrote, err := writePendingWakeInputChunk(cfg, state, state.payload)
			if err != nil {
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: text inject failed: %v\n", err)
				}
				return false, err
			}
			if !wrote {
				return false, nil
			}
			if state.mode == wakeInjectModePaste {
				if state.guardInput {
					cfg.samplePasteDrain()
				}
				state.phase = wakeInputPrimarySubmitPending
				continue
			}
			if state.mode != wakeInjectModeRaw {
				return false, fmt.Errorf("unsupported pending wake input mode %q", state.mode)
			}

			state.phase = wakeInputRawPayloadQueued

		case wakeInputRawPayloadQueued:
			// The submit key must arrive in its own read() chunk; otherwise the
			// TUI can treat text+Enter as pasted input instead of a keypress.
			// Text still queued has no reader: a harness that quit part way
			// through it leaves the rest for the shell that takes the terminal
			// back, and a submit key would run that rest as a command there.
			waited, drained, err := cfg.waitRawDrain(
				rawInjectDrainTimeout,
				rawInjectDrainPollInterval,
			)
			switch {
			case err != nil:
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: input drain wait unavailable after %s: %v; holding the submit key\n", waited, err)
				}
				return false, nil
			case !drained:
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: text still queued after %s; holding the submit key for the terminal reader\n", waited)
				}
				return false, nil
			case cfg.debug:
				_ = writeWakeDiagnostic(cfg, "amq wake [debug]: input queue drained after %s\n", waited)
			}
			if rawSubmitPrelude(cfg) != "" {
				state.phase = wakeInputRawPreludePending
			} else {
				state.phase = wakeInputPrimarySubmitPending
			}

		case wakeInputRawPreludePending:
			prelude := rawSubmitPrelude(cfg)
			if prelude == "" {
				state.phase = wakeInputPrimarySubmitPending
				continue
			}
			wrote, err := writePendingWakeInputChunk(cfg, state, prelude)
			if err != nil {
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: prelude inject failed: %v\n", err)
				}
				return false, err
			}
			if !wrote {
				return false, nil
			}
			if cfg.debug {
				_ = writeWakeDiagnostic(cfg, "amq wake [debug]: prelude injected OK (%q)\n", prelude)
			}
			if state.guardInput {
				_, _, _ = cfg.waitRawDrain(rawInjectDrainTimeout, rawInjectDrainPollInterval)
			}
			state.phase = wakeInputPrimarySubmitPending

		case wakeInputPrimarySubmitPending:
			if state.mode == wakeInjectModePaste {
				// Keep Enter apart from the paste payload. The write below
				// authorizes the Enter after this wait, so a dialog or a
				// foreground change during it holds the submit.
				rawInjectSleep(pasteSubmitDelay(cfg))
			} else {
				// Hold the submit CR past the TUI's paste-burst window.
				rawInjectSleep(rawInjectSettleDelay)
			}
			if cfg.activeSeatExit != nil {
				// The existing settle delay lets the drained payload's read become
				// visible. Credit that read once; every later read refuses Enter.
				cfg.sampleOwnRead()
			}
			if state.oneSubmit && !ownerCommandMaySubmit(cfg) {
				// The owner's command no longer verifies: its Enter is never
				// sent, by this delivery or by any later resume of it.
				state.reset()
				return false, nil
			}
			if state.guardInput && cfg.enterHeld() {
				if state.oneSubmit {
					cfg.commands.refuseTyping(cfg, "terminal input changed before the command could be submitted")
				}
				state.reset()
				return false, errWakeInputHeld
			}
			wrote, err := writePendingWakeInputChunk(cfg, state, "\r")
			if err != nil {
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: submit key inject failed: %v\n", err)
				}
				return false, err
			}
			if !wrote {
				return false, nil
			}
			primaryWritten = true
			if state.oneSubmit && state.guardInput {
				// An owner command gets one Enter. Retain only its drain if the
				// reader has not taken it yet.
				_, drained, drainErr := cfg.waitRawDrain(rawInjectCRDrainTimeout, rawInjectDrainPollInterval)
				if drainErr == nil && !drained {
					state.phase = wakeInputRawRescueQueued
					return false, nil
				}
			}
			if state.mode == wakeInjectModePaste {
				if state.guardInput {
					cfg.samplePasteDrain()
				}
				state.reset()
				return true, nil
			}
			if state.oneSubmit {
				state.reset()
				return true, nil
			}
			if cfg.debug {
				_ = writeWakeDiagnostic(cfg, "amq wake [debug]: submit key injected OK\n")
			}

			// A repeat Enter rescues a swallowed first submit. Skip it only when
			// the first Enter is provably still queued.
			waited, drained, drainErr := cfg.waitRawDrain(
				rawInjectCRDrainTimeout,
				rawInjectDrainPollInterval,
			)
			if drainErr == nil && !drained {
				state.phase = wakeInputRawFirstSubmitQueued
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: submit key still queued after %s; skipping rescue submit\n", waited)
				}
				return false, nil
			}
			// When queue inspection is unavailable, preserve the historical one
			// spaced rescue, but retain this exact step across authority loss.
			state.phase = wakeInputRawRescuePending

		case wakeInputRawFirstSubmitQueued:
			waited, drained, err := cfg.waitRawDrain(
				rawInjectCRDrainTimeout,
				rawInjectDrainPollInterval,
			)
			if cfg.debug {
				switch {
				case err != nil:
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: pending submit drain check failed after %s: %v\n", waited, err)
				case !drained:
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: submit key still queued after %s; waiting for terminal reader\n", waited)
				}
			}
			if err != nil || !drained {
				return false, nil
			}
			state.phase = wakeInputRawRescuePending

		case wakeInputRawRescuePending:
			if state.guardInput && cfg.guardedInputEnabled() && !cfg.inputGuard.plainAttempt {
				// The first Enter was delivered. A second one 150 ms later can
				// submit text the person typed in between: the wake cannot tell
				// that read from the editor's own trailing read. A swallowed
				// first Enter is recovered by the full doorbell of the reminder.
				state.reset()
				return true, nil
			}
			rawInjectSleep(rawInjectSettleDelay)
			wrote, err := writePendingWakeInputChunk(cfg, state, "\r")
			if errors.Is(err, errWakeDoorbellStale) {
				// The primary Enter already landed. Retire the optional rescue,
				// crediting the write only to the attempt that actually made it.
				state.reset()
				if primaryWritten {
					return true, errWakeRescueSkipped
				}
				return false, err
			}
			if err != nil {
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: rescue submit inject failed: %v\n", err)
				}
				return false, err
			}
			if !wrote {
				return false, nil
			}
			if cfg.debug {
				_ = writeWakeDiagnostic(cfg, "amq wake [debug]: rescue submit injected OK\n")
			}
			waited, drained, drainErr := cfg.waitRawDrain(
				rawInjectCRDrainTimeout,
				rawInjectDrainPollInterval,
			)
			if drainErr != nil {
				// Queue inspection is best-effort. A successful write remains
				// the strongest available completion evidence.
				state.reset()
				return true, nil
			}
			if !drained {
				state.phase = wakeInputRawRescueQueued
				if cfg.debug {
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: rescue submit still queued after %s; waiting for terminal reader\n", waited)
				}
				return false, nil
			}
			state.reset()
			return true, nil

		case wakeInputRawRescueQueued:
			waited, drained, err := cfg.waitRawDrain(
				rawInjectCRDrainTimeout,
				rawInjectDrainPollInterval,
			)
			if cfg.debug {
				switch {
				case err != nil:
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: pending submit drain check failed after %s: %v\n", waited, err)
				case !drained:
					_ = writeWakeDiagnostic(cfg, "amq wake [debug]: submit key still queued after %s; waiting for terminal reader\n", waited)
				}
			}
			if err != nil || !drained {
				return false, nil
			}
			state.reset()
			return true, nil

		default:
			return false, fmt.Errorf("invalid pending wake input phase %d", state.phase)
		}
	}
	return true, nil
}

func waitForInputQueueDrain(
	samplePending func() (int, error),
	now func() time.Time,
	sleep func(time.Duration),
	timeout time.Duration,
	pollInterval time.Duration,
) (time.Duration, bool, error) {
	if pollInterval <= 0 {
		pollInterval = rawInjectDrainPollInterval
	}

	start := now()
	deadline := start.Add(timeout)
	for {
		pending, err := samplePending()
		current := now()
		elapsed := current.Sub(start)
		if err != nil {
			return elapsed, false, err
		}
		if pending <= 0 {
			return elapsed, true, nil
		}
		if timeout <= 0 || !current.Before(deadline) {
			return elapsed, false, nil
		}

		delay := pollInterval
		if remaining := deadline.Sub(current); remaining > 0 && remaining < delay {
			delay = remaining
		}
		if delay <= 0 {
			return elapsed, false, nil
		}
		sleep(delay)
	}
}

func injectVia(cfg *wakeConfig, text string) error {
	if cfg.debug {
		_ = writeWakeDiagnostic(cfg, "amq wake [debug]: inject-via mode, running: %s %s <text>\n", cfg.injectVia, strings.Join(cfg.injectArgs, " "))
	}

	// Test-only deterministic hook: bypasses subprocess exec and timeout so
	// the observed behavior (progress classification, attention fallback) is
	// verified without a wall-clock deadline selecting the outcome.
	if cfg.injectViaHook != nil {
		if err := cfg.checkPeerDispatch(); err != nil {
			return err
		}
		stderr, runErr := cfg.injectViaHook(text)
		if cfg.debug {
			_ = writeWakeDiagnostic(cfg, "amq wake [debug]: inject-via hook stderr=%q err=%v\n", stderr, runErr)
		}
		return classifyInjectViaResult(stderr, runErr)
	}

	executable := strings.TrimSpace(cfg.injectVia)
	if executable == "" {
		return fmt.Errorf("inject-via command is blank")
	}
	if err := validateResolvedWakeInjectViaPath(executable); err != nil {
		return err
	}

	timeout := cfg.settings.injectTimeout
	if timeout <= 0 {
		timeout = defaultInjectTimeout
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	args := append([]string{}, cfg.injectArgs...)
	args = append(args, text)
	cmd := exec.CommandContext(ctx, executable, args...)
	waitDelay := timeout / 10
	if waitDelay <= 0 {
		waitDelay = time.Millisecond
	}
	if waitDelay > 100*time.Millisecond {
		waitDelay = 100 * time.Millisecond
	}
	cmd.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cfg.checkPeerDispatch(); err != nil {
		return err
	}
	runErr := cmd.Run()
	output := stdout.String() + stderr.String()
	if ctx.Err() == context.DeadlineExceeded || errors.Is(runErr, exec.ErrWaitDelay) {
		if cfg.debug {
			_ = writeWakeDiagnostic(cfg, "amq wake [debug]: inject-via timed out after %s (%s)\n", timeout, output)
		}
		return fmt.Errorf("inject-via timed out after %s", timeout)
	}
	if cfg.debug && runErr != nil {
		_ = writeWakeDiagnostic(cfg, "amq wake [debug]: inject-via failed: %v (%s)\n", runErr, output)
	}
	return classifyInjectViaResult(stderr.String(), runErr)
}

// classifyInjectViaResult maps the stderr output and exit error of an
// inject-via process (real or hooked) to the typed injector errors that
// deliverWakeNotification routes on. Both the subprocess and test-hook paths
// use this single classifier so the behavior under test is the production
// classification, not a duplicate.
func classifyInjectViaResult(stderr string, runErr error) error {
	progress := parseWakeInjectorProgress(stderr)
	if runErr != nil {
		if progress == wakeInjectorProgressUncertain {
			return &wakeTerminalProgressUncertainError{err: runErr}
		}
		if progress == wakeInjectorProgressDeferred {
			return &wakeInjectorDeferredError{err: runErr}
		}
		return runErr
	}
	switch progress {
	case wakeInjectorProgressAccepted:
		return nil
	case wakeInjectorProgressUncertain:
		return &wakeTerminalProgressUncertainError{
			err: errors.New("inject-via declared uncertain progress"),
		}
	case wakeInjectorProgressDeferred:
		return &wakeTerminalProgressUncertainError{
			err: errors.New("inject-via declared deferred progress with exit status 0"),
		}
	default:
		return &wakeInjectorLegacyError{
			err: &wakeTerminalProgressUncertainError{
				err: errors.New("inject-via exited 0 without AMQ_INJECT_PROGRESS=accepted"),
			},
		}
	}
}

func sanitizeForTTY(s string) string {
	return strings.Map(func(r rune) rune {
		// Filter ASCII controls (0x00-0x1F), DEL (0x7F), and C1 controls (0x80-0x9F)
		// C1 range includes 0x9B which some terminals interpret as CSI
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, s)
}

func (cfg *wakeConfig) notificationWriter() *notificationattempt.Writer {
	return notificationattempt.NewWriterWithAdmission(cfg.root, cfg.me, func(root string) (func(), error) {
		h, err := admitZapGate(root)
		if err != nil {
			return nil, err
		}
		return h.Release, nil
	})
}
