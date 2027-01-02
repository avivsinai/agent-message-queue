package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/swarm"
)

func setupClaudeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	// os.UserHomeDir honors different env vars per platform.
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func writeTeamConfig(t *testing.T, home, team string, cfg map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "teams", team)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTasksList(t *testing.T, home, team string, tasks []map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "tasks", team)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := map[string]any{"tasks": tasks}
	data, err := json.MarshalIndent(wrapper, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, "tasks.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	return captureEnvStdout(t, fn)
}

func setupSwarmLeaveFixture(t *testing.T, team string, tasks []map[string]any) string {
	t.Helper()
	home := setupClaudeHome(t)
	writeTeamConfig(t, home, team, map[string]any{
		"name": team,
		"members": []any{
			map[string]any{"name": "codex", "agent_id": "ext_codex_1", "agent_type": swarm.AgentTypeCodex},
			map[string]any{"name": "other", "agent_id": "ext_other", "agent_type": swarm.AgentTypeCodex},
		},
	})
	writeTasksList(t, home, team, tasks)
	return home
}

func readRawSwarmTasks(t *testing.T, home, team string) map[string]map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".claude", "tasks", team, "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wrapper struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		t.Fatal(err)
	}
	tasks := make(map[string]map[string]any, len(wrapper.Tasks))
	for _, task := range wrapper.Tasks {
		id, _ := task["id"].(string)
		tasks[id] = task
	}
	return tasks
}

