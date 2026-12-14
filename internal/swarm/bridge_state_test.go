package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

func startBridgeForTest(t *testing.T, cfg BridgeConfig, completed <-chan struct{}) (chan struct{}, chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	refresh := &settleEventRefresher{bridgeRefresher: newBridgeRefresher(cfg), ready: ready, completed: completed, cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- runBridge(ctx, cfg, refresh) }()
	return ready, done, cancel
}

func waitBridgeReady(t *testing.T, ready chan struct{}, done chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("bridge stopped before startup completed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("bridge startup did not complete within 5s")
	}
}

func stopBridgeForTest(t *testing.T, done chan error, cancel context.CancelFunc) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("bridge stop = %v, want context cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not stop within 5s")
	}
}

func baselineBridgeForTest(t *testing.T, cfg BridgeConfig) {
	t.Helper()
	store, _, _, resume, err := openBridgeState(cfg)
	if err != nil || resume {
		t.Fatalf("first state open: resume = %v, err = %v", resume, err)
	}
	states, deps, err := initialScan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.save(states, deps)
	if store.dirty {
		t.Fatalf("baseline did not save: %s", store.path)
	}
}

func resumeBridgeForTest(t *testing.T, cfg BridgeConfig) {
	t.Helper()
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("resume state open: resume = %v, err = %v", resume, err)
	}
	cfg.state = store
	processPollEvents(cfg, states, deps)
	processPollEvents(cfg, states, deps)
}

func bridgeMessagesForTest(t *testing.T, root, handle string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "agents", handle, "inbox", "new"))
	if err != nil {
		t.Fatal(err)
	}
	messages := make([]string, 0, len(entries))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(root, "agents", handle, "inbox", "new", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, string(data))
	}
	return messages
}

func clearBridgeSessionPinForTest(t *testing.T) {
	t.Helper()
	for _, key := range []string{sessionpin.EnvRoot, sessionpin.EnvBaseRoot, sessionpin.EnvSession, sessionpin.EnvRootID, sessionpin.EnvBaseRootID} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func stderrForTest(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = old; _ = read.Close(); _ = write.Close() }()
	fn()
	os.Stderr = old
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBridgeRestartDeliversCompletionDuringDowntime(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "downtime completion", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: 5 * time.Millisecond}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}
	completed := make(chan struct{})
	close(completed)
	_, done, _ = startBridgeForTest(t, cfg, completed)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("restart = %v, want stop after catch-up", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not deliver its downtime completion within 5s")
	}
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") || !strings.Contains(messages[0], `"ci_status": "green"`) {
		t.Fatalf("restart messages = %q, want one completion with evidence", messages)
	}
	_, done, _ = startBridgeForTest(t, cfg, completed)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("third start = %v, want stop after unchanged catch-up", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("third start did not finish its unchanged catch-up within 5s")
	}
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 1 {
		t.Fatalf("unchanged third start replayed notices: %q", messages)
	}
}

// PR #2463: a failed replayed delivery stays pending across recovery and restart.
func TestBridgeFailedDeliveryRecoversWithoutReplay(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "delivery recovery", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	baselineBridgeForTest(t, cfg)
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv(sessionpin.EnvBaseRoot, t.TempDir())
	t.Setenv(sessionpin.EnvSession, "outside")
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("load baseline: resume = %v, err = %v", resume, err)
	}
	cfg.state = store
	failureLog := stderrForTest(t, func() { processPollEvents(cfg, states, deps) })
	if strings.Count(failureLog, "delivery error") != 1 {
		t.Fatalf("first failed delivery logged %q, want one error", failureLog)
	}
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("refused delivery produced messages: %q", messages)
	}
	unchangedTime := time.Unix(1, 0)
	if err := os.Chtimes(store.path, unchangedTime, unchangedTime); err != nil {
		t.Fatal(err)
	}
	retryLog := stderrForTest(t, func() {
		for range 20 {
			processPollEvents(cfg, states, deps)
		}
	})
	if strings.Contains(retryLog, "delivery error") {
		t.Fatalf("unchanged pending retries logged new errors: %q", retryLog)
	}
	info, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(unchangedTime) {
		t.Fatalf("unchanged pending retries rewrote state at %v", info.ModTime())
	}

	clearBridgeSessionPinForTest(t)
	store, states, deps, resume, err = openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("reload after failed delivery: resume = %v, err = %v", resume, err)
	}
	cfg.state = store
	recoveryLog := stderrForTest(t, func() { processPollEvents(cfg, states, deps) })
	if strings.Count(recoveryLog, "delivery recovered") != 1 {
		t.Fatalf("recovery logged %q, want one recovery line", recoveryLog)
	}
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") || !strings.Contains(messages[0], `"ci_status": "green"`) {
		t.Fatalf("recovered messages = %q, want one completion with evidence", messages)
	}

	resumeBridgeForTest(t, cfg)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 1 {
		t.Fatalf("restart replayed the recovered notice: %q", messages)
	}
}

