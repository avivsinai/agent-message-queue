package cli

// The wake side of the pi bridge doorbell (bead agent-message-queue-e1gx).
// The rows are the rulings after the live rows on real pi: one ask per wake
// tick, and the ask never waits — a pending ask finishes on a later tick
// (D1); the busy bound starts at the cohort's first refusal and equals
// input_max_hold, and the fallback line says why (D2); the exclusive create
// of "withdrawn" is the only authority to type (D3); a decision is never
// deleted or rewritten (D4); acceptance is evidence that arrives later,
// collected on ordinary ticks and attributed to its own claim's cohort,
// marked seen only after the record lands (D5); the request names the pi
// process it is for (D6); only proven-finished attempts are retired, and
// the retention cap never evicts an outstanding group (D7).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
)

func writePiBridgeLivenessFile(t *testing.T, root, me string, pid int, gen string, rev int, live bool, mod time.Time, processStart ...string) {
	t.Helper()
	dir := filepath.Join(root, "agents", me, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"protocol":           wakePiBridgeProtocol,
		"live":               live,
		"at":                 mod.UTC().Format(time.RFC3339Nano),
		"pid":                pid,
		"surface":            "tui",
		"session_generation": gen,
		"bridge_revision":    rev,
		"doorbell":           true,
	}
	if len(processStart) > 0 {
		record["process_start"] = processStart[0]
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.liveness")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

type wakePiBridgeHarness struct {
	t         *testing.T
	root      string
	now       time.Time
	cfg       *wakeConfig
	injected  []string
	proofErr  error
	ownerDead bool
	// pending is one stable pending-file identity for the whole harness:
	// a real inbox file keeps its identity between scans, and a fresh
	// fabricated mtime per deliver would look like an in-place
	// replacement and reset the ladder under the collector's accounting.
	pending map[string]os.FileInfo
	live    *wakePiBridgeLiveness
	// bridgeDecision is what the simulated bridge writes when respond()
	// runs: "claimed", "refused", "garbage" (an unreadable decision file),
	// or "" (no answer). bridgeReason overrides the refusal reason when set.
	bridgeDecision string
	bridgeReason   string
}

func newWakePiBridgeHarness(t *testing.T) *wakePiBridgeHarness {
	t.Helper()
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		return 0, true, nil
	})
	stubRawInjectSleep(t)
	const (
		harnessOwnerStart = "4242.000000000"
		harnessBootID     = "11111111-1111-1111-1111-111111111111"
	)
	h := &wakePiBridgeHarness{t: t, root: root, now: time.Unix(1_800_000_000, 0)}
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		if pid == 4242 {
			if h.ownerDead {
				return wakeProcessInfo{PID: pid, Running: false}
			}
			return wakeProcessInfo{
				PID:        pid,
				Running:    true,
				StartToken: harnessOwnerStart,
				BootID:     harnessBootID,
				Executable: "amq",
			}
		}
		return inspectWakeProcessPlatform(pid)
	})
	owner := &wakeOwner{PID: 4242, ProcessStart: harnessOwnerStart, BootID: harnessBootID}
	writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          4242,
		TTY:          "/dev/ttys005",
		Started:      h.now.UTC().Format(time.RFC3339),
		ProcessStart: harnessOwnerStart,
		BootID:       harnessBootID,
		Executable:   "amq",
		WakeMode:     wakeInjectModePaste,
		Generation:   "pi-bridge-harness",
	})
	h.cfg = &wakeConfig{
		me:             "codex",
		root:           root,
		session:        "s",
		wakeOwner:      owner,
		injectMode:     wakeInjectModePaste,
		retryUntil:     wakeRetryUntilInjected,
		settings:       wakeSettings{},
		cohortIDs:      []string{"m1"},
		doorbellNow:    func() time.Time { return h.now },
		attentionIsTTY: func() bool { return false },
		terminalWrite: checkedTerminalWriter(func(text string) error {
			h.injected = append(h.injected, text)
			return nil
		}),
		recordNotifierStatus: func(string, string, string) error { return nil },
		piBridgeLivenessRead: func(time.Time) (wakePiBridgeLiveness, bool) {
			if h.live == nil {
				return wakePiBridgeLiveness{}, false
			}
			return *h.live, true
		},
		piBridgeOwnerProof: func(int) error { return h.proofErr },
	}
	return h
}

// respond is the simulated bridge: it writes the configured decision for
// the newest undecided request, exactly as the extension would between two
// wake ticks. The wake itself never waits, so the test drives it.
func (h *wakePiBridgeHarness) respond() {
	h.t.Helper()
	if h.live == nil || h.bridgeDecision == "" {
		return
	}
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	attemptID := ""
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".decision.json") ||
			strings.HasSuffix(name, ".result.json") || strings.HasSuffix(name, ".cohort.json") ||
			strings.HasSuffix(name, ".turn.json") {
			continue
		}
		candidate := strings.TrimSuffix(name, ".json")
		if _, err := os.Stat(filepath.Join(dir, candidate+".decision.json")); err == nil {
			continue
		}
		attemptID = candidate
		break
	}
	if attemptID == "" {
		return
	}
	if h.bridgeDecision == "garbage" {
		if err := os.WriteFile(filepath.Join(dir, attemptID+".decision.json"), []byte("{not json"), 0o600); err != nil {
			h.t.Fatal(err)
		}
		return
	}
	reason := h.bridgeReason
	if reason == "" {
		reason = "pi is busy with other work"
	}
	payload, err := json.Marshal(wakePiBridgeDecision{
		Protocol: wakePiBridgeProtocol,
		Attempt:  attemptID,
		Decision: h.bridgeDecision,
		Reason:   reason,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attemptID+".decision.json"), payload, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *wakePiBridgeHarness) capableBridge() {
	h.live = &wakePiBridgeLiveness{PID: 4242, Generation: "gen-1", Surface: "tui", Doorbell: true}
}

func (h *wakePiBridgeHarness) pendingFiles() map[string]os.FileInfo {
	h.t.Helper()
	if h.pending == nil {
		h.pending = wakeDoorbellTestFiles(h.t, "pending.md")
	}
	return h.pending
}

func (h *wakePiBridgeHarness) deliverPending() {
	h.t.Helper()
	h.cfg.doorbell.arm(h.pendingFiles())
}

// publishedRequests lists the request files under doorbell/.
func (h *wakePiBridgeHarness) publishedRequests() []string {
	h.t.Helper()
	entries, err := os.ReadDir(filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasSuffix(e.Name(), ".decision.json") &&
			!strings.HasSuffix(e.Name(), ".result.json") && !strings.HasSuffix(e.Name(), ".cohort.json") &&
			!strings.HasSuffix(e.Name(), ".turn.json") {
			names = append(names, e.Name())
		}
	}
	return names
}

// doorbellDirFileCount counts every file under doorbell/.
func (h *wakePiBridgeHarness) doorbellDirFileCount() int {
	h.t.Helper()
	entries, err := os.ReadDir(filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return len(entries)
}

// ledgerLog reads the notification attempt journal, "" when there is none.
func (h *wakePiBridgeHarness) ledgerLog() string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, "agents", "codex", "receipts", notificationattempt.LogFilename))
	if err != nil {
		return ""
	}
	return string(data)
}