func TestRunSwarm_ListJoinLeaveTasksClaimComplete_JSON(t *testing.T) {
	home := setupClaudeHome(t)

	team := "my-team"
	writeTeamConfig(t, home, team, map[string]any{
		"name": team,
		"members": []any{
			map[string]any{
				"name":       "claude",
				"agent_id":   "cc-1",
				"agent_type": swarm.AgentTypeClaudeCode,
			},
		},
	})

	writeTasksList(t, home, team, []map[string]any{
		{"id": "t1", "title": "First", "status": swarm.TaskStatusPending},
		{"id": "t2", "title": "Second", "status": swarm.TaskStatusCompleted},
	})

	t.Run("list", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmList([]string{"--json"})
		})
		if err != nil {
			t.Fatalf("runSwarmList: %v", err)
		}
		var teams []swarm.TeamSummary
		if err := json.Unmarshal([]byte(out), &teams); err != nil {
			t.Fatalf("unmarshal: %v (output: %s)", err, out)
		}
		if len(teams) != 1 {
			t.Fatalf("len(teams) = %d, want 1", len(teams))
		}
		if teams[0].Name != team {
			t.Fatalf("team name = %q, want %q", teams[0].Name, team)
		}
		if teams[0].MemberCount != 1 {
			t.Fatalf("member count = %d, want 1", teams[0].MemberCount)
		}
	})

	t.Run("join", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmJoin([]string{
				"--team", team,
				"--me", "codex",
				"--type", swarm.AgentTypeCodex,
				"--agent-id", "ext_codex_1",
				"--json",
			})
		})
		if err != nil {
			t.Fatalf("runSwarmJoin: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("unmarshal: %v (output: %s)", err, out)
		}
		if got["team"] != team {
			t.Fatalf("team = %v, want %q", got["team"], team)
		}
		if got["name"] != "codex" {
			t.Fatalf("name = %v, want %q", got["name"], "codex")
		}
		if got["agent_id"] != "ext_codex_1" {
			t.Fatalf("agent_id = %v, want %q", got["agent_id"], "ext_codex_1")
		}
	})

	t.Run("tasks", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmTasks([]string{"--team", team, "--json"})
		})
		if err != nil {
			t.Fatalf("runSwarmTasks: %v", err)
		}
		var tasks []swarm.Task
		if err := json.Unmarshal([]byte(out), &tasks); err != nil {
			t.Fatalf("unmarshal: %v (output: %s)", err, out)
		}
		if len(tasks) != 2 {
			t.Fatalf("len(tasks) = %d, want 2", len(tasks))
		}
	})

	t.Run("tasks filter", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmTasks([]string{"--team", team, "--status", swarm.TaskStatusCompleted, "--json"})
		})
		if err != nil {
			t.Fatalf("runSwarmTasks(filter): %v", err)
		}
		var tasks []swarm.Task
		if err := json.Unmarshal([]byte(out), &tasks); err != nil {
			t.Fatalf("unmarshal: %v (output: %s)", err, out)
		}
		if len(tasks) != 1 {
			t.Fatalf("len(tasks) = %d, want 1", len(tasks))
		}
		if tasks[0].ID != "t2" {
			t.Fatalf("task id = %q, want %q", tasks[0].ID, "t2")
		}
	})

	t.Run("claim and complete", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmClaim([]string{"--team", team, "--task", "t1", "--me", "codex", "--json"})
		})
		if err != nil {
			t.Fatalf("runSwarmClaim: %v", err)
		}
		var claim map[string]any
		if err := json.Unmarshal([]byte(out), &claim); err != nil {
			t.Fatalf("unmarshal claim: %v (output: %s)", err, out)
		}
		if claim["assigned_to"] != "ext_codex_1" {
			t.Fatalf("assigned_to = %v, want %q", claim["assigned_to"], "ext_codex_1")
		}
		if claim["status"] != swarm.TaskStatusInProgress {
			t.Fatalf("status = %v, want %q", claim["status"], swarm.TaskStatusInProgress)
		}

		out, err = captureStdout(t, func() error {
			return runSwarmComplete([]string{
				"--team", team,
				"--task", "t1",
				"--me", "codex",
				"--evidence", `{"ci_status":"green","tests_passed":true}`,
				"--json",
			})
		})
		if err != nil {
			t.Fatalf("runSwarmComplete: %v", err)
		}
		var complete map[string]any
		if err := json.Unmarshal([]byte(out), &complete); err != nil {
			t.Fatalf("unmarshal complete: %v (output: %s)", err, out)
		}
		if complete["status"] != swarm.TaskStatusCompleted {
			t.Fatalf("status = %v, want %q", complete["status"], swarm.TaskStatusCompleted)
		}
		evidence, ok := complete["evidence"].(map[string]any)
		if !ok {
			t.Fatalf("evidence = %T, want object", complete["evidence"])
		}
		if evidence["ci_status"] != "green" {
			t.Fatalf("evidence.ci_status = %v, want %q", evidence["ci_status"], "green")
		}
	})

	t.Run("leave", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1", "--json"})
		})
		if err != nil {
			t.Fatalf("runSwarmLeave: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("unmarshal: %v (output: %s)", err, out)
		}
		if got["removed"] != true {
			t.Fatalf("removed = %v, want true", got["removed"])
		}
		released, ok := got["released_tasks"].([]any)
		if !ok || len(released) != 0 {
			t.Fatalf("released_tasks = %#v, want empty list", got["released_tasks"])
		}
	})
}