func TestBridgePendingBoundDropsOldestAndSummarizesOnce(t *testing.T) {
	_, _ = setupTasksDir(t, t.Name())
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	clearBridgeSessionPinForTest(t)
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1005 {
		store.pending = append(store.pending, BridgeEvent{
			Type: "task_updated", TaskID: fmt.Sprintf("task-%04d", i), Title: "pending", Status: TaskStatusInProgress,
		})
	}
	store.save(map[string]string{}, map[string]bool{})
	if len(store.pending) != 1000 || store.dropped != 5 {
		t.Fatalf("pending = %d, dropped = %d; want exactly 1000 and 5", len(store.pending), store.dropped)
	}
	info, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 2<<20 {
		t.Fatalf("state file = %d bytes, want under 2 MiB", info.Size())
	}
	if first := store.pending[0].TaskID; first != "task-0005" {
		t.Fatalf("first retained event = %s, want task-0005 after oldest-first drops", first)
	}
	// The cap and file-size checks above cover the full queue. Deliver one
	// retained row here so this recovery test does not fsync 1000 messages.
	store.pending = store.pending[:1]
	store.save(map[string]string{}, map[string]bool{})

	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume || store.dropped != 5 || len(store.pending) != 1 {
		t.Fatalf("reload pending bound: resume = %v, dropped = %d, pending = %d, err = %v", resume, store.dropped, len(store.pending), err)
	}
	t.Setenv(sessionpin.EnvBaseRoot, t.TempDir())
	t.Setenv(sessionpin.EnvSession, "outside")
	cfg.state = store
	processPollEvents(cfg, states, deps)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("failed summary delivery produced messages: %q", messages)
	}

	if store.dropped != 5 {
		t.Fatalf("failed summary cleared the drop count: %d", store.dropped)
	}
	clearBridgeSessionPinForTest(t)
	processPollEvents(cfg, states, deps)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 2 {
		t.Fatalf("recovered messages = %d, want one retained notice and one summary", len(messages))
	}
	const wantSummary = "5 task notices were dropped while delivery was failing: check the task list"
	summaries := 0
	for _, message := range messages {
		if strings.Contains(message, "bridge_notices_dropped") {
			summaries++
			if !strings.Contains(message, wantSummary) {
				t.Errorf("summary does not contain %q", wantSummary)
			}
		}
	}
	if summaries != 1 {
		t.Fatalf("drop summaries = %d, want one", summaries)
	}
	resumeBridgeForTest(t, cfg)
	if after := bridgeMessagesForTest(t, root, "codex"); len(after) != len(messages) {
		t.Fatalf("restart added notices: before = %d, after = %d", len(messages), len(after))
	}
}

func TestBridgePendingByteBudgetDropsOnlyOldestOverflow(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		store.pending = append(store.pending, BridgeEvent{
			Type: "task_updated", TaskID: fmt.Sprintf("task-%04d", i), Title: "pending", Status: TaskStatusInProgress,
			Evidence: map[string]any{"payload": strings.Repeat("x", 1950)},
		})
	}
	store.save(map[string]string{}, map[string]bool{})
	if store.dropped >= 100 {
		t.Fatalf("byte budget dropped %d events, want fewer than 100", store.dropped)
	}
	if len(store.pending)+store.dropped != 1000 {
		t.Fatalf("pending = %d, dropped = %d; want 1000 total", len(store.pending), store.dropped)
	}
	if first := store.pending[0].TaskID; first != fmt.Sprintf("task-%04d", store.dropped) {
		t.Fatalf("first retained event = %s after %d drops", first, store.dropped)
	}
	info, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 2<<20 {
		t.Fatalf("state file = %d bytes, want under 2 MiB", info.Size())
	}
}