// ledgerDetailsFor returns the ledger result rows recorded under one
// message id, so a test can check each message's own ledger.
func (h *wakePiBridgeHarness) ledgerDetailsFor(messageID string) []string {
	h.t.Helper()
	log := h.ledgerLog()
	if log == "" {
		return nil
	}
	var details []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		var rec notificationattempt.Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.Phase != "result" {
			continue
		}
		for _, id := range rec.MessageIDs {
			if id == messageID {
				details = append(details, rec.Detail)
				break
			}
		}
	}
	return details
}

// typedChunks returns the terminal chunks typed and clears the record.
func (h *wakePiBridgeHarness) typedChunks() []string {
	got := h.injected
	h.injected = nil
	return got
}

func (h *wakePiBridgeHarness) advance(d time.Duration) { h.now = h.now.Add(d) }

func (h *wakePiBridgeHarness) deliver() {
	h.t.Helper()
	current := h.pendingFiles()
	notice := peerWakeNotification("test message")
	if err := deliverNewMessageNotification(h.cfg, notice, false, wakePendingMessages{eligible: current, physical: current}); err != nil {
		h.t.Fatalf("deliverNewMessageNotification: %v", err)
	}
}

// presentViaBridge walks one full bridge presentation: the publish ask,
// the bridge's decision, and the tick that finishes the ask.
func (h *wakePiBridgeHarness) presentViaBridge() {
	h.t.Helper()
	h.deliver()
	h.respond()
	h.deliver()
}

func (h *wakePiBridgeHarness) fullLineTyped() bool {
	got := h.typedChunks()
	return len(got) == 2 && strings.Contains(got[0], coopWakeDoorbell)
}

// TestWakePiBridgeNoCapableBridgeTakesTodaysPath: with no bridge loaded
// (absent, wrong surface, no doorbell capability) the terminal path runs and
// publishes nothing under doorbell/. An owner proof failure while a capable
// bridge heartbeat is present holds by R2 instead of typing.
func TestLateParkedOfferClaimPreservesRevivedCohort(t *testing.T) {
	// Regression from the sd9k Codex gate: claim class follows publication,
	// not the cohort phase when the late claim arrives.
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.deliverPending()
	state := &h.cfg.doorbell
	for range wakeDoorbellInitialAttemptBudget {
		state.recordAttempt(h.now)
	}
	h.advance(wakeDoorbellAttentionRetryMax)
	stderr := captureWakeStderr(t, func() {
		h.deliver()
	})
	logText := "amq wake: reminders for this unread mail stopped; offered the doorbell to the Pi bridge again"
	if !strings.Contains(stderr, logText) {
		t.Fatalf("the parked offer was not visible in the wake log: %q", stderr)
	}
	requests := h.publishedRequests()
	if len(requests) != 1 {
		t.Fatalf("parked cohort did not publish its open offer: %v", requests)
	}

	// Codex gate reproduction on sd9k: a legacy-busy refusal can retire and
	// republish before presentation advances the cadence counter. One exact,
	// numberless publication line keeps both requests observable.
	firstRequest := requests[0]
	h.advance(wakeDialogRecheck)
	h.deliver()
	h.advance(wakeDialogRecheck)
	stderr = captureWakeStderr(t, func() { h.deliver() })
	requests = h.publishedRequests()
	if len(requests) != 1 || requests[0] == firstRequest {
		t.Fatalf("busy offer retry did not publish a distinct request: before=%q after=%v", firstRequest, requests)
	}
	if _, line, ok := strings.Cut(stderr, "Z "); !ok || line != logText+"\n" {
		t.Fatalf("busy offer retry wake log = %q, want only the exact parked-offer line", stderr)
	}

	h.pending["added.md"] = wakeDoorbellTestFiles(t, "added.md")["added.md"]
	h.cfg.cohortIDs = []string{"m1", "m2"}
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogUnknown, nil }
	h.deliver()
	if requests := h.publishedRequests(); state.phase != wakeDoorbellRetrying || len(requests) != 1 {
		t.Fatalf("addition did not revive under its dialog hold: phase=%v requests=%v", state.phase, requests)
	}

	h.bridgeDecision = "claimed"
	h.respond()
	h.cfg.collectPiBridgeResults()
	if !strings.Contains(h.ledgerLog(), "presented by the pi bridge") {
		t.Fatal("the late claim was not collected")
	}
	if state.reminderAttempts != 4 || state.parkedOffers != 0 ||
		state.phase != wakeDoorbellRetrying {
		t.Fatalf("late parked offer spent the revived cohort's budget: %v", state)
	}
	// One ordinary reminder (5s after its first attempt) followed by four
	// capped-retry attempts leaves an 80s ladder deadline (5+10+20+40). The
	// revived addition rides that existing deadline; the dialog recheck is 2s.
	h.advance(80 * time.Second)
	h.advance(wakeDialogRecheck)
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogClosed, nil }
	h.deliver()
	if requests := h.publishedRequests(); len(requests) != 2 {
		t.Fatalf("revived cohort did not receive its due ask: %v", requests)
	}
}

func TestWakePiBridgeNoCapableBridgeTakesTodaysPath(t *testing.T) {
	for name, setup := range map[string]func(*wakePiBridgeHarness){
		"absent": func(h *wakePiBridgeHarness) {},
		"other surface": func(h *wakePiBridgeHarness) {
			h.live = &wakePiBridgeLiveness{PID: 4242, Generation: "gen-1", Surface: "rpc", Doorbell: true}
		},
		"no capability": func(h *wakePiBridgeHarness) {
			h.live = &wakePiBridgeLiveness{PID: 4242, Generation: "gen-1", Surface: "tui"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWakePiBridgeHarness(t)
			setup(h)
			h.deliverPending()
			h.deliver()
			if names := h.publishedRequests(); len(names) != 0 {
				t.Fatalf("bridge requests published: %v", names)
			}
			if !h.fullLineTyped() {
				t.Fatal("terminal delivery did not run the full fixed line")
			}
		})
	}
	t.Run("owner proof holds by R2", func(t *testing.T) {
		h := newWakePiBridgeHarness(t)
		h.capableBridge()
		h.proofErr = os.ErrPermission
		h.deliverPending()
		h.deliver()
		if names := h.publishedRequests(); len(names) != 0 {
			t.Fatalf("bridge requests published: %v", names)
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("owner proof failure typed into terminal: %q", got)
		}
	})
}

