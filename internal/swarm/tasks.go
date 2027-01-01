package swarm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// Task status constants. pending/in_progress/completed match Claude Code Agent Teams;
// failed and blocked are AMQ extensions for richer lifecycle tracking.
const (
	TaskStatusPending    = "pending"
	TaskStatusInProgress = "in_progress"
	TaskStatusCompleted  = "completed"
	TaskStatusFailed     = "failed"
	TaskStatusBlocked    = "blocked"
)

// Task represents a work item in the shared task list.
// Used for reading; writes go through map[string]any to preserve unknown fields.
type Task struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Subject       string         `json:"subject,omitempty"`
	Description   string         `json:"description,omitempty"`
	Status        string         `json:"status"`
	AssignedTo    string         `json:"assigned_to,omitempty"`
	DependsOn     []string       `json:"depends_on,omitempty"`
	CreatedAt     string         `json:"created_at,omitempty"`
	UpdatedAt     string         `json:"updated_at,omitempty"`
	Evidence      map[string]any `json:"evidence,omitempty"`
	FailureReason string         `json:"failure_reason,omitempty"`
	BlockReason   string         `json:"block_reason,omitempty"`
}

// ListTasks reads all tasks for a team.
// Supports two formats:
//   - Single file: ~/.claude/tasks/{team}/tasks.json
//   - Directory: ~/.claude/tasks/{team}/*.json (one file per task)
func ListTasks(teamName string) ([]Task, error) {
	return readTasks(teamName, false)
}

func readTasks(teamName string, strict bool) ([]Task, error) {
	tasksDir := TeamTasksDir(teamName)

	// Try single-file format first
	singleFile := filepath.Join(tasksDir, "tasks.json")
	data, err := os.ReadFile(singleFile)
	if err == nil {
		return parseTasksFromList(data)
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read tasks.json: %w", err)
	}

	// Fall back to directory format (one JSON file per task)
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read tasks directory: %w", err)
	}

	var tasks []Task
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(tasksDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			if strict {
				if pathErr, ok := err.(*os.PathError); ok {
					err = pathErr.Err
				}
				return nil, fmt.Errorf("read task file %s: %w", entry.Name(), err)
			}
			_, _ = fmt.Fprintf(os.Stderr, "warning: cannot read task file %s: %v\n", entry.Name(), err)
			continue
		}
		if strict {
			parsed, err := decodeTaskFileStrict(entry.Name(), data)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, parsed...)
			continue
		}

		// Try single task
		var task Task
		if err := json.Unmarshal(data, &task); err == nil && task.ID != "" {
			tasks = append(tasks, task)
			continue
		}

		// Try task list wrapper
		if parsed, err := parseTasksFromList(data); err == nil && len(parsed) > 0 {
			tasks = append(tasks, parsed...)
		}
	}

	return tasks, nil
}

func decodeTaskFileStrict(name string, data []byte) ([]Task, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("decode task file %s: %w", name, err)
	}
	if _, wrapped := fields["tasks"]; wrapped {
		if _, task := fields["id"]; task {
			return nil, fmt.Errorf("decode task file %s: both id and tasks", name)
		}
		tasks, err := parseTasksFromList(data)
		if err != nil {
			return nil, fmt.Errorf("decode task file %s: %w", name, err)
		}
		return tasks, nil
	}
	var task Task
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, fmt.Errorf("decode task file %s: %w", name, err)
	}
	if task.ID == "" {
		return nil, fmt.Errorf("decode task file %s: missing task id", name)
	}
	return []Task{task}, nil
}

func parseTasksFromList(data []byte) ([]Task, error) {
	var wrapper struct {
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return nil, fmt.Errorf("parse task list: %w", err)
	}
	return wrapper.Tasks, nil
}

func withTasksLock(teamName string, fn func() error) error {
	// Lock on a stable sidecar file. Writes use atomic rename, so we can't lock
	// the target file directly (flock is per-inode).
	//
	// Keep the lock in ~/.claude/tasks to avoid triggering fsnotify events on the
	// team task directory itself.
	lockPath := filepath.Join(ClaudeTasksDir(), fmt.Sprintf(".%s.amq.lock", teamName))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return fmt.Errorf("ensure tasks root dir: %w", err)
	}
	return lock.WithExclusiveFileLock(lockPath, fn)
}