func TestBridgePendingByteBudgetDropsOversizedNewestEvent(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 999 {
		store.pending = append(store.pending, BridgeEvent{Type: "task_updated", TaskID: fmt.Sprintf("task-%04d", i), Title: "small", Status: TaskStatusInProgress})
	}
	store.pending = append(store.pending, BridgeEvent{
		Type: "task_updated", TaskID: "huge", Title: "oversized", Status: TaskStatusInProgress,
		Evidence: map[string]any{"payload": strings.Repeat("x", 3<<20)},
	})
	store.save(map[string]string{}, map[string]bool{})
	if len(store.pending) != 999 || store.dropped != 1 || store.pending[0].TaskID != "task-0000" || store.pending[998].TaskID != "task-0998" {
		t.Fatalf("pending = %d, dropped = %d; want 999 small events and only the oversized event dropped", len(store.pending), store.dropped)
	}
}

func TestBridgePendingByteBudgetLargeBaselineStaysLinear(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	baselines := make(map[string]string, 60000)
	for i := range 60000 {
		baselines[fmt.Sprintf("task-%05d", i)] = TaskStatusInProgress + ":codex01"
	}
	pending := make([]BridgeEvent, 1000)
	for i := range pending {
		pending[i] = BridgeEvent{Type: "task_updated", TaskID: fmt.Sprintf("task-%04d", i), Title: "small", Status: TaskStatusInProgress}
	}
	allocations := testing.AllocsPerRun(1, func() {
		store.pending = append([]BridgeEvent(nil), pending...)
		store.dropped = 0
		store.save(baselines, map[string]bool{})
	})
	if allocations > 250000 {
		t.Fatalf("large baseline save used %.0f allocations, want at most 250000", allocations)
	}
	if len(store.pending) != 1000 || store.dropped != 0 {
		t.Fatalf("pending = %d, dropped = %d; want the independent pending budget to keep all 1000", len(store.pending), store.dropped)
	}
}

// PR #2463 review: a 3 MiB baseline does not consume the independent pending budget.
func TestBridgeLargeBaselineKeepsSmallPending(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]string{"one": TaskStatusInProgress + ":" + strings.Repeat("x", 3<<20)}
	store.pending = []BridgeEvent{{Type: "task_completed", TaskID: "one", Title: "small completion", Status: TaskStatusCompleted}}
	store.save(baseline, map[string]bool{})
	if store.dirty {
		t.Fatal("combined checkpoint within 4 MiB did not save")
	}
	reopened, _, _, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("reload large baseline: resume = %v, err = %v", resume, err)
	}
	if len(reopened.pending) != 1 || reopened.dropped != 0 || reopened.pending[0].TaskID != "one" {
		t.Fatalf("reloaded pending = %#v, dropped = %d; want one small completion and no drops", reopened.pending, reopened.dropped)
	}
}

// PR #2463 review: the combined budget trims old pending events instead of stalling saves.
func TestBridgeLargeBaselineTrimsPendingToCombinedBudget(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.save(map[string]string{"one": "small"}, map[string]bool{})
	before, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]string{"one": TaskStatusInProgress + ":" + strings.Repeat("x", 3<<20)}
	for _, id := range []string{"old", "middle", "new"} {
		store.pending = append(store.pending, BridgeEvent{
			Type: "task_completed", TaskID: id, Status: TaskStatusCompleted,
			Evidence: map[string]any{"payload": strings.Repeat("x", 500<<10)},
		})
	}
	store.save(baseline, map[string]bool{})
	if store.dirty {
		t.Fatal("combined checkpoint within 4 MiB was refused")
	}
	after, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) == string(before) {
		t.Fatal("combined-budget save did not replace the old checkpoint")
	}
	reopened, _, _, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("reload combined checkpoint: resume = %v, err = %v", resume, err)
	}
	if len(reopened.pending) != 2 || reopened.dropped != 1 || reopened.pending[0].TaskID != "middle" || reopened.pending[1].TaskID != "new" {
		t.Fatalf("reloaded pending = %#v, dropped = %d; want middle,new and one drop", reopened.pending, reopened.dropped)
	}
}