// Field regression: a startup bridge without an active model must not offer
// a doorbell into a pi session that cannot start its turn yet.
func TestWakePiBridgeStartupReadinessTransition(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.piBridgeLivenessRead = nil // inspect the real on-disk capability record
	dir := filepath.Join(h.root, "agents", h.cfg.me, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "bridge.liveness")
	record := func(doorbell bool) {
		t.Helper()
		body := []byte(fmt.Sprintf(`{"protocol":%q,"live":true,"pid":4242,"surface":"tui","session_generation":"startup","bridge_revision":9,"doorbell":%t}`, wakePiBridgeProtocol, doorbell))
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, h.now, h.now); err != nil {
			t.Fatal(err)
		}
	}
	record(false)
	ids := append([]string(nil), h.cfg.cohortIDs...)
	facts := h.cfg.piBridgeDoorbellFacts(ids, h.now)
	if got := decidePiBridge(facts); got.branch != "bridge_not_ready" {
		t.Fatalf("startup decision branch = %q, want bridge_not_ready (action=%v)", got.branch, got.action)
	}
	if text := piBridgeHoldTextFor(h.cfg.me, "bridge_not_ready", "", facts, nil, false); text.cause != "pi has no active model yet; select a model in pi to release this hold" {
		t.Fatalf("startup hold notice = %q, want active-model guidance", text.cause)
	}
	h.deliverPending()
	h.deliver()
	if names := h.publishedRequests(); len(names) != 0 {
		t.Fatalf("startup bridge requests published before model readiness: %v", names)
	}
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("startup bridge typed before model readiness: %q", got)
	}

	record(true)
	h.advance(wakeDialogRecheck)
	h.deliver()
	if names := h.publishedRequests(); len(names) != 1 {
		t.Fatalf("model-ready bridge requests = %v, want one", names)
	}
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("model-ready bridge typed instead of using its exchange: %q", got)
	}
}

// TestWakePiBridgeClaimPresentsWithoutSubmitOnly: a claimed attempt types
// nothing, records the presentation on the cohort's cadence (announced
// phase, a retry deadline), and leaves presentationConfirmed false, so the
// next reminder plans the full fixed line, never a bare Enter. The request
// names the pi process it is for, not the wake's pid. The ask itself never
// waits: the publish ask returns engaged, and the next tick finishes it.
func TestWakePiBridgeClaimPresentsWithoutSubmitOnly(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.presentViaBridge()

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("a claim typed into the terminal: %q", got)
	}
	if h.cfg.doorbell.presentationConfirmed {
		t.Fatal("a bridge claim set the submit-only state")
	}
	// The presentation advances the cohort's ladder and budget exactly as a
	// typed attempt does: phase retrying, next attempt on the 5s base.
	if h.cfg.doorbell.phase != wakeDoorbellRetrying {
		t.Fatalf("phase = %v, want retrying (presented on the ladder)", h.cfg.doorbell.phase)
	}
	if h.cfg.doorbell.attempts != 1 {
		t.Fatalf("attempts = %d, want the presentation to advance the cadence once", h.cfg.doorbell.attempts)
	}
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	names := h.publishedRequests()
	if len(names) != 1 {
		t.Fatalf("published requests = %v, want one", names)
	}
	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	var req wakePiBridgeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		t.Fatal(err)
	}
	if req.PID != 4242 {
		t.Fatalf("request pid = %d, want the bridge's 4242", req.PID)
	}
}

// TestWakePiBridgeBusyRefusalHoldsAcrossTicks (hgwz R1/R2): a live bridge
// that refuses busy never falls back to terminal typing, even past
// input_max_hold or with input_max_hold == 0.
func TestWakePiBridgeBusyRefusalHoldsAcrossTicks(t *testing.T) {
	for _, hold := range []time.Duration{15 * time.Second, 0} {
		h := newWakePiBridgeHarness(t)
		h.capableBridge()
		h.live.BridgeRevision = 13
		h.cfg.settings.inputMaxHold = hold
		h.bridgeDecision = "refused"
		h.deliverPending()
		h.deliver()
		h.respond()
		for i := 0; i < 9; i++ {
			h.deliver()
			if got := h.typedChunks(); len(got) != 0 {
				t.Fatalf("hold=%s: live bridge busy refusal typed at tick %d: %q", hold, i, got)
			}
			h.respond()
			h.advance(2 * time.Second)
		}
	}
}

// A host-deliver bridge can refuse busy at the newest revision. The refusal
// stays held until the retry is due, then a fresh claim types nothing.
func TestWakePiBridgeNewestBusyRefusalRetriesAndAccepts(t *testing.T) {
	for _, detail := range []string{"", "paused by the operator"} {
		t.Run(detail, func(t *testing.T) {
			h := newWakePiBridgeHarness(t)
			h.capableBridge()
			h.live.BridgeRevision = 13
			h.bridgeDecision = "refused"
			h.deliverPending()
			h.presentViaBridge()
			first := h.publishedRequests()
			if len(first) != 1 {
				t.Fatalf("initial requests = %v", first)
			}
			decision := wakePiBridgeDecision{Protocol: wakePiBridgeProtocol, Attempt: first[0], Decision: "refused", Reason: wakePiBridgeLegacyBusyReason, Detail: detail}
			data, err := json.Marshal(decision)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell"), first[0]+".decision.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			facts := h.cfg.piBridgeDoorbellFacts(h.cfg.cohortIDs, h.now)
			if got := decidePiBridge(facts); got.action != piBridgeActionUncertainHold || got.branch != "bridge_busy" {
				t.Fatalf("busy refusal = %+v", got)
			}
			snapshot := readPiBridgeAskSnapshot(filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell"), first[0], h.now)
			if snapshot.DecisionDetail != detail {
				t.Fatalf("busy snapshot = %+v", snapshot)
			}
			text := piBridgeHoldTextFor(h.cfg.me, "bridge_busy", detail, facts, nil, false)
			notice := text.cause + " " + text.remedy
			if detail != "" && (!strings.Contains(notice, detail) || strings.Contains(notice, "when the turn ends")) {
				t.Fatalf("busy notice = %q", notice)
			}
			h.advance(22 * time.Second)
			h.deliver()
			h.bridgeDecision = "claimed"
			h.respond()
			h.deliver()
			if got := h.typedChunks(); len(got) != 0 {
				t.Fatalf("busy retry typed into the terminal: %q", got)
			}
		})
	}
}

// hgwz.1 follow-up on 0.183.0: changing heartbeat ages made the legacy
// busy refusal repeat its diagnostic every time the wake retried. The
// replacement cohort's accepted doorbell must close that original hold.
func TestWakePiBridgeBusyHoldLogsOnlyTransitions(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.cfg.wakeOwner = nil
	h.bridgeDecision = "refused"
	inbox := fsq.AgentInboxNew(h.root, h.cfg.me)
	mail := func(filename, id string) {
		t.Helper()
		message := format.Message{Header: format.Header{ID: id, From: "claude", Subject: id}}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, filename), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scan := func() {
		t.Helper()
		if err := notifyNewMessages(h.cfg); err != nil {
			t.Fatal(err)
		}
	}
	mail("first.md", "m1")
	mail("second.md", "m2")
	log := captureWakeStderr(t, func() {
		for i := 0; i < 9; i++ {
			h.live.Age = time.Duration(i) * time.Millisecond
			scan()
			h.respond()
			h.advance(2 * time.Second)
		}
	})
	if got := strings.Count(log, "doorbell held, nothing typed"); got != 1 ||
		!strings.Contains(log, "pi bridge busy; doorbell held") ||
		strings.Count(log, "branch=bridge_by_mailbox") != 1 {
		t.Fatalf("wake log = %q, want one mailbox route and one busy hold", log)
	}

	// Partial drain and new mail change the ask's cohort. Acceptance still
	// covers the held messages that remain, even with a different attempt key.
	if err := os.Remove(filepath.Join(inbox, "second.md")); err != nil {
		t.Fatal(err)
	}
	mail("third.md", "m3")
	before := h.publishedRequests()
	scan()
	var attempt string
	for _, filename := range h.publishedRequests() {
		if !slices.Contains(before, filename) {
			attempt = strings.TrimSuffix(filename, ".json")
			break
		}
	}
	if attempt == "" {
		t.Fatal("expected an ask for the changed cohort")
	}
	h.bridgeDecision = "claimed"
	h.respond()
	h.writeBridgeResult(attempt, true)
	log = captureWakeStderr(t, func() {
		scan()
		scan()
	})
	if strings.Count(log, "pi bridge hold ended: delivered through the Pi bridge") != 1 {
		t.Fatalf("wake log = %q, want one accepted-delivery closure", log)
	}
}

// TestWakePiBridgeDeadlineWithdrawsAndHoldsWhileAliveThenFallsBackOnExit:
// with no decision by the request deadline, the wake's exclusive create of
// withdrawn settles the attempt. While pi is alive it holds (R2); if pi has
// exited, the terminal path runs with the full fixed line (R3).
func TestWakePiBridgeDeadlineWithdrawsAndHoldsWhileAliveThenFallsBackOnExit(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.deliverPending()
	h.deliver() // the publish ask
	h.advance(3 * time.Second)
	h.deliver() // deadline tick: withdrawn create wins, pi still alive -> hold (R2)

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("withdrawn ask typed while pi alive: %q", got)
	}
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var withdrawn int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".decision.json") {
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var dec wakePiBridgeDecision
			if err := json.Unmarshal(data, &dec); err != nil {
				t.Fatal(err)
			}
			if dec.Decision != "withdrawn" {
				t.Fatalf("decision %q, want withdrawn", dec.Decision)
			}
			withdrawn++
		}
	}
	if withdrawn == 0 {
		t.Fatal("the wake did not withdraw its attempt")
	}

	// Once pi exits (replaced by a shell), a withdrawn ask authorizes the
	// terminal path with the full fixed line.
	h2 := newWakePiBridgeHarness(t)
	h2.capableBridge()
	h2.deliverPending()
	h2.deliver()
	h2.live = nil
	h2.ownerDead = true
	h2.advance(3 * time.Second)
	h2.deliver()
	if !h2.fullLineTyped() {
		t.Fatalf("exited pi did not fall back with full fixed line: %q", h2.typedChunks())
	}
}