// ClaimTask assigns a task to an agent.
// It checks dependency gating: all depends_on tasks must have status "completed".
// Tasks with failed or blocked dependencies remain unclaimable.
func ClaimTask(teamName, taskID, agentID string) error {
	return withTasksLock(teamName, func() error {
		// Check dependency gating before claiming.
		tasks, err := ListTasks(teamName)
		if err != nil {
			return fmt.Errorf("check dependencies: %w", err)
		}
		statusMap := make(map[string]string, len(tasks))
		var target *Task
		for i := range tasks {
			statusMap[tasks[i].ID] = tasks[i].Status
			if tasks[i].ID == taskID {
				target = &tasks[i]
			}
		}
		if target != nil && len(target.DependsOn) > 0 {
			var blocked []string
			for _, dep := range target.DependsOn {
				if statusMap[dep] != TaskStatusCompleted {
					blocked = append(blocked, dep)
				}
			}
			if len(blocked) > 0 {
				return fmt.Errorf("task %q is blocked by incomplete dependencies: %v", taskID, blocked)
			}
		}

		return updateTaskRaw(teamName, taskID, func(raw map[string]any) error {
			status, _ := raw["status"].(string)
			if status == TaskStatusCompleted {
				return fmt.Errorf("task %q is already completed", taskID)
			}
			assigned, _ := raw["assigned_to"].(string)
			if assigned != "" && !strings.EqualFold(assigned, agentID) {
				return fmt.Errorf("task %q is already assigned to %q", taskID, assigned)
			}
			raw["status"] = TaskStatusInProgress
			raw["assigned_to"] = agentID
			delete(raw, "failure_reason")
			delete(raw, "block_reason")
			delete(raw, "evidence")
			raw["updated_at"] = time.Now().UTC().Format(time.RFC3339)
			return nil
		})
	})
}

// errSkipTaskUpdate rejects one raw candidate and continues scanning duplicate IDs.
var errSkipTaskUpdate = errors.New("skip task update")