// PR #2463 review: the final checkpoint, not only pending events, obeys the read cap.
func TestBridgeOversizedBaselinePreservesPreviousCheckpoint(t *testing.T) {
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.save(map[string]string{"one": TaskStatusInProgress + ":codex"}, map[string]bool{})
	if store.dirty {
		t.Fatal("small baseline did not save")
	}
	before, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]string{"one": TaskStatusInProgress + ":" + strings.Repeat("x", maxBridgeStateBytes)}
	store.pending = []BridgeEvent{{Type: "task_completed", TaskID: "one", Status: TaskStatusCompleted}}
	log := stderrForTest(t, func() { store.save(baseline, map[string]bool{}) })
	if !strings.Contains(log, "over the 4194304-byte limit; old checkpoint preserved") {
		t.Fatalf("oversized save log = %q, want the limit and preservation reason", log)
	}
	if !store.dirty {
		t.Fatal("oversized baseline reported a successful save")
	}
	after, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("oversized baseline replaced the previous readable checkpoint")
	}
	if len(store.pending) != 1 || store.dropped != 0 {
		t.Fatalf("unsavable baseline lost bounded pending state: pending = %d, dropped = %d", len(store.pending), store.dropped)
	}
}

// PR #2463 review: an unwritable checkpoint does not disable the in-memory cap.
func TestBridgePendingCapSurvivesUnwritableStorage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only directory semantics are Unix-specific")
	}
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Dir(store.path)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })
	store, _, _, resume, err := openBridgeState(cfg)
	if err != nil || resume {
		t.Fatalf("open unpreserved state: resume = %v, err = %v", resume, err)
	}
	if store.writable {
		t.Fatal("read-only preserve failure left state writes enabled")
	}
	store.pending = nil
	for index := range maxPendingEvents + 5 {
		store.pending = append(store.pending, BridgeEvent{Type: "task_updated", TaskID: fmt.Sprintf("task-%04d", index)})
	}
	store.save(map[string]string{}, map[string]bool{})
	if len(store.pending) != maxPendingEvents || store.dropped != 5 || store.pending[0].TaskID != "task-0005" {
		t.Fatalf("unwritable save: pending = %d, dropped = %d, first = %q; want 1000, 5, task-0005", len(store.pending), store.dropped, store.pending[0].TaskID)
	}
}

func TestBridgeResetNoticeRetriesAfterDeliveryFailure(t *testing.T) {
	_, _ = setupTasksDir(t, t.Name())
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionpin.EnvBaseRoot, t.TempDir())
	t.Setenv(sessionpin.EnvSession, "outside")
	store, _, _, resume, err := openBridgeState(cfg)
	if err != nil || resume {
		t.Fatalf("open corrupt state: resume = %v, err = %v", resume, err)
	}
	states, deps, err := initialScan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.save(states, deps)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("refused reset delivery produced messages: %q", messages)
	}

	clearBridgeSessionPinForTest(t)
	store, states, deps, resume, err = openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("reload reset state: resume = %v, err = %v", resume, err)
	}
	cfg.state = store
	processPollEvents(cfg, states, deps)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "bridge_state_reset") {
		t.Fatalf("recovered reset messages = %q, want one reset notice", messages)
	}
	resumeBridgeForTest(t, cfg)
	if after := bridgeMessagesForTest(t, root, "codex"); len(after) != 1 {
		t.Fatalf("restart replayed reset notice: %q", after)
	}
}

// PR #2463: a crash after delivery and a failed save must not reset the baseline.
func TestBridgeUnreadableCheckpointFailsStartupAfterDelivery(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "crash recovery", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	clearBridgeSessionPinForTest(t)
	baselineBridgeForTest(t, cfg)
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("load baseline: resume = %v, err = %v", resume, err)
	}
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.path, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.state = store
	processPollEvents(cfg, states, deps)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") {
		t.Fatalf("delivered messages = %q, want the original completion", messages)
	}

	reopened, _, _, resume, err := openBridgeState(cfg)
	if err == nil || resume || reopened != nil {
		t.Fatalf("unreadable state reopened: store = %v, resume = %v, err = %v; want a fail-closed error", reopened, resume, err)
	}
	if !strings.Contains(err.Error(), store.path) || !strings.Contains(err.Error(), "move it away to reset the bridge baseline") {
		t.Fatalf("unreadable state error lacks the path and reset hint: %v", err)
	}
	if after := bridgeMessagesForTest(t, root, "codex"); len(after) != 1 || after[0] != messages[0] {
		t.Fatalf("crash recovery changed delivered evidence: before = %q, after = %q", messages, after)
	}
}