// TestWakePiBridgeUnreadableDecisionTypesNothing: a decision file that
// exists but is unreadable proves no winner, so the wake types nothing
// this pass and never rewrites the decision.
func TestWakePiBridgeUnreadableDecisionTypesNothing(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "garbage"
	h.deliverPending()
	h.deliver()
	h.respond()
	h.deliver()

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("an unreadable decision typed into the terminal: %q", got)
	}
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	names := h.publishedRequests()
	if len(names) != 1 {
		t.Fatalf("published requests = %v, want one", names)
	}
	decision, err := os.ReadFile(filepath.Join(dir, strings.TrimSuffix(names[0], ".json")+".decision.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(decision) != "{not json" {
		t.Fatalf("the decision file was rewritten: %q", decision)
	}
}

// TestWakePiBridgeClaimReadBackAfterDeadlinePresents: the bridge writes its
// claim in the window between the wake's deadline and the withdrawal
// create; the existing decision decides, the create fails, the re-read
// finds the claim, the claim presents, and nothing is typed.
func TestWakePiBridgeClaimReadBackAfterDeadlinePresents(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	realCreate := piBridgeWithdrawCreate
	t.Cleanup(func() { piBridgeWithdrawCreate = realCreate })
	piBridgeWithdrawCreate = func(path string, data []byte, perm os.FileMode) (bool, error) {
		// The bridge's late claim lands first; the wake's create then
		// loses to the existing decision.
		attemptID := strings.TrimSuffix(filepath.Base(path), ".decision.json")
		claim, err := json.Marshal(wakePiBridgeDecision{Protocol: wakePiBridgeProtocol, Attempt: attemptID, Decision: "claimed"})
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(path, claim, perm); err != nil {
			return false, err
		}
		return realCreate(path, data, perm)
	}
	h.deliverPending()
	h.deliver()
	h.advance(3 * time.Second)
	h.deliver()

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the claim typed into the terminal: %q", got)
	}
	// The presentation advances the cohort's ladder and budget exactly as a
	// typed attempt does: phase retrying, next attempt on the 5s base.
	if h.cfg.doorbell.phase != wakeDoorbellRetrying {
		t.Fatalf("phase = %v, want retrying (presented on the ladder)", h.cfg.doorbell.phase)
	}
	if h.cfg.doorbell.attempts != 1 {
		t.Fatalf("attempts = %d, want the presentation to advance the cadence once", h.cfg.doorbell.attempts)
	}
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	decision, err := os.ReadFile(filepath.Join(dir, strings.TrimSuffix(h.publishedRequests()[0], ".json")+".decision.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(decision) == "" || !strings.Contains(string(decision), "claimed") {
		t.Fatalf("the wake rewrote the bridge's decision: %q", decision)
	}
}

// TestWakePiBridgeClaimThenLaterReminderFallsBackWithFullLine: a bridge
// claim presents the cohort; on a later reminder the bridge is gone, and
// the fallback write is the full fixed line, not a bare Enter — the claim
// alone never authorized submit-only.
func TestWakePiBridgeClaimThenLaterReminderFallsBackWithFullLine(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.presentViaBridge()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the claim typed into the terminal: %q", got)
	}

	// Later reminder: pi exited and the bridge is gone. The unresolved claim
	// is retired first; the next pass sees pi exited and uses the terminal
	// path with the full fixed line (never submit-only).
	h.live = nil
	h.ownerDead = true
	h.bridgeDecision = ""
	h.advance(10*time.Minute + 5*time.Second)
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the lost claim typed into the terminal itself: %q", got)
	}
	h.advance(11 * time.Second)
	h.deliver()
	if !h.fullLineTyped() {
		t.Fatalf("fallback wrote something other than the full fixed line then the submit: %q", h.typedChunks())
	}
}