func TestRunSwarmLeaveReleasesOnlyAgentInProgressTasks(t *testing.T) {
	team := "leave-release"
	home := setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1", "title": "First", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t2", "title": "Second", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t3", "title": "Done", "status": swarm.TaskStatusCompleted, "assigned_to": "ext_codex_1"},
		{"id": "t4", "title": "Other", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_other"},
		{"id": "t5", "title": "Failed", "status": swarm.TaskStatusFailed, "assigned_to": "ext_codex_1"},
		{"id": "t6", "title": "Blocked", "status": swarm.TaskStatusBlocked, "assigned_to": "ext_codex_1"},
	})

	out, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1", "--json"})
	})
	if err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	var got struct {
		ReleasedTasks []string `json:"released_tasks"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal: %v (output: %s)", err, out)
	}
	if joined := strings.Join(got.ReleasedTasks, ","); joined != "t1,t2" {
		t.Fatalf("released_tasks = %q, want t1,t2", joined)
	}

	tasks := readRawSwarmTasks(t, home, team)
	for _, id := range []string{"t1", "t2"} {
		if tasks[id]["status"] != swarm.TaskStatusPending {
			t.Errorf("%s status = %v, want pending", id, tasks[id]["status"])
		}
		if assigned, ok := tasks[id]["assigned_to"]; ok {
			t.Errorf("%s assigned_to = %v, want absent", id, assigned)
		}
	}
	for id, want := range map[string]string{"t3": swarm.TaskStatusCompleted, "t4": swarm.TaskStatusInProgress, "t5": swarm.TaskStatusFailed, "t6": swarm.TaskStatusBlocked} {
		if tasks[id]["status"] != want {
			t.Errorf("%s status = %v, want %s", id, tasks[id]["status"], want)
		}
		wantAssignee := "ext_codex_1"
		if id == "t4" {
			wantAssignee = "ext_other"
		}
		if tasks[id]["assigned_to"] != wantAssignee {
			t.Errorf("%s assigned_to = %v, want %s", id, tasks[id]["assigned_to"], wantAssignee)
		}
	}
}

func TestRunSwarmLeaveReleasesHandleAndCaseInsensitiveID(t *testing.T) {
	team := "leave-handle"
	home := setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t-handle", "title": "Handle", "status": swarm.TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "t-case", "title": "Case", "status": swarm.TaskStatusInProgress, "assigned_to": "EXT_CODEX_1"},
	})

	out, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1", "--json"})
	})
	if err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	var got struct {
		ReleasedTasks []string `json:"released_tasks"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(got.ReleasedTasks, ","); joined != "t-handle,t-case" {
		t.Fatalf("released_tasks = %q, want t-handle,t-case", joined)
	}
	for id, task := range readRawSwarmTasks(t, home, team) {
		if task["status"] != swarm.TaskStatusPending {
			t.Errorf("%s status = %v, want pending", id, task["status"])
		}
		if assigned, ok := task["assigned_to"]; ok {
			t.Errorf("%s assigned_to = %v, want absent", id, assigned)
		}
	}
}

func TestRunSwarmLeaveSkipsNonMatchingDuplicateID(t *testing.T) {
	team := "leave-duplicate"
	home := setupSwarmLeaveFixture(t, team, nil)
	tasksDir := filepath.Join(home, ".claude", "tasks", team)
	if err := os.Remove(filepath.Join(tasksDir, "tasks.json")); err != nil {
		t.Fatal(err)
	}
	for name, task := range map[string]map[string]any{
		"a.json": {"id": "dup", "title": "Other done", "status": swarm.TaskStatusCompleted, "assigned_to": "ext_other"},
		"b.json": {"id": "dup", "title": "Mine", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	} {
		data, err := json.Marshal(task)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tasksDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	_, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1", "--json"})
	})
	if err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	for name, wantStatus := range map[string]string{"a.json": swarm.TaskStatusCompleted, "b.json": swarm.TaskStatusPending} {
		data, err := os.ReadFile(filepath.Join(tasksDir, name))
		if err != nil {
			t.Fatal(err)
		}
		var task map[string]any
		if err := json.Unmarshal(data, &task); err != nil {
			t.Fatal(err)
		}
		if task["status"] != wantStatus {
			t.Errorf("%s status = %v, want %s", name, task["status"], wantStatus)
		}
		if name == "a.json" && task["assigned_to"] != "ext_other" {
			t.Errorf("other task assigned_to = %v, want ext_other", task["assigned_to"])
		}
		if name == "b.json" {
			if assigned, ok := task["assigned_to"]; ok {
				t.Errorf("released task assigned_to = %v, want absent", assigned)
			}
		}
	}
}

func TestRunSwarmLeaveUnknownMemberDoesNotReleaseTasks(t *testing.T) {
	team := "leave-unknown"
	home := setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1", "title": "Keep", "status": swarm.TaskStatusInProgress, "assigned_to": "missing"},
	})

	_, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "missing"})
	})
	want := `member with agent ID "missing" not found in team "leave-unknown"`
	if err == nil || err.Error() != want {
		t.Fatalf("runSwarmLeave error = %v, want %q", err, want)
	}
	task := readRawSwarmTasks(t, home, team)["t1"]
	if task["status"] != swarm.TaskStatusInProgress || task["assigned_to"] != "missing" {
		t.Fatalf("unknown member changed task: %#v", task)
	}
}

