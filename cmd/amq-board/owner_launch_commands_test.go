//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/fsnotify/fsnotify"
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
	if err := os.WriteFile(providerLog, nil, 0600); err != nil {
		t.Fatal(err)
	}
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
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	runner := f.env.Run.(execRunner)
	runner.amqEnv = append(runner.amqEnv, "PATH="+bin+string(os.PathListSeparator)+boardTestPathWithoutProviders(t), "XDG_STATE_HOME="+xdg, "TMUX_TMPDIR="+socketDir)
	f.env.Run = runner
	f.run = func(args ...string) []byte {
		t.Helper()
		raw, err := runner.Run(t.Context(), project, append([]string{"amq"}, args...))
		if err != nil {
			t.Fatalf("amq %s: %v\n%s", args[0], err, raw)
		}
		return raw
	}
	stopServer := func() {
		stopPrivateTmuxServer(t, socketDir)
		// CI run 48942138117: killing the tmux server removes its socket before
		// the worker's `amq coop exec` process and its wake helper finish their
		// shutdown writes into source/agents/worker. TempDir removal then raced
		// those late writes (unlinkat: directory not empty). Wait for every
		// process still holding this fixture's queue root before returning so the
		// fixture tempdir is removed only after the writers have exited.
		waitForWorkerProcessesExit(t, f.rootDir)
	}
	t.Cleanup(stopServer)
	// CI run 51739509182: the launch did not confirm the worker, and the log
	// did not say why. This cleanup runs before the server stops.
	t.Cleanup(func() {
		if t.Failed() {
			logBoardLaunchState(t, socketDir, f.rootDir, "worker")
		}
	})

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
	// CI 49193477431 (2hry): the session-list loop expired before the
	// launcher acknowledged the minted ID. Mint saves the ready record
	// before exec, so the provider argv is a barrier for a single list read.
	fresh := waitForProviderArgv(t, providerLog, 1)
	var conversation conversationRow
	var sourceAgents []string
	raw := f.run("session", "list", "--json")
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatalf("decode saved conversations: %v: %s", err, raw)
	}
	for _, session := range listed.Sessions {
		if session.Name != "source" || len(session.Conversations) != 1 {
			continue
		}
		sourceAgents = session.Agents
		row := session.Conversations[0]
		if row.Handle == "worker" && row.ID != "" && row.State == "ready" && row.Source == "launch" {
			conversation = row
		}
		break
	}
	if conversation.ID == "" {
		t.Fatalf("source has no ready launch conversation after ack wait: %+v", listed)
	}
	if !slices.Equal(sourceAgents, []string{"user", "worker"}) {
		t.Fatalf("source inherited a seat outside the worker-only launch: %v", sourceAgents)
	}
	if !hasProviderID(fresh[0], "--session-id", conversation.ID) {
		t.Fatalf("fresh provider argv %q does not match conversation %q", fresh, conversation.ID)
	}
	stopServer()
	// Review of PR #2056 CI: this preflight must use the named-session
	// pin, not the base-root runner with an empty session pin.
	_, launchEnv, err := resolveBoardSelection(t.Context(), f.env, boardSelection{session: "source", me: "user"})
	if err != nil {
		t.Fatal(err)
	}
	closePreview, err := waitForWouldClose(t, t.Context(), func(ctx context.Context) (ownerLaunchCloseReport, error) {
		return ownerLaunchClosePreview(ctx, launchEnv.Run, launchEnv.Dir, "source")
	}, func() { logBoardCloseHarnessHolders(t, root, "worker") })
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
	log := waitForProviderArgv(t, providerLog, 2)
	if log[0] != fresh[0] || !hasProviderID(log[1], "--resume", conversation.ID) {
		t.Fatalf("provider argv after resume = %q, want fresh and resumed ID %q", log, conversation.ID)
	}
}

func hasProviderID(line, flag, id string) bool {
	args := strings.Fields(line)
	i := slices.Index(args, flag)
	return i >= 0 && i+1 < len(args) && args[i+1] == id
}

