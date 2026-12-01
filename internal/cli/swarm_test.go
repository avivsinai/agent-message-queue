package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = old })

	runErr := fn()

	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()

	return buf.String(), runErr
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
	})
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