// PR #2463 review: a readable old checkpoint documents the best-effort replay boundary.
func TestBridgeReadableOldCheckpointReplaysCompletion(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "readable old checkpoint", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	baselineBridgeForTest(t, cfg)
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("load baseline: resume = %v, err = %v", resume, err)
	}
	oldCheckpoint, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteTask(t.Name(), "one", "codex", "", nil); err != nil {
		t.Fatal(err)
	}
	cfg.state = store
	processPollEvents(cfg, states, deps)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 1 {
		t.Fatalf("initial delivery = %q, want one completion", messages)
	}
	if err := os.WriteFile(store.path, oldCheckpoint, 0o600); err != nil {
		t.Fatal(err)
	}
	resumeBridgeForTest(t, cfg)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 2 {
		t.Fatalf("restart from readable old checkpoint = %d messages, want the documented duplicate", len(messages))
	}
	for _, message := range messages {
		if !strings.Contains(message, "task_completed") {
			t.Fatalf("replayed message = %q, want two completions", message)
		}
	}
}

func TestBridgeResumeDeliversChangedStatesOnlyOnce(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTasksJSON(t, tasks, []map[string]any{
		{"id": "assign", "title": "assignment", "status": TaskStatusPending},
		{"id": "fail", "title": "failure", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "block", "title": "blocked", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "dep", "title": "dependency", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "unblock", "title": "dependent", "status": TaskStatusPending, "depends_on": []any{"dep"}},
	})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	baselineBridgeForTest(t, cfg)
	writeTasksJSON(t, tasks, []map[string]any{
		{"id": "assign", "title": "assignment", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "fail", "title": "failure", "status": TaskStatusFailed, "assigned_to": "codex", "failure_reason": "tests are red"},
		{"id": "block", "title": "blocked", "status": TaskStatusBlocked, "assigned_to": "codex", "block_reason": "waiting on API"},
		{"id": "dep", "title": "dependency", "status": TaskStatusCompleted, "assigned_to": "codex"},
		{"id": "unblock", "title": "dependent", "status": TaskStatusPending, "depends_on": []any{"dep"}},
	})
	resumeBridgeForTest(t, cfg)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 5 {
		t.Fatalf("resume delivered %d messages, want five changed states: %q", len(messages), messages)
	}
	joined := strings.Join(messages, "\n")
	for _, want := range []string{"task_assigned", "task_failed", "tests are red", "task_blocked", "waiting on API", "task_completed", "task_unblocked"} {
		if !strings.Contains(joined, want) {
			t.Errorf("resume messages do not contain %q: %q", want, joined)
		}
	}
}

func TestBridgeIdentityIncludesTaskList(t *testing.T) {
	team := "bridge-task-list-identity"
	_, firstTasks := setupTasksDir(t, team)
	writeTasksJSON(t, firstTasks, nil)
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: team, AgentHandle: "codex", AMQRoot: root}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	baselineBridgeForTest(t, cfg)
	firstStore, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	secondHome := t.TempDir()
	t.Setenv("HOME", secondHome)
	secondTasks := filepath.Join(secondHome, claudeConfigDir, tasksSubdir, team)
	if err := os.MkdirAll(secondTasks, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTasksJSON(t, secondTasks, []map[string]any{
		{"id": "one", "title": "one", "status": TaskStatusPending},
		{"id": "two", "title": "two", "status": TaskStatusPending},
		{"id": "three", "title": "three", "status": TaskStatusPending},
		{"id": "four", "title": "four", "status": TaskStatusPending},
	})
	secondStore, _, _, resume, err := openBridgeState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if resume || firstStore.path == secondStore.path {
		t.Fatalf("different task list resumed the old snapshot: first = %s, second = %s", firstStore.path, secondStore.path)
	}
	baselineBridgeForTest(t, cfg)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("different task list emitted historical additions: %q", messages)
	}
}

func TestBridgeFirstRunDoesNotDeliverHistory(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("first run delivered historical backlog: %q", messages)
	}
}

