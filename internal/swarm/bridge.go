package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/fsnotify/fsnotify"
)

// BridgeConfig holds configuration for the swarm bridge process.
type BridgeConfig struct {
	TeamName      string
	AgentHandle   string        // AMQ handle for the external agent (e.g., "codex")
	AgentID       string        // Agent Teams agent_id
	AMQRoot       string        // AMQ root directory
	PollInterval  time.Duration // How often to check for task changes (polling mode)
	UsePoll       bool          // Force polling instead of fsnotify
	StateDir      string        // Per-process hand-off and bounded attempt record
	Version       string        // Embedded running release supplied by the CLI
	NoSelfUpgrade bool          // One-shot process opt-out; shared file remains live
	state         *bridgeStateStore
}

// BridgeEvent represents a task change detected by the bridge.
type BridgeEvent struct {
	Type     string         `json:"type"` // "task_added", "task_updated", "task_assigned", "task_unblocked", "task_completed", "task_failed", "task_blocked"
	TaskID   string         `json:"task_id"`
	Title    string         `json:"title"`
	Status   string         `json:"status"`
	Details  string         `json:"details,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Evidence map[string]any `json:"evidence,omitempty"`
}

// BridgeMode returns "fsnotify" or "polling" based on cfg.UsePoll.
func BridgeMode(cfg BridgeConfig) string {
	if cfg.UsePoll {
		return "polling"
	}

	// Detect whether fsnotify is actually usable for this team on this host.
	// This matches RunBridge's fallback behavior (fsnotify -> polling).
	tasksDir := TeamTasksDir(cfg.TeamName)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return "polling"
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(tasksDir); err != nil {
		return "polling"
	}

	return "fsnotify"
}

// RunBridge starts the bridge process that syncs between Agent Teams tasks
// and AMQ messages. Uses fsnotify by default, falling back to polling on error
// or when cfg.UsePoll is set.
func RunBridge(ctx context.Context, cfg BridgeConfig) error {
	if cfg.StateDir == "" {
		cfg.StateDir = cfg.AMQRoot
	}
	refresh := newBridgeRefresher(cfg)
	if key := refresh.processKey(); key != "" {
		stateDir := filepath.Join(cfg.StateDir, "meta")
		statePath, lockPath := selfupgrade.StatePaths(stateDir, key)
		defer func() {
			for _, path := range []string{statePath, lockPath} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					fmt.Fprintf(os.Stderr, "amq swarm bridge: remove stopped process upgrade record: %v\n", err)
				}
			}
		}()
	}
	return runBridge(ctx, cfg, refresh)
}

func runBridge(ctx context.Context, cfg BridgeConfig, refresh bridgeRefresher) error {
	if cfg.StateDir == "" {
		cfg.StateDir = cfg.AMQRoot
	}
	if refresh == nil {
		refresh = noopBridgeRefresh{}
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 3 * time.Second
	}
	// Ensure agent inbox exists once at startup, not per-message.
	if err := fsq.EnsureAgentDirs(cfg.AMQRoot, cfg.AgentHandle); err != nil {
		return fmt.Errorf("ensure agent dirs: %w", err)
	}
	store, lastStates, lastDepsSatisfied, resume, err := openBridgeState(cfg)
	if err != nil {
		return err
	}
	cfg.state = store
	if resume {
		processPollEvents(cfg, lastStates, lastDepsSatisfied)
	} else {
		lastStates, lastDepsSatisfied, err = initialScan(cfg)
		if err != nil {
			return err
		}
		store.save(lastStates, lastDepsSatisfied)
	}
	if err := refresh.settle(); err != nil {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: settle self-refresh: %v\n", err)
	}
	for {
		var replaced bool
		if cfg.UsePoll {
			replaced, err = bridgeWithPolling(ctx, cfg, lastStates, lastDepsSatisfied, refresh)
		} else {
			replaced, err = bridgeWithFsnotify(ctx, cfg, lastStates, lastDepsSatisfied, refresh, 30*time.Second)
		}
		if !replaced || ctx.Err() != nil {
			return err
		}
	}
}

func initialScan(cfg BridgeConfig) (map[string]string, map[string]bool, error) {
	lastStates := make(map[string]string)
	lastDepsSatisfied := make(map[string]bool)

	tasks, err := ListTasks(cfg.TeamName)
	if err != nil {
		return nil, nil, fmt.Errorf("initial task scan: %w", err)
	}
	statusMap := make(map[string]string, len(tasks))
	for _, t := range tasks {
		lastStates[t.ID] = t.Status + ":" + t.AssignedTo
		statusMap[t.ID] = t.Status
	}
	for _, t := range tasks {
		lastDepsSatisfied[t.ID] = allDepsCompleted(t.DependsOn, statusMap)
	}
	return lastStates, lastDepsSatisfied, nil
}

func bridgeWithPolling(ctx context.Context, cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool, refresh bridgeRefresher) (bool, error) {
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
			processPollEvents(cfg, lastStates, lastDepsSatisfied)
			if err := refresh.settle(); err != nil {
				fmt.Fprintf(os.Stderr, "amq swarm bridge: settle self-refresh: %v\n", err)
				continue
			}
			replace, err := refresh.armReady()
			if err != nil {
				fmt.Fprintf(os.Stderr, "amq swarm bridge: %v\n", err)
				continue
			}
			if replace == nil {
				continue
			}
			ticker.Stop()
			replace()
			return true, nil
		}
	}
}

func bridgeWithFsnotify(ctx context.Context, cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool, refresh bridgeRefresher, refreshInterval time.Duration) (bool, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "bridge: fsnotify unavailable (%v), falling back to polling\n", err)
		return bridgeWithPolling(ctx, cfg, lastStates, lastDepsSatisfied, refresh)
	}
	defer func() { _ = watcher.Close() }()

	if err := watcher.Add(TeamTasksDir(cfg.TeamName)); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "bridge: cannot watch %s (%v), falling back to polling\n", TeamTasksDir(cfg.TeamName), err)
		return bridgeWithPolling(ctx, cfg, lastStates, lastDepsSatisfied, refresh)
	}
	return bridgeWithTaskWatcher(ctx, cfg, lastStates, lastDepsSatisfied, refresh, &wallRefreshTicker{time.NewTicker(refreshInterval)}, taskWatcher{watcher})
}

type refreshTicker interface {
	Stop()
	C() <-chan time.Time
}

type watcherChannels interface {
	Events() <-chan fsnotify.Event
	Errors() <-chan error
	Close() error
}

type taskWatcher struct{ watcher *fsnotify.Watcher }

func (w taskWatcher) Events() <-chan fsnotify.Event { return w.watcher.Events }
func (w taskWatcher) Errors() <-chan error          { return w.watcher.Errors }
func (w taskWatcher) Close() error                  { return w.watcher.Close() }

type wallRefreshTicker struct{ *time.Ticker }

func (t *wallRefreshTicker) C() <-chan time.Time { return t.Ticker.C }

func bridgeWithTaskWatcher(ctx context.Context, cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool, refresh bridgeRefresher, refreshTicker refreshTicker, watcher watcherChannels) (bool, error) {
	defer refreshTicker.Stop()

	// Catch-up poll: events between initialScan and watcher.Add would be missed.
	processPollEvents(cfg, lastStates, lastDepsSatisfied)

	// Debounce: coalesce rapid filesystem events into a single poll.
	// 50ms is longer than watch.go's 10ms because task file writes may
	// involve multiple steps (write tmp + rename).
	const debounceInterval = 50 * time.Millisecond
	trigger := make(chan struct{}, 1)

	var mu sync.Mutex
	var debounceTimer *time.Timer

	resetDebounce := func() {
		mu.Lock()
		defer mu.Unlock()
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
		debounceTimer = time.AfterFunc(debounceInterval, func() {
			select {
			case trigger <- struct{}{}:
			default:
			}
		})
	}

	for {
		select {
		case <-ctx.Done():
			mu.Lock()
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			mu.Unlock()
			return false, ctx.Err()

		case event, ok := <-watcher.Events():
			if !ok {
				return false, fmt.Errorf("bridge: watcher closed")
			}
			if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) != 0 {
				resetDebounce()
			}
			continue

		case err, ok := <-watcher.Errors():
			if !ok {
				return false, fmt.Errorf("bridge: watcher closed")
			}
			_, _ = fmt.Fprintf(os.Stderr, "bridge: watcher error: %v\n", err)
			continue

		case <-trigger:
			mu.Lock()
			debounceTimer = nil
			mu.Unlock()
			processPollEvents(cfg, lastStates, lastDepsSatisfied)
		case <-refreshTicker.C():
			// An unbuffered sender has already committed a filesystem event
			// even while len(Events) is zero. Receive it before considering
			// a replacement; its debounce must expire and poll first.
			select {
			case event, ok := <-watcher.Events():
				if !ok {
					return false, fmt.Errorf("bridge: watcher closed")
				}
				if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) != 0 {
					resetDebounce()
				}
			default:
				processPollEvents(cfg, lastStates, lastDepsSatisfied)
			}
		}
		// A completed poll is the safe hand-off boundary. An idle check
		// cannot pre-empt a pending or buffered debounce.
		mu.Lock()
		pending := debounceTimer != nil || len(trigger) != 0
		mu.Unlock()
		if pending {
			continue
		}
		replace, err := refreshTaskHandoff(cfg, lastStates, lastDepsSatisfied, refresh, watcher, func() {
			mu.Lock()
			if debounceTimer != nil {
				debounceTimer.Stop()
				debounceTimer = nil
			}
			mu.Unlock()
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq swarm bridge: %v\n", err)
			continue
		}
		if replace {
			return true, nil
		}
	}
}

// refreshTaskHandoff keeps the task snapshot and its delivery stable while
// refreshing claims the current process. Writes between a reminder and an
// event do not expose a watcher indication or a snapshot delta on their own.
func refreshTaskHandoff(cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool, refresh bridgeRefresher, watcher watcherChannels, stopDebounce func()) (bool, error) {
	if err := refresh.settle(); err != nil {
		return false, fmt.Errorf("settle self-refresh: %w", err)
	}
	replace, err := refresh.armReady()
	if err != nil || replace == nil {
		return false, err
	}
	stopDebounce()
	err = withTasksLock(cfg.TeamName, func() error {
		processPollEvents(cfg, lastStates, lastDepsSatisfied)

		_ = watcher.Close()
		replace()
		return nil
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

func processPollEvents(cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	beforeStates, beforeDeps := maps.Clone(lastStates), maps.Clone(lastDepsSatisfied)
	events, err := pollForChanges(cfg, lastStates, lastDepsSatisfied)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "bridge: poll error: %v\n", err)
		return
	}
	var pending []BridgeEvent
	dropped := 0
	if cfg.state != nil {
		pending, dropped = cfg.state.pending, cfg.state.dropped
		cfg.state.pending = nil
	}
	events = append(pending, events...)
	recovered, newFailed := 0, 0
	var firstNewError error
	for i, event := range events {
		err := deliverBridgeEvent(cfg, event)
		wasPending := i < len(pending)
		if err != nil {
			if !wasPending {
				if firstNewError == nil {
					firstNewError = err
				}
				newFailed++
			}
			if cfg.state != nil {
				cfg.state.pending = append(cfg.state.pending, event)
			}
			continue
		}
		if wasPending {
			recovered++
		}
	}
	if newFailed > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "bridge: %d new delivery error(s); first error: %v\n", newFailed, firstNewError)
	}
	if cfg.state != nil && dropped > 0 {
		summary := BridgeEvent{
			Type: "bridge_notices_dropped", TaskID: "bridge-state", Status: "running",
			Title: fmt.Sprintf("%d task notices were dropped while delivery was failing: check the task list", dropped),
		}
		if err := deliverBridgeEvent(cfg, summary); err == nil {
			cfg.state.dropped = 0
			recovered++
		}
	}
	if recovered > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "bridge: delivery recovered for %d pending event(s)\n", recovered)
	}
	changed := !maps.Equal(beforeStates, lastStates) || !maps.Equal(beforeDeps, lastDepsSatisfied) || newFailed > 0 || recovered > 0
	cfg.state.saveAfterPoll(changed, lastStates, lastDepsSatisfied)
}

func pollForChanges(cfg BridgeConfig, lastStates map[string]string, lastDepsSatisfied map[string]bool) ([]BridgeEvent, error) {
	tasks, err := ListTasks(cfg.TeamName)
	if err != nil {
		return nil, err
	}

	// Build status map for dependency checking
	statusMap := make(map[string]string, len(tasks))
	for _, t := range tasks {
		statusMap[t.ID] = t.Status
	}

	var events []BridgeEvent
	currentIDs := make(map[string]bool)

	for _, task := range tasks {
		currentIDs[task.ID] = true
		state := task.Status + ":" + task.AssignedTo
		prev, known := lastStates[task.ID]

		if !known {
			// New task
			if isRelevantToAgent(task, cfg.AgentHandle, cfg.AgentID) {
				events = append(events, BridgeEvent{
					Type:   "task_added",
					TaskID: task.ID,
					Title:  task.Title,
					Status: task.Status,
				})
			}
		} else if state != prev {
			// State changed
			if isRelevantToAgent(task, cfg.AgentHandle, cfg.AgentID) {
				eventType := "task_updated"
				reason := ""
				var evidence map[string]any
				if task.Status == TaskStatusInProgress && isAssignedToMe(task.AssignedTo, cfg.AgentHandle, cfg.AgentID) {
					eventType = "task_assigned"
				} else if task.Status == TaskStatusCompleted {
					eventType = "task_completed"
					evidence = task.Evidence
				} else if task.Status == TaskStatusFailed {
					eventType = "task_failed"
					reason = task.FailureReason
				} else if task.Status == TaskStatusBlocked {
					eventType = "task_blocked"
					reason = task.BlockReason
				}
				events = append(events, BridgeEvent{
					Type:     eventType,
					TaskID:   task.ID,
					Title:    task.Title,
					Status:   task.Status,
					Details:  fmt.Sprintf("assigned_to=%s", task.AssignedTo),
					Reason:   reason,
					Evidence: evidence,
				})
			}
		}

		// Check for dependency unblocking (separate from state changes).
		// Only emit for previously-known tasks to avoid dual task_added+task_unblocked.
		if known && len(task.DependsOn) > 0 && task.Status == TaskStatusPending {
			depsSatisfied := allDepsCompleted(task.DependsOn, statusMap)
			wasSatisfied := lastDepsSatisfied[task.ID]
			if depsSatisfied && !wasSatisfied {
				if isRelevantToAgent(task, cfg.AgentHandle, cfg.AgentID) {
					events = append(events, BridgeEvent{
						Type:    "task_unblocked",
						TaskID:  task.ID,
						Title:   task.Title,
						Status:  task.Status,
						Details: fmt.Sprintf("dependencies satisfied: %v", task.DependsOn),
					})
				}
			}
			lastDepsSatisfied[task.ID] = depsSatisfied
		} else if len(task.DependsOn) > 0 && task.Status == TaskStatusPending {
			// New task with deps — record current state without emitting
			lastDepsSatisfied[task.ID] = allDepsCompleted(task.DependsOn, statusMap)
		} else {
			// No deps or not pending — mark as satisfied (vacuously true)
			lastDepsSatisfied[task.ID] = true
		}

		lastStates[task.ID] = state
	}

	// Detect removed tasks
	for id := range lastStates {
		if !currentIDs[id] {
			delete(lastStates, id)
			delete(lastDepsSatisfied, id)
		}
	}

	return events, nil
}

// allDepsCompleted returns true if all dependency task IDs have status "completed".
func allDepsCompleted(deps []string, statusMap map[string]string) bool {
	for _, dep := range deps {
		if statusMap[dep] != TaskStatusCompleted {
			return false
		}
	}
	return true
}

func isRelevantToAgent(task Task, handle, agentID string) bool {
	// Task is relevant if assigned to this agent. Unassigned tasks are also
	// considered relevant so bridges can surface claimable work.
	//
	// Note: If multiple external agents run bridges for the same team, unassigned
	// tasks will fan out to all of them.
	if task.AssignedTo == "" {
		return true
	}
	return isAssignedToMe(task.AssignedTo, handle, agentID)
}

func isAssignedToMe(assignedTo, handle, agentID string) bool {
	return strings.EqualFold(assignedTo, handle) || strings.EqualFold(assignedTo, agentID)
}

// bridgeNotify is the notification intent of a bridge event: events that ask
// the agent to act wake it, events that only report stay passive, and any
// other event keeps the legacy default.
func bridgeNotify(eventType string) string {
	switch eventType {
	case "task_assigned", "task_unblocked", "task_failed", "task_blocked":
		return format.NotifyWake
	case "task_added", "task_completed":
		return format.NotifyPassive
	}
	return ""
}

// deliverBridgeEvent self-delivers event to the agent's inbox, and refuses a
// root the inherited session pin does not name (sessionguard.ContextError).
func deliverBridgeEvent(cfg BridgeConfig, event BridgeEvent) error {
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		return err
	}

	subject := fmt.Sprintf("[swarm] %s: %s", event.Type, event.Title)
	body := fmt.Sprintf("Task: %s\nStatus: %s\nType: %s\n", event.TaskID, event.Status, event.Type)
	if event.Details != "" {
		body += fmt.Sprintf("Details: %s\n", event.Details)
	}
	if event.Reason != "" {
		body += fmt.Sprintf("Reason: %s\n", event.Reason)
	}
	if event.Evidence != nil {
		if data, err := json.MarshalIndent(event.Evidence, "", "  "); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "bridge: failed to serialize evidence for task %s: %v\n", event.TaskID, err)
			body += fmt.Sprintf("Evidence: (serialization error: %v)\n", err)
		} else {
			body += fmt.Sprintf("Evidence:\n%s\n", data)
		}
	}

	msgContext := map[string]any{
		"team":    cfg.TeamName,
		"task_id": event.TaskID,
		"event":   event.Type,
		"source":  "swarm-bridge",
	}
	if event.Reason != "" {
		msgContext["reason"] = event.Reason
	}
	if event.Evidence != nil {
		msgContext["evidence"] = event.Evidence
	}

	msg := format.Message{
		Header: format.Header{
			Schema:   format.CurrentSchema,
			ID:       id,
			From:     cfg.AgentHandle,
			To:       []string{cfg.AgentHandle},
			Thread:   fmt.Sprintf("swarm/%s", cfg.TeamName),
			Subject:  subject,
			Created:  now.UTC().Format(time.RFC3339Nano),
			Notify:   bridgeNotify(event.Type),
			Priority: format.PriorityNormal,
			Kind:     format.KindStatus,
			Labels:   []string{"swarm", event.Type},
			Context:  msgContext,
		},
		Body: body,
	}

	data, err := msg.Marshal()
	if err != nil {
		return err
	}

	filename := id + ".md"
	identity, err := fsq.SnapshotDeliveryRoot(cfg.AMQRoot)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(cfg.AMQRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := sessionguard.VerifyEnvPinOn(deliveryRoot); err != nil {
		return err
	}
	_, err = instruction.DeliverToInboxes(deliveryRoot, msg.Header.To, filename, data)
	return err
}