// ReleaseTasks returns an agent's in-progress tasks to the unassigned pending queue.
func ReleaseTasks(teamName, agentHandle, agentID string) ([]Task, error) {
	var released []Task
	err := withTasksLock(teamName, func() error {
		tasks, err := readTasks(teamName, true)
		if err != nil {
			return fmt.Errorf("list tasks for release: %w", err)
		}
		for _, task := range tasks {
			if task.Status != TaskStatusInProgress || !isAssignedToMe(task.AssignedTo, agentHandle, agentID) {
				continue
			}
			err := updateTaskRaw(teamName, task.ID, func(raw map[string]any) error {
				status, _ := raw["status"].(string)
				assigned, _ := raw["assigned_to"].(string)
				if status != TaskStatusInProgress || !isAssignedToMe(assigned, agentHandle, agentID) {
					return errSkipTaskUpdate
				}
				raw["status"] = TaskStatusPending
				delete(raw, "assigned_to")
				raw["updated_at"] = time.Now().UTC().Format(time.RFC3339)
				return nil
			})
			if errors.Is(err, errSkipTaskUpdate) {
				continue
			}
			if err != nil {
				return fmt.Errorf("release task %q: %w", task.ID, err)
			}
			task.Status = TaskStatusPending
			task.AssignedTo = ""
			released = append(released, task)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// CompleteTask marks a task as completed, optionally attaching proof-of-work evidence.
func CompleteTask(teamName, taskID, agentHandle, agentID string, evidence map[string]any) error {
	return withTasksLock(teamName, func() error {
		return updateTaskRaw(teamName, taskID, func(raw map[string]any) error {
			status, _ := raw["status"].(string)
			if err := requireInProgress(taskID, status, TaskStatusCompleted); err != nil {
				return err
			}
			if err := requireTaskAssignee(taskID, raw, agentHandle, agentID); err != nil {
				return err
			}
			raw["status"] = TaskStatusCompleted
			delete(raw, "failure_reason")
			delete(raw, "block_reason")
			setOptionalObject(raw, "evidence", evidence)
			raw["updated_at"] = time.Now().UTC().Format(time.RFC3339)
			return nil
		})
	})
}

// FailTask marks an in-progress task as failed and records the failure reason.
func FailTask(teamName, taskID, agentHandle, agentID, reason string) error {
	return withTasksLock(teamName, func() error {
		return updateTaskRaw(teamName, taskID, func(raw map[string]any) error {
			status, _ := raw["status"].(string)
			if err := requireInProgress(taskID, status, TaskStatusFailed); err != nil {
				return err
			}
			if err := requireTaskAssignee(taskID, raw, agentHandle, agentID); err != nil {
				return err
			}
			raw["status"] = TaskStatusFailed
			delete(raw, "block_reason")
			setOptionalString(raw, "failure_reason", reason)
			raw["updated_at"] = time.Now().UTC().Format(time.RFC3339)
			return nil
		})
	})
}

// BlockTask marks an in-progress task as blocked and records the blocking reason.
func BlockTask(teamName, taskID, agentHandle, agentID, reason string) error {
	return withTasksLock(teamName, func() error {
		return updateTaskRaw(teamName, taskID, func(raw map[string]any) error {
			status, _ := raw["status"].(string)
			if err := requireInProgress(taskID, status, TaskStatusBlocked); err != nil {
				return err
			}
			if err := requireTaskAssignee(taskID, raw, agentHandle, agentID); err != nil {
				return err
			}
			raw["status"] = TaskStatusBlocked
			delete(raw, "failure_reason")
			setOptionalString(raw, "block_reason", reason)
			raw["updated_at"] = time.Now().UTC().Format(time.RFC3339)
			return nil
		})
	})
}

func requireInProgress(taskID, status, targetStatus string) error {
	switch status {
	case targetStatus:
		return fmt.Errorf("task %q is already %s", taskID, targetStatus)
	case TaskStatusInProgress:
		return nil
	case TaskStatusPending, TaskStatusCompleted, TaskStatusFailed, TaskStatusBlocked:
		return fmt.Errorf("task %q is not in progress (status=%q)", taskID, status)
	default:
		return fmt.Errorf("task %q has invalid status %q", taskID, status)
	}
}

func requireTaskAssignee(taskID string, raw map[string]any, agentHandle, agentID string) error {
	assigned, _ := raw["assigned_to"].(string)
	if assigned == "" || isAssignedToMe(assigned, agentHandle, agentID) {
		return nil
	}
	target := agentID
	if target == "" {
		target = agentHandle
	}
	return fmt.Errorf("task %q is assigned to %q, not %q", taskID, assigned, target)
}

func setOptionalObject(raw map[string]any, key string, value map[string]any) {
	if value == nil {
		delete(raw, key)
		return
	}
	raw[key] = value
}

func setOptionalString(raw map[string]any, key, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		delete(raw, key)
		return
	}
	raw[key] = value
}

// updateTaskRaw finds a task by ID using raw JSON maps so unknown fields are preserved.
func updateTaskRaw(teamName, taskID string, mutate func(map[string]any) error) error {
	tasksDir := TeamTasksDir(teamName)

	// Try single-file format first
	singleFile := filepath.Join(tasksDir, "tasks.json")
	data, err := os.ReadFile(singleFile)
	if err == nil {
		return updateTaskInList(singleFile, data, taskID, teamName, mutate)
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("read tasks.json: %w", err)
	}

	// Try per-file format
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("task %q %w in team %q", taskID, ErrNotFound, teamName)
		}
		return fmt.Errorf("read tasks directory: %w", err)
	}

	skipped := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(tasksDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			continue
		}
		id, _ := raw["id"].(string)
		if id == taskID {
			err := mutate(raw)
			if errors.Is(err, errSkipTaskUpdate) {
				skipped = true
			} else if err != nil {
				return err
			} else {
				return atomicWriteJSON(path, raw)
			}
		}

		// Try wrapper format: {"tasks": [...]}
		if tasksRaw, ok := raw["tasks"].([]any); ok {
			for _, item := range tasksRaw {
				task, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if tid, _ := task["id"].(string); tid == taskID {
					err := mutate(task)
					if errors.Is(err, errSkipTaskUpdate) {
						skipped = true
						continue
					}
					if err != nil {
						return err
					}
					return atomicWriteJSON(path, raw)
				}
			}
		}
	}

	if skipped {
		return errSkipTaskUpdate
	}
	return fmt.Errorf("task %q %w in team %q", taskID, ErrNotFound, teamName)
}

func updateTaskInList(path string, data []byte, taskID, teamName string, mutate func(map[string]any) error) error {
	var wrapper map[string]any
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return fmt.Errorf("parse tasks.json: %w", err)
	}

	tasksRaw, ok := wrapper["tasks"].([]any)
	if !ok {
		return fmt.Errorf("tasks.json missing tasks array")
	}

	found := false
	for _, item := range tasksRaw {
		task, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := task["id"].(string)
		if id != taskID {
			continue
		}
		found = true
		err := mutate(task)
		if errors.Is(err, errSkipTaskUpdate) {
			continue
		}
		if err != nil {
			return err
		}
		return atomicWriteJSON(path, wrapper)
	}

	if found {
		return errSkipTaskUpdate
	}
	return fmt.Errorf("task %q %w in team %q", taskID, ErrNotFound, teamName)
}

func atomicWriteJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal json: %w", err)
	}
	data = append(data, '\n')

	tmpName, err := fsq.AtomicTempName(filepath.Base(path))
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(filepath.Dir(path), tmpName)

	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("fsync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic rename: %w", err)
	}
	return nil
}