func waitForProviderArgv(t *testing.T, path string, count int) []string {
	t.Helper()
	watch, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	if err := watch.Add(path); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	// Subscribe before reading so a write racing the first read cannot be lost.
	for {
		log, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(log), "\n") >= count {
			return strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
		}
		select {
		case _, ok := <-watch.Events:
			if !ok {
				t.Fatal("provider log watch closed")
			}
		case err := <-watch.Errors:
			t.Fatalf("watch provider log: %v", err)
		case <-ctx.Done():
			t.Fatalf("provider argv waiting for line %d = %q: %v", count, log, ctx.Err())
		}
	}
}

func TestStopPrivateTmuxServerWaitsForStoppedServer(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	t.Setenv("HOME", t.TempDir())
	socketDir, err := os.MkdirTemp("/tmp", "board-tmux-stop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	bin := t.TempDir()
	socket := boardNativeTmuxSocketPath(socketDir)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(socketDir, "calls")
	firstQuery := filepath.Join(socketDir, "first-query")
	// CI run 48478081398 exposed this in-flight server exit. Only the later
	// exact endpoint-specific response means the private server is stopped.
	script := fmt.Sprintf(`#!/bin/sh
socket=%s
calls=%s
first_query=%s
case "$1" in
kill-server)
  printf 'kill-server\n' >> "$calls"
  exit 0
  ;;
has-session)
  printf 'has-session\n' >> "$calls"
  if [ ! -e "$first_query" ]; then
    : > "$first_query"
    printf 'server exited unexpectedly\n'
    exit 1
  fi
  rm -- "$socket"
  printf 'no server running on %%s\n' "$socket"
  exit 1
  ;;
esac
exit 2
`, strconv.Quote(socket), strconv.Quote(calls), strconv.Quote(firstQuery))
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stopPrivateTmuxServer(t, socketDir)
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	commands := strings.Fields(string(got))
	if !slices.Equal(commands, []string{"kill-server", "has-session", "has-session"}) {
		t.Fatalf("commands = %v, want one kill and a second probe after the transient exit", commands)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("private socket still exists after the stopped response: %v", err)
	}
}

func stopPrivateTmuxServer(t *testing.T, socketDir string) {
	t.Helper()
	socket := boardNativeTmuxSocketPath(socketDir)
	canonicalDir, err := filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatalf("resolve private tmux directory: %v", err)
	}
	canonicalSocket := boardNativeTmuxSocketPath(canonicalDir)
	stopped := func(out []byte) bool {
		message := strings.TrimSpace(string(out))
		return message == "no server running on "+socket || message == "no server running on "+canonicalSocket
	}
	run := func(action string) ([]byte, error) {
		command := exec.Command("tmux", action)
		// Keep the fixture's private HOME without inheriting queue context.
		command.Env = []string{
			"HOME=" + os.Getenv("HOME"),
			"PATH=" + os.Getenv("PATH"),
			"TMUX_TMPDIR=" + socketDir,
		}
		return command.CombinedOutput()
	}
	if _, err := os.Stat(socket); os.IsNotExist(err) {
		return
	} else if err != nil {
		t.Errorf("stat private tmux socket: %v", err)
		return
	}
	if out, err := run("kill-server"); err != nil {
		if stopped(out) {
			return
		}
		t.Errorf("stop private tmux server: %v, %s", err, out)
		return
	}
	// kill-server can return while its private daemon and panes are still
	// exiting. Do not issue another kill during that shutdown. A fresh probe
	// must prove the exact already-stopped endpoint, or socket removal.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(socket); os.IsNotExist(err) {
			return
		} else if err != nil {
			t.Errorf("stat private tmux socket after stop: %v", err)
			return
		}
		out, err := run("has-session")
		if err != nil && stopped(out) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("private tmux server still active after kill-server: %v, %s", err, out)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// logBoardLaunchState prints what a failed launch left: the state and the text
// of each pane on the private server, and the execution ticket of the seat.
func logBoardLaunchState(t *testing.T, socketDir, rootDir, handle string) {
	t.Helper()
	tmux := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "tmux", args...)
		command.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "TMUX_TMPDIR=" + socketDir}
		out, err := command.CombinedOutput()
		if err != nil {
			return fmt.Sprintf("%s(%v)", out, err)
		}
		return string(out)
	}
	state := tmux("list-panes", "-a", "-F", "#{pane_id} pid=#{pane_pid} command=#{pane_current_command} dead=#{pane_dead} status=#{pane_dead_status} signal=#{pane_dead_signal}")
	t.Logf("pane state:\n%s", state)
	for _, line := range strings.Split(state, "\n") {
		if pane, _, ok := strings.Cut(line, " "); ok && strings.HasPrefix(pane, "%") {
			t.Logf("pane %s text:\n%s", pane, strings.TrimSpace(tmux("capture-pane", "-p", "-J", "-S", "-", "-t", pane)))
		}
	}
	ticket, err := os.ReadFile(launch.ExecutionTicketPath(rootDir, handle))
	t.Logf("execution ticket of %s (err=%v):\n%s", handle, err, ticket)
}