// TestWakePiBridgeAcceptanceRecordsOnEmptyInboxTick: the claim's ledger
// record says presented, never accepted; the acceptance result is recorded
// on an ordinary wake tick with an empty inbox, with no delivery at all.
func TestWakePiBridgeAcceptanceRecordsOnEmptyInboxTick(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.presentViaBridge()

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the claim typed into the terminal: %q", got)
	}
	log := h.ledgerLog()
	if !strings.Contains(log, "presented by the pi bridge") {
		t.Fatalf("the ledger lost the presented record: %s", log)
	}
	if strings.Contains(log, "accepted") {
		t.Fatalf("a claim was labeled accepted at claim time: %s", log)
	}

	// The bridge publishes the acceptance result; the next ordinary tick
	// (maintain) records it with no mail and no delivery in between.
	h.advance(10 * time.Minute)
	attemptID := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	result := map[string]any{
		"protocol": wakePiBridgeProtocol,
		"accepted": true,
		"attempt":  attemptID,
		"at":       time.Now().UTC().Format(time.RFC3339),
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attemptID+".result.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.collectPiBridgeResults()
	log = h.ledgerLog()
	if !strings.Contains(log, "accepted by pi (message_start)") {
		t.Fatalf("the ledger lost the acceptance record: %s", log)
	}
}