func TestRunSwarmLeaveQuotesOutputAndUsesSubject(t *testing.T) {
	team := "leave-output"
	setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1\nforged", "title": "Keep\rextras", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t2", "subject": "Native subject", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	})

	out, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	})
	if err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	for _, want := range []string{`Released task "t1\nforged": "Keep\rextras"`, `Released task "t2": "Native subject"`} {
		if !strings.Contains(out, want) {
			t.Errorf("leave output = %q, want %q", out, want)
		}
	}
}

func TestRunSwarmLeavePreservesFieldsAndPrintsReleasedTasks(t *testing.T) {
	team := "leave-raw"
	home := setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1", "title": "Keep extras", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1", "updated_at": "unchanged", "custom_field": "preserve_me", "nested": map[string]any{"answer": 42}},
	})

	out, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	})
	if err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	if !strings.Contains(out, "t1") || !strings.Contains(out, "Keep extras") {
		t.Fatalf("leave output = %q, want released id and title", out)
	}
	task := readRawSwarmTasks(t, home, team)["t1"]
	if task["custom_field"] != "preserve_me" {
		t.Fatalf("released task custom field changed: %#v", task)
	}
	updatedAt, _ := task["updated_at"].(string)
	if updatedAt == "unchanged" {
		t.Fatal("released task updated_at did not change")
	}
	if _, err := time.Parse(time.RFC3339, updatedAt); err != nil {
		t.Fatalf("released task updated_at = %q: %v", updatedAt, err)
	}
	nested, ok := task["nested"].(map[string]any)
	if !ok || nested["answer"] != float64(42) {
		t.Fatalf("nested field = %#v, want answer=42", task["nested"])
	}
}