func boardNativeTmuxSocketPath(dir string) string {
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
}

// waitForWorkerProcessesExit blocks until the worker and wake-helper processes
// that reference the fixture's queue root have exited. The launched worker runs
// `amq coop exec --root <root>` and spawns an `amq wake --root <root>` helper;
// both write into the worker maildir during shutdown. The wait must outlast the
// wake helper's exit timeout so TempDir removal cannot race a late write.
func waitForWorkerProcessesExit(t *testing.T, rootDir string) {
	t.Helper()
	// wakeProcessExitTimeout is 5s; allow headroom for reaping.
	deadline := time.Now().Add(10 * time.Second)
	for {
		// pgrep -f matches the full command line against an ERE. QuoteMeta
		// escapes the root path's regex metacharacters so the temporary
		// directory name cannot over-match unrelated processes (pgrep -F is
		// fixed-string only on GNU; on macOS -F means pidfile, so it is not
		// portable). The root path is unique to this fixture, so any match is a
		// lingering worker/wake writer.
		pids := workerProcessPIDs(t, rootDir)
		if len(pids) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker processes still reference %s after stop (pids: %v)", rootDir, pids)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// workerProcessPIDs returns the sorted PIDs of processes whose command line
// references rootDir. pgrep exit 1 means no process matched and yields an empty
// slice; any other failure is fatal so a real pgrep error is never mistaken for
// the writers having exited.
func workerProcessPIDs(t *testing.T, rootDir string) []int {
	t.Helper()
	out, err := exec.Command("pgrep", "-f", "--", regexp.QuoteMeta(rootDir)).Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		// Matched; parse the PIDs below.
	case errors.As(err, &exitErr) && exitErr.ExitCode() == 1:
		return nil
	default:
		t.Fatalf("pgrep for fixture queue root %s failed: %v (output %q)", rootDir, err, out)
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		pid, convErr := strconv.Atoi(field)
		if convErr != nil {
			t.Fatalf("unexpected pgrep pid %q for %s: %v", field, rootDir, convErr)
		}
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids
}

func waitForWouldClose(t *testing.T, ctx context.Context, preview func(context.Context) (ownerLaunchCloseReport, error), diagnose func()) (ownerLaunchCloseReport, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		report, err := preview(ctx)
		if err == nil && report.Outcome == "would_close" {
			return report, nil
		}
		select {
		case <-ctx.Done():
			if diagnose != nil {
				diagnose()
			}
			t.Fatalf("close preview = %+v, %v", report, err)
			return report, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestWouldClosePreviewWaitsForSeatSettlement(t *testing.T) {
	calls := 0
	report, err := waitForWouldClose(t, t.Context(), func(context.Context) (ownerLaunchCloseReport, error) {
		calls++
		outcome := "action_required"
		if calls == 3 {
			outcome = "would_close"
		}
		return ownerLaunchCloseReport{Outcome: outcome}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || report.Outcome != "would_close" {
		t.Fatalf("preview = %+v after %d calls, want would_close on the third call", report, calls)
	}
}

func logBoardCloseHarnessHolders(t *testing.T, root *fsq.DeliveryRoot, handle string) {
	t.Helper()
	ticket, err := launch.LoadExecutionTicket(root, handle)
	if err != nil {
		t.Logf("close preview ticket for %s: %v", handle, err)
		return
	}
	for _, item := range []struct {
		name   string
		holder *launch.HolderIdentity
	}{
		{name: "seat_exec", holder: ticket.SeatExecHolder()},
		{name: "provider", holder: ticket.ProviderProcess},
	} {
		if item.holder == nil {
			continue
		}
		state, why := launch.InspectHolder(*item.holder)
		t.Logf("close preview holder=%s pid=%d state=%q reason=%q", item.name, item.holder.PID, state, why)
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