// TestWakePiBridgeAcceptanceFollowsItsOwnCohort is the live-run regression:
// message A presents through the bridge; its acceptance result arrives; the
// next delivery is for a different message B. The acceptance is recorded
// under A's own ledger and never under B's, whatever B's delivery carries.
func TestWakePiBridgeAcceptanceFollowsItsOwnCohort(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.presentViaBridge()
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")

	// The bridge publishes A's acceptance result. No collection has run
	// yet; the next delivery is for a different message.
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	result := map[string]any{
		"protocol": wakePiBridgeProtocol,
		"accepted": true,
		"attempt":  attemptA,
		"at":       time.Now().UTC().Format(time.RFC3339),
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attemptA+".result.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Message B arrives: a new cohort, a new attempt.
	h.cfg.cohortIDs = []string{"m2"}
	files := wakeDoorbellTestFiles(h.t, "pending-b.md")
	h.cfg.doorbell.arm(files)
	h.presentViaBridge()
	attemptB := ""
	for _, name := range h.publishedRequests() {
		if id := strings.TrimSuffix(name, ".json"); id != attemptA {
			attemptB = id
		}
	}

	// A's ledger holds the presentation and the acceptance; B's ledger
	// holds nothing of A's attempt.
	aDetails := h.ledgerDetailsFor("m1")
	if len(aDetails) == 0 || !strings.Contains(strings.Join(aDetails, "\n"), "accepted by pi (message_start)") {
		t.Fatalf("A's ledger lost the acceptance: %q", aDetails)
	}
	for _, detail := range aDetails {
		if !strings.Contains(detail, attemptA) {
			t.Fatalf("A's ledger names another attempt: %q", detail)
		}
	}
	for _, detail := range h.ledgerDetailsFor("m2") {
		if strings.Contains(detail, attemptA) {
			t.Fatalf("B's ledger recorded A's acceptance: %q", detail)
		}
	}
	if !strings.Contains(strings.Join(h.ledgerDetailsFor("m2"), "\n"), attemptB) {
		t.Fatal("B's ledger lost its own presentation")
	}
}

// TestWakePiBridgeRefusedAttemptsArePruned: the wake retires its own
// proven-finished refused attempts, so the retained directory holds only
// the current ask.
func TestWakePiBridgeRefusedAttemptsArePruned(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.cfg.settings.inputMaxHold = 15 * time.Second
	h.bridgeDecision = "refused"
	h.deliverPending()
	h.deliver() // publish a1
	h.respond()
	h.advance(2 * time.Second)
	h.deliver() // read the refusal
	h.advance(2 * time.Second)
	h.deliver() // retire a1, publish a2
	// A published attempt is now request + cohort record: the cohort is
	// written at publish time so a result can never miss it.
	if got := h.doorbellDirFileCount(); got != 2 {
		t.Fatalf("doorbell dir holds %d files after the retired refusal, want a2's request plus its cohort record", got)
	}
	h.respond()
	h.advance(2 * time.Second)
	h.deliver() // read the refusal
	h.advance(2 * time.Second)
	h.deliver() // retire a2, publish a3
	if names := h.publishedRequests(); len(names) != 1 {
		t.Fatalf("published requests = %v, want one", names)
	}
	h.bridgeDecision = "claimed"
	h.respond()
	h.advance(2 * time.Second)
	h.deliver() // read the claim
	if got := h.doorbellDirFileCount(); got != 3 {
		t.Fatalf("doorbell dir holds %d files after the claim, want the claimed attempt's three (request, decision, cohort)", got)
	}
	if names := h.publishedRequests(); len(names) != 1 {
		t.Fatalf("published requests = %v, want one", names)
	}
}

// TestWakePiBridgePruneKeepsOutstandingGroups: only proven-finished groups
// are retired — a readable refused/failed/withdrawn decision, or a claim
// whose result the ledger recorded. An undecided request, an unreadable
// decision, and a claim whose result has not arrived stay, whatever their
// deadline says.
func TestWakePiBridgePruneKeepsOutstandingGroups(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	past := h.now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	writeGroup := func(t *testing.T, id string, decision string, rawDecision []byte, withResult bool) {
		t.Helper()
		req, err := json.Marshal(wakePiBridgeRequest{Protocol: wakePiBridgeProtocol, Op: "doorbell", Attempt: id, Deadline: past})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".json"), req, 0o600); err != nil {
			t.Fatal(err)
		}
		switch {
		case decision != "":
			payload, err := json.Marshal(wakePiBridgeDecision{Protocol: wakePiBridgeProtocol, Attempt: id, Decision: decision})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, id+".decision.json"), payload, 0o600); err != nil {
				t.Fatal(err)
			}
		case rawDecision != nil:
			if err := os.WriteFile(filepath.Join(dir, id+".decision.json"), rawDecision, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if decision == "claimed" {
			cohort, err := json.Marshal(wakePiBridgeCohort{Protocol: wakePiBridgeProtocol, Attempt: id, MessageIDs: []string{"m1"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, id+".cohort.json"), cohort, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if withResult {
			payload, err := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "accepted": true, "attempt": id})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, id+".result.json"), payload, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeGroup(t, "doorbell-withdrawn", "withdrawn", nil, false)
	writeGroup(t, "doorbell-refused", "refused", nil, false)
	writeGroup(t, "doorbell-garbage", "", []byte("{not json"), false)
	writeGroup(t, "doorbell-undecided", "", nil, false)
	writeGroup(t, "doorbell-claim-open", "claimed", nil, false)
	writeGroup(t, "doorbell-claim-done", "claimed", nil, true)

	seen := map[string]bool{"doorbell-claim-done.result.json": true}
	processed := map[string]bool{"doorbell-withdrawn": true, "doorbell-refused": true, "doorbell-claim-done": true}
	pruneWakePiBridgeAttempts(dir, seen, processed, nil, time.Now())

	for _, kept := range []string{"doorbell-garbage", "doorbell-undecided", "doorbell-claim-open"} {
		if _, err := os.Stat(filepath.Join(dir, kept+".json")); err != nil {
			t.Fatalf("an outstanding group was retired: %s", kept)
		}
	}
	for _, gone := range []string{"doorbell-withdrawn", "doorbell-refused", "doorbell-claim-done"} {
		if _, err := os.Stat(filepath.Join(dir, gone+".json")); err == nil {
			t.Fatalf("a proven-finished group was kept: %s", gone)
		}
	}
	if seen["doorbell-claim-done.result.json"] {
		t.Fatal("the tracking map kept an entry whose group was retired")
	}
}

// deliverEmpty runs one delivery pass with an empty inbox: the drain case,
// where the mail is gone before the wake's next tick.
func (h *wakePiBridgeHarness) deliverEmpty() {
	h.t.Helper()
	if err := deliverNewMessageNotification(h.cfg, peerWakeNotification("drained"), false, wakePendingMessages{}); err != nil {
		h.t.Fatalf("deliverNewMessageNotification (empty inbox): %v", err)
	}
}

func (h *wakePiBridgeHarness) writeBridgeResult(attemptID string, accepted bool) {
	h.t.Helper()
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	payload, err := json.Marshal(map[string]any{
		"protocol": wakePiBridgeProtocol,
		"accepted": accepted,
		"attempt":  attemptID,
		"at":       time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attemptID+".result.json"), payload, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *wakePiBridgeHarness) writeBridgeTurn(attemptID, phase string) {
	h.t.Helper()
	dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
	payload, err := json.Marshal(map[string]any{
		"protocol":   wakePiBridgeProtocol,
		"attempt":    attemptID,
		"phase":      phase,
		"generation": h.live.Generation,
		"pid":        h.live.PID,
		"updatedAt":  h.now.UTC().Format(time.RFC3339),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attemptID+".turn.json"), payload, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// TestWakePiBridgeResultBeatsClaimProcessingAfterDrain is the stock-pi live
// finding: pi claims and writes its acceptance result before the wake's
// next delivery tick, and a fast drain empties the inbox so no delivery
// tick ever processes the claim. The acceptance still lands in A's own
// ledger, attributed through the attempt's publish-time cohort record,
// and a later message's delivery never re-attributes it.
func TestWakePiBridgeResultBeatsClaimProcessingAfterDrain(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims, and its result arrives before the next tick
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)

	// The drain: the inbox empties, so no delivery tick observes the claim.
	h.deliverEmpty()
	h.cfg.collectPiBridgeResults()

	aDetails := strings.Join(h.ledgerDetailsFor("m1"), "\n")
	if !strings.Contains(aDetails, "presented by the pi bridge") {
		t.Fatalf("A's ledger lost the presented record: %q", aDetails)
	}
	if !strings.Contains(aDetails, "accepted by pi (message_start)") {
		t.Fatalf("A's ledger lost the acceptance after the drain: %q", aDetails)
	}
	presentedIdx, acceptedIdx := -1, -1
	for i, d := range h.ledgerDetailsFor("m1") {
		if presentedIdx < 0 && strings.Contains(d, "presented by the pi bridge") {
			presentedIdx = i
		}
		if acceptedIdx < 0 && strings.Contains(d, "accepted by pi (message_start)") {
			acceptedIdx = i
		}
	}
	if presentedIdx < 0 || acceptedIdx < 0 || presentedIdx > acceptedIdx {
		t.Fatalf("the ledger did not persist the presentation before the acceptance: %q", h.ledgerDetailsFor("m1"))
	}

	// The next delivery is a different message: A's acceptance is not
	// recorded again under anyone else's ledger.
	h.cfg.cohortIDs = []string{"m2"}
	files := wakeDoorbellTestFiles(h.t, "pending-b.md")
	h.cfg.doorbell.arm(files)
	h.deliver()
	h.cfg.collectPiBridgeResults()
	if got := strings.Count(h.ledgerLog(), "accepted by pi (message_start)"); got != 1 {
		t.Fatalf("the acceptance was recorded %d times, want once", got)
	}
}

// TestWakePiBridgeAcceptedTurnLeavingMailUnreadReturnsToCadence: a
// recorded acceptance is evidence for the busy rules, not a hold. When
// pi's turn ends without draining — the mail is still new and pi sits
// idle — the cohort's own cadence and caps own the reminders: asks resume
// on the ladder's backoff, each accepted presentation advances the
// unchanged-cohort budget, the budget parks the cohort at four, and the
// wake types nothing through every tick.
func TestWakePiBridgeAcceptedTurnLeavingMailUnreadReturnsToCadence(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims and accepts before the next tick
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)

	h.deliver() // the collector records the rows and advances the cadence once
	if got := strings.Count(h.ledgerLog(), "accepted by pi (message_start)"); got != 1 {
		t.Fatalf("the acceptance was recorded %d times, want once", got)
	}

	// Several ticks of the ladder: each accepted presentation advances the
	// budget, the backoff spaces the asks, and nothing ever types.
	asks, lastID := 0, ""
	for i := 0; i < 26; i++ {
		h.advance(2 * time.Second)
		h.deliver()
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("tick %d typed into the terminal: %q", i, got)
		}
		if names := h.publishedRequests(); len(names) == 1 {
			id := strings.TrimSuffix(names[0], ".json")
			if id != lastID {
				asks++
				lastID = id
				h.respond() // pi claims and accepts the re-ask before the next tick
				h.writeBridgeResult(id, true)
			}
		}
	}
	if asks != 3 {
		t.Fatalf("re-asks on the ladder = %d, want three (with the first ask: the budget of four)", asks)
	}
	if got := strings.Count(h.ledgerLog(), "accepted by pi (message_start)"); got != 4 {
		t.Fatalf("acceptances recorded = %d, want one per presented attempt", got)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatalf("phase = %v, want the budget to park the cohort", h.cfg.doorbell.phase)
	}
}

// TestWakePiBridgeClaimedAskHoldsThroughASlowTurn is the stock-pi live
// finding, in pi's real shape: pi claims AND accepts (message_start)
// before the next wake tick, attests its turn running, and only then
// spends the model turn. The attestation holds the busy terminal while it
// says running — even when a second message arrives mid-turn and the
// pending ids change, the failure that killed the id-keyed hold — and the
// unsent draft stays untouched until the turn attests its end and drains
// the mail once.
func TestWakePiBridgeClaimedAskHoldsThroughASlowTurn(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims AND accepts before the next tick
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)
	h.writeBridgeTurn(attemptA, "running")

	h.deliver() // the collector records the rows and advances the cohort's cadence
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("an accepted turn got the terminal typed: %q", got)
	}
	if got := strings.Count(h.ledgerLog(), "accepted by pi (message_start)"); got != 1 {
		t.Fatalf("the acceptance was recorded %d times, want once", got)
	}

	// The turn runs. A second message arrives mid-turn, so the pending ids
	// grow past the accepted attempt's own ids; the attestation, not an id
	// key, is what holds. The ladder's base delays the next ask past the
	// 2s decision recheck.
	h.bridgeDecision = "refused"
	h.advance(2 * time.Second)
	h.deliver()
	if got := h.publishedRequests(); len(got) != 0 {
		t.Fatalf("the wake re-asked before the ladder's base: %v", got)
	}
	// The second physical message lands mid-turn; the addition pulls the
	// ladder forward and the next ask covers the grown cohort.
	h.pending = wakeDoorbellTestFiles(h.t, "pending.md", "second.md")
	h.cfg.cohortIDs = []string{"m1", "second"}
	h.advance(3 * time.Second)
	h.deliver() // publish B
	if got := len(h.publishedRequests()); got != 1 {
		t.Fatalf("asks on disk %v, want the ladder-paced re-ask", got)
	}
	h.respond() // pi refuses: its turn still runs
	h.advance(2 * time.Second)
	h.deliver() // the refusal reconciles; the running attestation holds
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("a refusal pasted over an accepted turn: %q", got)
	}

	// Well past input_max_hold: the hold persists while pi attests the
	// turn running, and the wake keeps asking instead of typing.
	h.advance(20 * time.Second)
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the terminal pasted over the accepted turn: %q", got)
	}

	// 03wb: Pi kept running but missed the next ask's deadline. The wake
	// withdrew it and pasted into the occupied composer.
	asks := h.publishedRequests()
	if len(asks) != 1 {
		t.Fatalf("asks before unanswered deadline = %v, want one", asks)
	}
	unanswered := strings.TrimSuffix(asks[0], ".json")
	ledger := h.ledgerLog()
	h.cfg.settings.inputMaxHold = 6 * time.Second
	// R2: the first withdrawal logs the hold once and presents one attention
	// notice on the shared heldNotice ladder; repeated withdrawals inside the
	// 30s attention period emit neither duplicate hold logs nor duplicate notices.
	const holdLine = "pi bridge uncertain; doorbell held, nothing typed"
	for i, want := range []struct{ hold, attention int }{{1, 1}, {0, 0}, {0, 0}} {
		if i > 0 {
			h.advance(3 * time.Second)
			h.deliver() // publish another ask for the same held turn
		}
		h.advance(3 * time.Second)
		output := captureWakeStderr(t, func() {
			pending := wakePendingMessages{eligible: h.pending, physical: h.pending}
			if err := deliverWithNotificationLedger(h.cfg, h.cfg.cohortIDs, peerWakeNotification("waiting mail"), false, pending); err != nil {
				t.Fatal(err)
			}
		})
		if got := h.typedChunks(); len(got) != 0 || h.ledgerLog() != ledger {
			t.Fatalf("unanswered ask changed the ledger or typed into the accepted turn: %q", got)
		}
		if strings.Count(output, holdLine) != want.hold || strings.Count(output, "waiting mail") != want.attention {
			t.Fatalf("withdrawal %d: output %q, want %d hold and %d attention notices", i+1, output, want.hold, want.attention)
		}
		if i == 0 {
			dir := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell")
			if decision, _ := readWakePiBridgeDecision(dir, unanswered); decision != "withdrawn" {
				t.Fatalf("unanswered ask decision = %q, want withdrawn", decision)
			}
		}
	}

	h.writeBridgeTurn(attemptA, "ended")
	h.advance(3 * time.Second)
	h.deliver()
	asks = h.publishedRequests()
	if len(asks) != 1 {
		t.Fatalf("asks after the turn ended = %v, want one", asks)
	}
	h.bridgeDecision = "claimed"
	h.respond()
	h.writeBridgeResult(strings.TrimSuffix(asks[0], ".json"), true)
	h.deliver()
	if got := strings.Count(strings.Join(h.ledgerDetailsFor("second"), "\n"), "accepted by pi (message_start)"); got != 1 {
		t.Fatalf("second message has %d accepted deliveries, want one", got)
	}
	h.deliverEmpty()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the doorbell typed during the turn: %q", got)
	}
}