func TestRunSwarmLeaveReleaseFailureKeepsMember(t *testing.T) {
	team := "leave-failure"
	home := setupSwarmLeaveFixture(t, team, nil)
	if err := os.WriteFile(filepath.Join(home, ".claude", "tasks", team, "tasks.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	})
	if err == nil {
		t.Fatal("runSwarmLeave succeeded with an unreadable task list")
	}
	cfg, loadErr := swarm.LoadTeam(team)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	for _, member := range cfg.Members {
		if member.AgentID == "ext_codex_1" {
			return
		}
	}
	t.Fatal("leaving member was unregistered after task release failed")
}

// Review finding: maintainer review on PR #3367 requires leave to refuse unreadable or malformed per-task files before any mutation.
func TestRunSwarmLeavePerTaskFileFailureRefusesBeforeChanges(t *testing.T) {
	for _, tc := range []struct {
		name       string
		content    []byte
		mode       os.FileMode
		skipAsRoot bool
	}{
		{name: "malformed JSON", content: []byte("{"), mode: 0o600},
		// Review finding: independent review requires rejecting a file that is both a task and a wrapper.
		{name: "both id and tasks", content: []byte(`{"id":"b","status":"in_progress","assigned_to":"ext_codex_1","tasks":[]}`), mode: 0o600},
		{name: "unreadable file", content: []byte(`{"id":"b","status":"pending"}`), mode: 0o000, skipAsRoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipAsRoot && (os.Geteuid() == 0 || runtime.GOOS == "windows") {
				t.Skip("mode-000 files are readable by root and do not refuse reads on Windows")
			}
			team := "leave-strict-" + strings.ReplaceAll(strings.ToLower(tc.name), " ", "-")
			home := setupSwarmLeaveFixture(t, team, nil)
			tasksDir := filepath.Join(home, ".claude", "tasks", team)
			if err := os.Remove(filepath.Join(tasksDir, "tasks.json")); err != nil {
				t.Fatal(err)
			}
			aPath := filepath.Join(tasksDir, "a.json")
			aBefore := []byte("{\"id\":\"a\",\"status\":\"in_progress\",\"assigned_to\":\"ext_codex_1\"}\n")
			if err := os.WriteFile(aPath, aBefore, 0o600); err != nil {
				t.Fatal(err)
			}
			bPath := filepath.Join(tasksDir, "b.json")
			if err := os.WriteFile(bPath, tc.content, tc.mode); err != nil {
				t.Fatal(err)
			}
			if tc.mode == 0 {
				t.Cleanup(func() { _ = os.Chmod(bPath, 0o600) })
			}
			_, err := captureStdout(t, func() error {
				return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1", "--json"})
			})
			if err == nil {
				t.Fatal("leave succeeded with an unreadable task file")
			}
			if !strings.Contains(err.Error(), "b.json") || strings.Contains(err.Error(), home) {
				t.Fatalf("error must name only the base file: %v", err)
			}
			aAfter, readErr := os.ReadFile(aPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Equal(aBefore, aAfter) {
				t.Fatalf("valid task changed before refusal:\nbefore %q\nafter %q", aBefore, aAfter)
			}
			cfg, loadErr := swarm.LoadTeam(team)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if cfg.FindMemberByAgentID("ext_codex_1") == nil {
				t.Fatal("leave unregistered the member after task refusal")
			}
		})
	}
}

// Review finding: a failed leave must be retryable so it releases the rest and removes the member.
func TestRunSwarmLeaveRetryReleasesTasksAndRemovesMember(t *testing.T) {
	team := "leave-retry"
	home := setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1", "title": "First", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t2", "title": "Second", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	})
	if err := os.WriteFile(filepath.Join(home, ".claude", "tasks", team, "tasks.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	}); err == nil {
		t.Fatal("first leave succeeded with an unreadable task list")
	}
	cfg, err := swarm.LoadTeam(team)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FindMemberByAgentID("ext_codex_1") == nil {
		t.Fatal("failed leave removed the member")
	}
	writeTasksList(t, home, team, []map[string]any{
		{"id": "t1", "title": "First", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t2", "title": "Second", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	})
	if _, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	}); err != nil {
		t.Fatalf("second leave: %v", err)
	}
	for id, task := range readRawSwarmTasks(t, home, team) {
		if task["status"] != swarm.TaskStatusPending || task["assigned_to"] != nil {
			t.Errorf("%s was not released: %#v", id, task)
		}
	}
	cfg, err = swarm.LoadTeam(team)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FindMemberByAgentID("ext_codex_1") != nil {
		t.Fatal("second leave kept the member registered")
	}
}

// Review finding: release and claim must share their lock so concurrent updates cannot lose either task write.
func TestRunSwarmLeaveReleaseSerializesWithClaim(t *testing.T) {
	team := "leave-lock"
	home := setupSwarmLeaveFixture(t, team, nil)
	for i := 0; i < 50; i++ {
		writeTasksList(t, home, team, []map[string]any{
			{"id": "t1", "title": "Release", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
			{"id": "t2", "title": "Claim", "status": swarm.TaskStatusPending},
		})
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var claimErr, releaseErr error
		go func() {
			defer wg.Done()
			<-start
			claimErr = swarm.ClaimTask(team, "t2", "ext_other")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, releaseErr = swarm.ReleaseTasks(team, "codex", "ext_codex_1")
		}()
		close(start)
		wg.Wait()
		if claimErr != nil || releaseErr != nil {
			t.Fatalf("iteration %d: claim = %v, release = %v", i, claimErr, releaseErr)
		}
		tasks := readRawSwarmTasks(t, home, team)
		if tasks["t1"]["status"] != swarm.TaskStatusPending || tasks["t1"]["assigned_to"] != nil {
			t.Fatalf("iteration %d: release was lost: %#v", i, tasks["t1"])
		}
		if tasks["t2"]["status"] != swarm.TaskStatusInProgress || tasks["t2"]["assigned_to"] != "ext_other" {
			t.Fatalf("iteration %d: claim was lost: %#v", i, tasks["t2"])
		}
	}
}

// Review finding: swarm leave must not alter an assignment made through the real dispatch path.
func TestRunSwarmLeavePreservesDispatchAssignment(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "codex")
	assigned := dispatchResult(t, root, dispatchTool, "assign", "work-swarm-leave", "--me", "lead", "--to", "codex", "--body", "Keep this assignment.", "--tracker", "none")
	t.Setenv(envRoot, root)
	path := filepath.Join(fsq.AgentInboxNew(root, "codex"), assigned.Opener+".md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	team := "leave-dispatch"
	setupSwarmLeaveFixture(t, team, []map[string]any{
		{"id": "t1", "title": "Swarm", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	})
	if _, err := captureStdout(t, func() error {
		return runSwarmLeave([]string{"--team", team, "--agent-id", "ext_codex_1"})
	}); err != nil {
		t.Fatalf("runSwarmLeave: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("dispatch assignment changed:\nbefore %q\nafter %q", before, after)
	}
}

func TestRunSwarmClaim_DependencyGating_ReturnsError(t *testing.T) {
	home := setupClaudeHome(t)
	team := "dep-team"

	writeTeamConfig(t, home, team, map[string]any{
		"name": team,
		"members": []any{
			map[string]any{"name": "codex", "agent_id": "ext_codex_1", "agent_type": swarm.AgentTypeCodex},
		},
	})

	writeTasksList(t, home, team, []map[string]any{
		{"id": "t1", "title": "Prereq", "status": swarm.TaskStatusPending},
		{"id": "t2", "title": "Blocked", "status": swarm.TaskStatusPending, "depends_on": []any{"t1"}},
	})

	_, err := captureStdout(t, func() error {
		return runSwarmClaim([]string{"--team", team, "--task", "t2", "--me", "codex"})
	})
	if err == nil {
		t.Fatal("expected error for blocked task")
	}
	if got := err.Error(); got == "" || !bytes.Contains([]byte(got), []byte("blocked by incomplete dependencies")) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Ensure task is still pending/unassigned.
	tasks, listErr := swarm.ListTasks(team)
	if listErr != nil {
		t.Fatalf("ListTasks: %v", listErr)
	}
	for _, tt := range tasks {
		if tt.ID != "t2" {
			continue
		}
		if tt.Status != swarm.TaskStatusPending {
			t.Fatalf("t2 status = %q, want %q", tt.Status, swarm.TaskStatusPending)
		}
		if tt.AssignedTo != "" {
			t.Fatalf("t2 assigned_to = %q, want empty", tt.AssignedTo)
		}
	}
}

func TestRunSwarmFailAndBlock_JSON(t *testing.T) {
	home := setupClaudeHome(t)
	team := "status-team"

	writeTeamConfig(t, home, team, map[string]any{
		"name": team,
		"members": []any{
			map[string]any{"name": "codex", "agent_id": "ext_codex_1", "agent_type": swarm.AgentTypeCodex},
		},
	})

	writeTasksList(t, home, team, []map[string]any{
		{"id": "t1", "title": "Fail me", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
		{"id": "t2", "title": "Block me", "status": swarm.TaskStatusInProgress, "assigned_to": "ext_codex_1"},
	})

	t.Run("fail", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmFail([]string{
				"--team", team,
				"--task", "t1",
				"--me", "codex",
				"--reason", "tests are red",
				"--json",
			})
		})
		if err != nil {
			t.Fatalf("runSwarmFail: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("unmarshal fail: %v (output: %s)", err, out)
		}
		if got["status"] != swarm.TaskStatusFailed {
			t.Fatalf("status = %v, want %q", got["status"], swarm.TaskStatusFailed)
		}
		if got["reason"] != "tests are red" {
			t.Fatalf("reason = %v, want %q", got["reason"], "tests are red")
		}
	})

	t.Run("block", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSwarmBlock([]string{
				"--team", team,
				"--task", "t2",
				"--me", "codex",
				"--reason", "waiting on API",
				"--json",
			})
		})
		if err != nil {
			t.Fatalf("runSwarmBlock: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("unmarshal block: %v (output: %s)", err, out)
		}
		if got["status"] != swarm.TaskStatusBlocked {
			t.Fatalf("status = %v, want %q", got["status"], swarm.TaskStatusBlocked)
		}
		if got["reason"] != "waiting on API" {
			t.Fatalf("reason = %v, want %q", got["reason"], "waiting on API")
		}
	})
}

// --- Error-path tests ---

func TestRunSwarmMissingResources(t *testing.T) {
	home := setupClaudeHome(t)
	team := "contract-team"
	writeTeamConfig(t, home, team, map[string]any{
		"name":    team,
		"members": []any{map[string]any{"name": "codex", "agent_id": "ext_contract", "agent_type": swarm.AgentTypeCodex}},
	})
	taskErr := runSwarm([]string{"claim", "--team", team, "--task", "missing", "--me", "codex"})
	if code := GetExitCode(taskErr); code != ExitNotFound {
		t.Fatalf("missing task exit = %d, want %d: %v", code, ExitNotFound, taskErr)
	}
	if want := `task "missing" not found in team "contract-team"`; taskErr.Error() != want {
		t.Fatalf("missing task error = %q, want %q", taskErr, want)
	}
	memberErr := runSwarm([]string{"leave", "--team", team, "--agent-id", "missing"})
	if code := GetExitCode(memberErr); code != ExitNotFound {
		t.Fatalf("missing member exit = %d, want %d: %v", code, ExitNotFound, memberErr)
	}
	if want := `member with agent ID "missing" not found in team "contract-team"`; memberErr.Error() != want {
		t.Fatalf("missing member error = %q, want %q", memberErr, want)
	}
}

func TestRunSwarmBridgeStrict(t *testing.T) {
	home := setupClaudeHome(t)
	team := "strict-bridge-team"
	writeTeamConfig(t, home, team, map[string]any{
		"name":    team,
		"members": []any{map[string]any{"name": "codex", "agent_id": "ext_strict", "agent_type": swarm.AgentTypeCodex}},
	})
	root := filepath.Join(home, ".amq-test")
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"agents":["codex"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runSwarmBridge([]string{"--team", team, "--me", "guest", "--agent-id", "does-not-matter", "--root", root, "--strict", "--json"})
	if err == nil {
		t.Fatal("unknown strict mailbox started bridge")
	}
	if want := `handle "guest" not in config.json agents [codex user]`; err.Error() != want {
		t.Fatalf("strict error = %q, want %q", err, want)
	}
}

func TestWriteSwarmBridgeJSONStart(t *testing.T) {
	cfg := swarm.BridgeConfig{TeamName: "json-bridge-team", AgentHandle: "codex", AgentID: "ext_json", AMQRoot: "/bridge/root", UsePoll: true, PollInterval: 3 * time.Second}
	out, err := captureStdout(t, func() error { return writeSwarmBridgeStart(cfg, true) })
	if err != nil || strings.Count(out, "\n") != 1 {
		t.Fatalf("JSON output = %q, err %v", out, err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("JSON line = %q, %v", out, err)
	}
	for key, want := range map[string]any{"event": "started", "team": cfg.TeamName, "agent": "codex", "agent_id": "ext_json", "root": cfg.AMQRoot, "mode": "polling", "poll_interval": "3s"} {
		if got[key] != want {
			t.Errorf("start[%q] = %v, want %v", key, got[key], want)
		}
	}
	// lafd: automatic polling fallback omitted the interval from startup JSON.
	fallback := cfg
	fallback.UsePoll = false // The absent team directory forces BridgeMode to polling.
	out, err = captureStdout(t, func() error { return writeSwarmBridgeStart(fallback, true) })
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got["mode"] != "polling" || got["poll_interval"] != "3s" {
		t.Fatalf("automatic polling startup = %#v, want mode=polling and poll_interval=3s", got)
	}
	out, err = captureStdout(t, func() error { return writeSwarmBridgeStart(fallback, false) })
	if err != nil {
		t.Fatal(err)
	}
	wantLegacyFallback := "Starting swarm bridge for team \"json-bridge-team\" (agent=codex, id=ext_json)\nAMQ root: /bridge/root\nMode: polling\nPress Ctrl+C to stop.\n"
	if out != wantLegacyFallback {
		t.Fatalf("legacy fallback text = %q, want byte-equal legacy %q", out, wantLegacyFallback)
	}
	out, err = captureStdout(t, func() error { return writeSwarmBridgeStart(cfg, false) })
	want := "Starting swarm bridge for team \"json-bridge-team\" (agent=codex, id=ext_json)\nAMQ root: /bridge/root\nMode: polling\nPoll interval: 3s\nPress Ctrl+C to stop.\n"
	if err != nil || out != want {
		t.Fatalf("text startup = %q, %v; want %q", out, err, want)
	}
}