func TestBridgeOversizedStateResetsAndRuns(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
	clearBridgeSessionPinForTest(t)
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, make([]byte, 4<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "bridge_state_reset") || strings.Contains(messages[0], "task_completed") {
		t.Fatalf("oversized-state messages = %q, want one reset notice and no historical completion", messages)
	}
	if kept, err := filepath.Glob(store.path + ".*.kept"); err != nil || len(kept) != 1 {
		t.Fatalf("oversized state kept paths = %v, %v", kept, err)
	}
}

func TestBridgeCorruptStateResetsAndRuns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*bridgeStateFile)
	}{
		{name: "corrupt"},
		{name: "identity mismatch", mutate: func(state *bridgeStateFile) { state.Identity.TeamName = "other-team" }},
		{name: "version mismatch", mutate: func(state *bridgeStateFile) { state.Version++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			team := "bridge-corrupt-" + strings.ReplaceAll(tc.name, " ", "-")
			_, tasks := setupTasksDir(t, team)
			writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
			root := t.TempDir()
			cfg := BridgeConfig{TeamName: team, AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
			store, err := newBridgeStateStore(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
				t.Fatal(err)
			}
			data := []byte("not json")
			if tc.mutate != nil {
				state := bridgeStateFile{Version: bridgeStateVersion, Identity: store.identity, LastStates: map[string]string{}, LastDepsSatisfied: map[string]bool{}}
				tc.mutate(&state)
				data, err = json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(store.path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			ready, done, cancel := startBridgeForTest(t, cfg, nil)
			waitBridgeReady(t, ready, done)
			stopBridgeForTest(t, done, cancel)
			messages := bridgeMessagesForTest(t, root, "codex")
			kept, err := filepath.Glob(store.path + ".*.kept")
			if err != nil || len(kept) != 1 {
				t.Fatalf("kept corrupt state paths = %v, %v", kept, err)
			}
			if len(messages) != 1 || !strings.Contains(messages[0], "bridge_state_reset") || !strings.Contains(messages[0], kept[0]) ||
				!strings.Contains(messages[0], "bridge state was unreadable and was reset: check the task list for changes while the bridge was down") {
				t.Fatalf("corrupt-state messages = %q, kept = %v", messages, kept)
			}
		})
	}
}

func TestBridgeUnpreservedStateNotifiesAndDisablesSaving(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not refuse renames on Windows")
	}
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(store.path), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(store.path), 0o700) })
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "state saving is off for this run, so changes while the bridge is down will be missed") ||
		!strings.Contains(messages[0], "bridge state was unreadable and was reset: check the task list for changes while the bridge was down") {
		t.Fatalf("unpreserved-state messages = %q", messages)
	}
	if kept, err := filepath.Glob(store.path + ".*.kept"); err != nil || len(kept) != 0 {
		t.Fatalf("failed preservation created kept files = %v, %v", kept, err)
	}
}

func TestBridgeFailedSaveRetainsCatchUpState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not refuse writes on Windows")
	}
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "completion after failed save", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	baselineBridgeForTest(t, cfg)
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("load baseline: resume = %v, err = %v", resume, err)
	}
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pollForChanges(cfg, states, deps); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(store.path), 0o500); err != nil {
		t.Fatal(err)
	}
	failureLog := stderrForTest(t, func() {
		for i := range 20 {
			store.saveAfterPoll(i == 0, states, deps)
		}
	})
	if strings.Count(failureLog, "save state") != 1 {
		t.Fatalf("20 failed retries logged %q, want one save failure", failureLog)
	}
	if err := os.Chmod(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if !store.dirty {
		t.Fatal("failed save was not retained for a later retry")
	}
	_, savedStates, _, _, err := openBridgeState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := savedStates["one"]; got != "in_progress:codex" {
		t.Fatalf("failed save replaced prior state with %q", got)
	}
	resumeBridgeForTest(t, cfg)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") {
		t.Fatalf("restart after failed save delivered %q, want one completion", messages)
	}
	recoveryLog := stderrForTest(t, func() { store.saveAfterPoll(false, states, deps) })
	if strings.Count(recoveryLog, "state saving recovered") != 1 {
		t.Fatalf("successful retry logged %q, want one recovery line", recoveryLog)
	}
}