// TestWakePiBridgeEndedTurnFollowsTheRatifiedBusyBound: once pi attests
// the doorbell's turn ended, the running-turn exception is spent. A later
// busy turn that has nothing to do with the doorbell — the user's own
// work, with the message still unread — follows the configured
// input_max_hold and the terminal fallback runs, exactly as without any
// acceptance.
// TestWakePiBridgeEndedTurnStillNeverTypesIntoLiveBridge (hgwz R1/R2): once
// pi attests the doorbell's turn ended, a later busy refusal on a live bridge
// still holds via R2 and never falls back to terminal typing.
func TestWakePiBridgeEndedTurnStillNeverTypesIntoLiveBridge(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.cfg.settings.inputMaxHold = 15 * time.Second
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims and accepts
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)
	h.writeBridgeTurn(attemptA, "running")
	h.deliver() // rows recorded, cadence advanced

	// The doorbell's turn ends without draining; pi starts unrelated work and
	// refuses every re-ask. Even past input_max_hold, nothing is typed.
	h.writeBridgeTurn(attemptA, "ended")
	h.bridgeDecision = "refused"
	h.advance(5 * time.Second)
	h.deliver()
	h.respond()
	h.advance(2 * time.Second)
	h.deliver()
	h.advance(20 * time.Second)
	h.deliver()
	h.respond()
	h.advance(2 * time.Second)
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("ended turn + busy live bridge typed into terminal: %q", got)
	}
}

// TestWakePiBridgeTurnFileRetirement: an ended attestation, and a running
// one stale past the ask hold, go with their group's retirement; a fresh
// running attestation outlives the group because the busy hold still
// reads it after the group's other files are spent.
func TestWakePiBridgeTurnFileRetirement(t *testing.T) {
	dir := t.TempDir()
	ended := time.Now().Add(-time.Hour)
	running := time.Now()
	writeTurn := func(id string, phase string, at time.Time) {
		payload, err := json.Marshal(map[string]any{
			"protocol":   wakePiBridgeProtocol,
			"attempt":    id,
			"phase":      phase,
			"generation": "gen-1",
			"pid":        4242,
			"updatedAt":  at.UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".turn.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTurn("doorbell-a", "ended", ended)
	writeTurn("doorbell-b", "running", running)
	writeTurn("doorbell-c", "running", ended)
	pruneWakePiBridgeAttempts(dir, nil, nil, nil, time.Now())

	if _, err := os.Stat(filepath.Join(dir, "doorbell-a.turn.json")); !os.IsNotExist(err) {
		t.Fatal("an ended attestation outlived its group")
	}
	if _, err := os.Stat(filepath.Join(dir, "doorbell-b.turn.json")); err != nil {
		t.Fatal("a fresh running attestation was retired with its group")
	}
	if _, err := os.Stat(filepath.Join(dir, "doorbell-c.turn.json")); !os.IsNotExist(err) {
		t.Fatal("a stale running attestation outlived its group")
	}
}

// TestWakePiBridgeForeignTurnRecordDoesNotHoldRunningTurn: a running
// attestation that names an older generation is ignored by piBridgeTurnHoldsBusy,
// while the replacement live bridge still holds by R2 instead of typing.
func TestWakePiBridgeForeignTurnRecordDoesNotHoldRunningTurn(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims and accepts
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)
	h.writeBridgeTurn(attemptA, "running")
	h.deliver() // rows recorded, cadence advanced

	// A replacement generation serves the same seat and refuses busy: the
	// old generation's turn record does not match, so it enters R2 hold (not
	// silent running-turn hold), and still types nothing into the live bridge.
	h.live.Generation = "gen-2"
	h.bridgeDecision = "refused"
	h.advance(5 * time.Second)
	h.deliver() // publish B
	h.respond() // replacement refuses
	h.advance(2 * time.Second)
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("replacement live bridge typed into terminal: %q", got)
	}
	if !h.cfg.piBridgeHoldActive {
		t.Fatal("expected R2 hold active when foreign-generation turn attestation no longer matches")
	}
}

// TestWakePiBridgeStaleLivenessReleasesTheClaim: a claim whose bridge goes
// away holds through heartbeat noise, then retires the dead claim group. While
// pi is alive it stays in an R2 hold; once pi exits, the terminal path owns
// the full fixed line.
func TestWakePiBridgeStaleLivenessReleasesTheClaim(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims
	h.deliver() // presented

	h.advance(5 * time.Second) // the ladder's base: the held claim is read again
	h.live = &wakePiBridgeLiveness{PID: 4242, Generation: "gen-1", Surface: "tui", Doorbell: true, State: piBridgeLivenessStale, Age: 6 * time.Second}
	h.deliver() // one stale read is heartbeat noise: hold
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("a single stale heartbeat typed the terminal: %q", got)
	}

	h.advance(11 * time.Second)
	h.live.Age = 17 * time.Second
	h.deliver() // staleness persisted: dead claim retires, stays held while pi alive
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("the retired claim typed into the terminal while pi alive: %q", got)
	}
	if got := h.doorbellDirFileCount(); got != 0 {
		t.Fatalf("the dead claim's group was not retired: %d files remain", got)
	}

	// Next pass with pi still alive: still held by R2 (zero terminal writes).
	h.advance(11 * time.Second)
	h.live.Age = 28 * time.Second
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("stale bridge with live pi typed into terminal: %q", got)
	}

	// Once pi exits, the next pass uses the terminal path with the full line.
	h.ownerDead = true
	h.advance(5 * time.Second)
	h.deliver()
	if !h.fullLineTyped() {
		t.Fatalf("exited pi did not fall back with full line: %q", h.typedChunks())
	}
}

