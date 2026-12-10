//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestBoardCloseThenResumePreservesNativeConversationID(t *testing.T) {
	if testing.Short() {
		t.Skip("uses an isolated real tmux server")
	}
	testenv.LeaveCallerTmux(t)
	// Keep fixture launch plans independent of the invoking machine's provider state.
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	providerLog := filepath.Join(t.TempDir(), "provider.log")
	providerScript := fmt.Sprintf(`#!/bin/sh
case "$1" in
  --version) echo "1.0.0 (Claude Code)"; exit 0 ;;
  --help) echo "--session-id <uuid> --resume [value]"; exit 0 ;;
esac
printf '%%s\n' "$*" >> %s
exec /bin/sleep 60
`, strconv.Quote(providerLog))
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(providerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "single_launch_worker", func(f *answerFixture) { f.useAMQRead = true })
	// Verify the complete fixture before the native prerequisite. This catches
	// inherited or missing sender scopes even on a machine without tmux.
	var roster struct {
		Sessions []struct {
			Name   string   `json:"name"`
			Agents []string `json:"agents"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(f.run("session", "list", "--json"), &roster); err != nil {
		t.Fatal(err)
	}
	var fixtureAgents []string
	for _, row := range roster.Sessions {
		if row.Name == "source" {
			fixtureAgents = row.Agents
			break
		}
	}
	if !slices.Equal(fixtureAgents, []string{"user", "worker"}) {
		t.Fatalf("source fixture has the wrong seats: %v", fixtureAgents)
	}
	t.Logf("worker-only source and cross-session questions verified before tmux")
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed; fixture setup passed, native execution proof still required")
	}
	project := f.model.Dir
	xdg := t.TempDir()
	socketDir, err := os.MkdirTemp("/tmp", "board-resume-proof-")
	if err != nil {
		t.Fatal(err)
	}
	canonicalSocketDir, err := filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	runner := f.env.Run.(execRunner)
	runner.amqEnv = append(runner.amqEnv, "XDG_STATE_HOME="+xdg, "TMUX_TMPDIR="+socketDir)
	f.env.Run = runner
	f.run = func(args ...string) []byte {
		t.Helper()
		raw, err := runner.Run(t.Context(), project, append([]string{"amq"}, args...))
		if err != nil {
			t.Fatalf("amq %s: %v\n%s", args[0], err, raw)
		}
		return raw
	}
	socketPath := func(dir string) string { return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default") }
	stopServer := func() {
		socket := socketPath(socketDir)
		if _, err := os.Stat(socket); os.IsNotExist(err) {
			return
		}
		command := exec.Command("tmux", "kill-server")
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "TMUX_TMPDIR=" + socketDir}
		if out, err := command.CombinedOutput(); err != nil {
			// A stale private socket can outlive its server. Only the exact
			// already-stopped reply at its logical or canonical path is expected.
			message := strings.TrimSpace(string(out))
			if message == "no server running on "+socket || message == "no server running on "+socketPath(canonicalSocketDir) {
				return
			}
			t.Errorf("stop private tmux server: %v, %s", err, out)
		}
	}
	t.Cleanup(stopServer)

	identity, err := fsq.SnapshotDeliveryRoot(f.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.rootDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	store, err := launch.OpenTrustStore(filepath.Join(xdg, "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	adapter := launch.NewClaudeAdapter(launch.ClaudeProvider)
	freshPlan, err := adapter.PlanFresh(launch.PlanRequest{Handle: "worker", Session: "source", ProjectRoot: project, Cwd: project, LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e8a1", Named: true, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	freshPlan.Execution = &launch.PrepareExecutionOptions{Named: true}
	replaceBoardLaunchTrust(t, store, root, launch.Plan{Version: launch.PlanVersion, Agents: []launch.AgentPlan{freshPlan}})
	f.run("launch", "--session", "source", "--launcher", "tmux", "--json")
	type conversationRow struct {
		Handle string `json:"handle"`
		ID     string `json:"id"`
		State  string `json:"state"`
		Source string `json:"source"`
	}
	var listed struct {
		Sessions []struct {
			Name          string            `json:"name"`
			Agents        []string          `json:"agents"`
			Conversations []conversationRow `json:"conversations"`
		} `json:"sessions"`
	}
	// Review of PR #2056: the backend can return before the execution
	// wrapper saves the minted ID. Wait for that durable acknowledgement.
	var conversation conversationRow
	var sourceAgents []string
	deadline := time.Now().Add(3 * time.Second)
	for {
		listed.Sessions = nil
		raw := f.run("session", "list", "--json")
		if err := json.Unmarshal(raw, &listed); err != nil {
			t.Fatalf("decode saved conversations: %v: %s", err, raw)
		}
		for _, session := range listed.Sessions {
			if session.Name != "source" || len(session.Conversations) != 1 {
				continue
			}
			sourceAgents = append([]string{}, session.Agents...)
			row := session.Conversations[0]
			if row.Handle == "worker" && row.ID != "" && row.State == "ready" && row.Source == "launch" {
				conversation = row
				break
			}
		}
		if conversation.ID != "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if conversation.ID == "" {
		t.Fatalf("source has no ready launch conversation after ack wait: %+v", listed)
	}
	if !slices.Equal(sourceAgents, []string{"user", "worker"}) {
		t.Fatalf("source inherited a seat outside the worker-only launch: %v", sourceAgents)
	}
	stopServer()
	// Review of PR #2056 CI: this preflight must use the named-session
	// pin, not the base-root runner with an empty session pin.
	_, launchEnv, err := resolveBoardSelection(t.Context(), f.env, boardSelection{session: "source", me: "user"})
	if err != nil {
		t.Fatal(err)
	}
	closePreview, err := ownerLaunchClosePreview(t.Context(), launchEnv.Run, launchEnv.Dir, "source")
	if err != nil || closePreview.Outcome != "would_close" || closePreview.Generation == nil || *closePreview.Generation == "" {
		t.Fatalf("close preview = %+v, %v", closePreview, err)
	}
	state := refreshFixtureLaunchSnapshot(t, f)
	published := fixtureLaunchSession(t, state, "source")
	if published.Close == nil || published.Close.Outcome != "would_close" || published.Close.Generation == "" || published.Close.Generation != *closePreview.Generation || published.Close.ClosedAt != nil {
		t.Fatalf("pre-close publication = %+v", published)
	}
	q := board.AnswerRequest{Action: board.ActionCloseSession, ActionID: ownerSendTestID("A-000000000031"), Session: "source", Generation: published.Close.Generation}
	if result := submitOwnerLaunch(t.Context(), f.store, f.env, state, q, func(_ context.Context) bool { return true }); result.Reason != "" || result.Outcome != "closed" {
		t.Fatalf("board close = %+v", result)
	}
	state = refreshFixtureLaunchSnapshot(t, f)
	published = fixtureLaunchSession(t, state, "source")
	if published.Close == nil || published.Close.Outcome != "already_closed" || published.Close.Binding != "absent" || published.Close.ClosedAt == nil || published.Close.ClosedAt.IsZero() || published.Close.ClosedAt.Location() != time.UTC {
		t.Fatalf("post-close publication = %+v", published)
	}
	if !slices.ContainsFunc(f.model.LaunchSessions, func(session board.SessionInfo) bool { return session.Name == "source" }) {
		for _, result := range state.Input.Results {
			if result.Name == "amq" && result.Result.AMQ != nil {
				t.Fatalf("closed team is not a managed launch: model sessions=%+v, launches=%+v, source sessions=%+v, conversations=%+v, roster=%+v", f.model.Sessions, f.model.LaunchSessions, result.Result.AMQ.Sessions, result.Result.AMQ.Conversations, result.Result.Roster)
			}
		}
		t.Fatalf("closed team is not a managed launch: model sessions=%+v, launches=%+v", f.model.Sessions, f.model.LaunchSessions)
	}
	resumePlan, err := adapter.PlanResume(launch.ResumeRequest{PlanRequest: launch.PlanRequest{Handle: "worker", ProjectRoot: project, Session: "source", Cwd: project, LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e8a2", ResumePolicy: launch.ResumeEnabled}, Conversation: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: conversation.ID}})
	if err != nil {
		t.Fatal(err)
	}
	replaceBoardLaunchTrust(t, store, root, launch.Plan{Version: launch.PlanVersion, Agents: []launch.AgentPlan{resumePlan}})
	q = board.AnswerRequest{Action: board.ActionResumeSession, ActionID: ownerSendTestID("A-000000000032"), Session: "source"}
	if result := submitOwnerLaunch(t.Context(), f.store, f.env, state, q, func(_ context.Context) bool { return true }); result.Reason != "" || result.Outcome != "started" {
		t.Fatalf("board resume = %+v", result)
	}
	var log []byte
	deadline = time.Now().Add(3 * time.Second)
	for {
		log, err = os.ReadFile(providerLog)
		if err == nil && strings.Contains(string(log), "--resume "+conversation.ID) {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil || !strings.Contains(string(log), "--session-id "+conversation.ID) || !strings.Contains(string(log), "--resume "+conversation.ID) {
		t.Fatalf("provider argv after resume wait = %q, %v", log, err)
	}
}

func fixtureLaunchSession(t *testing.T, state board.Snapshot, name string) board.SessionInfo {
	t.Helper()
	for _, result := range state.Input.Results {
		if result.Name != "amq" || result.Result.AMQ == nil {
			continue
		}
		for _, session := range result.Result.AMQ.Sessions {
			if session.Name == name {
				return session
			}
		}
	}
	t.Fatalf("session %q missing from publication", name)
	return board.SessionInfo{}
}

func replaceBoardLaunchTrust(t *testing.T, store *launch.TrustStore, root *fsq.DeliveryRoot, plan launch.Plan) {
	t.Helper()
	digest, err := launch.ExecutionTrustDigestWithAuthority(plan, "source", root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
}