// TestWakePiBridgeStopsReaskingAfterRepeatedFailedDoorbells: doorbell turns
// that start and then die without draining the mail re-arm the ask ladder
// forever. The wake counts one failure per ended turn (and per dropped
// accepted:false claim) over the still-unread cohort, keyed by the
// attempt's own cohort record, and the collector counts it while the
// evidence is still on disk. After three consecutive failures the wake
// publishes nothing for that cohort and types the full fixed doorbell line
// once as the operator signal, then holds quietly; a drain that empties the
// cohort resets the count. The signal survives a parked plan and is spent
// only by a confirmed terminal write.
func TestWakePiBridgeStopsReaskingAfterRepeatedFailedDoorbells(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims and accepts
	attempt := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attempt, true)
	h.writeBridgeTurn(attempt, "ended")
	h.advance(5 * time.Second)
	h.deliver() // the collector records the row and counts the ended turn

	// Two more failed turns: each re-ask is claimed, accepted, and ends
	// without a drain. The collector counts each while the evidence lives.
	for i := 0; i < 2; i++ {
		h.bridgeDecision = "claimed"
		h.advance(20 * time.Second)
		h.deliver() // publish the re-ask past the cohort's retry backoff
		h.respond()
		a := strings.TrimSuffix(h.publishedRequests()[0], ".json")
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, "ended")
		h.advance(5 * time.Second)
		h.deliver()
		if got := h.cfg.piBridgeFailures; got != i+2 {
			t.Fatalf("cycle %d: failures = %d, want %d", i+2, got, i+2)
		}
	}

	// At the budget the next pass takes the terminal path once: the full
	// fixed doorbell line is typed, and no new ask is published for the
	// spent cohort.
	h.advance(30 * time.Second)
	h.deliver()
	if asks := h.publishedRequests(); len(asks) != 0 {
		t.Fatalf("asks after the budget = %v, want no new ask for the spent cohort", asks)
	}
	if !h.fullLineTyped() {
		t.Fatalf("the terminal signal did not type the full fixed line: %q", h.typedChunks())
	}
	if !h.cfg.piBridgeFailed {
		t.Fatal("a confirmed terminal write did not spend the failure signal")
	}

	// Every later pass holds quietly: no typing, no new ask.
	for i := 0; i < 5; i++ {
		h.advance(30 * time.Second)
		h.deliver()
		if got := h.publishedRequests(); len(got) != 0 {
			t.Fatalf("pass %d re-asked the spent cohort: %v", i+1, got)
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("pass %d typed after the one terminal signal: %q", i+1, got)
		}
	}

	// Two failures then a drain: the count resets and the next cohort asks
	// again from zero.
	h2 := newWakePiBridgeHarness(t)
	h2.capableBridge()
	h2.bridgeDecision = "claimed"
	h2.deliverPending()
	h2.deliver()
	h2.respond()
	a := strings.TrimSuffix(h2.publishedRequests()[0], ".json")
	h2.writeBridgeResult(a, true)
	h2.writeBridgeTurn(a, "ended")
	h2.advance(5 * time.Second)
	h2.deliver()
	h2.bridgeDecision = "claimed"
	h2.advance(20 * time.Second)
	h2.deliver()
	h2.respond()
	a = strings.TrimSuffix(h2.publishedRequests()[0], ".json")
	h2.writeBridgeResult(a, true)
	h2.writeBridgeTurn(a, "ended")
	h2.advance(5 * time.Second)
	h2.deliver()
	if got := h2.cfg.piBridgeFailures; got != 2 {
		t.Fatalf("failures after two ended turns = %d, want 2", got)
	}
	h2.pending = wakeDoorbellTestFiles(h2.t, "fresh.md")
	h2.cfg.cohortIDs = []string{"fresh"}
	h2.deliver()
	if got := h2.cfg.piBridgeFailures; got != 0 {
		t.Fatalf("failures after the drain = %d, want 0", got)
	}
	if got := len(h2.publishedRequests()); got != 1 {
		t.Fatalf("asks after the drain = %v, want a fresh ask for the new cohort", h2.publishedRequests())
	}
}

// TestWakePiBridgeCountsASlowEndedTurn: the accepted result is recorded,
// maintenance ticks spend the attempt group while the turn attestation still
// says running, and the turn ends later. The count reads the ended
// attestation that outlives the group, so a turn longer than one collection
// interval still counts against its cohort.
func TestWakePiBridgeCountsASlowEndedTurn(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver()
	h.respond()
	attempt := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attempt, true)
	h.writeBridgeTurn(attempt, "running")
	h.advance(5 * time.Second)
	h.deliver()
	for i := 0; i < 7; i++ { // maintenance ticks: the group is spent, the turn goes stale
		h.advance(5 * time.Second)
		h.cfg.collectPiBridgeResults()
	}
	if got := h.publishedRequests(); len(got) != 0 {
		t.Fatalf("slow turn kept its group past the cadence: %v", got)
	}
	h.writeBridgeTurn(attempt, "ended")
	h.advance(5 * time.Second)
	h.deliver()
	if got := h.cfg.piBridgeFailures; got != 1 {
		t.Fatalf("failures after the slow ended turn = %d, want 1", got)
	}
}
