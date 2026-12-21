package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type boardOwnerIdentity struct {
	name string
	env  []string
}

func boardOwnerIdentities(base string) []boardOwnerIdentity {
	return []boardOwnerIdentity{
		{name: "coder pin", env: []string{"AM_ME=coder"}},
		{name: "set empty pin", env: []string{"AM_ME="}},
		{name: "noncanonical pin", env: []string{"AM_ME= lead"}},
		{name: "Claude marker", env: []string{"CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "Claude product marker", env: []string{"CLAUDECODE=1"}},
		{name: "Claude child marker", env: []string{"CLAUDE_CODE_CHILD_SESSION=agent-session"}},
		{name: "AI agent marker", env: []string{"AI_AGENT=agent-session"}},
		{name: "Codex marker", env: []string{"CODEX_THREAD_ID=agent-session"}},
		{name: "Pi marker", env: []string{"AMQ_PI_SESSION_ID=agent-session"}},
		{name: "owner pin in agent session", env: []string{"AM_ME=" + thread.HumanHandle, "CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "managed owner pin", env: []string{"AMQ_MANAGED_SESSION=1", "AM_ME=" + thread.HumanHandle, "AM_BASE_ROOT=" + base, "AM_SESSION="}},
		{name: "managed pin without AM_ME", env: []string{"AM_BASE_ROOT=" + base, "AM_SESSION="}},
		{name: "session root pin", env: []string{"AM_ROOT=" + filepath.Join(base, "source")}},
	}
}

func testBoardOwnerCommandsEnforceOwnerProofIdentity(t *testing.T, identities []boardOwnerIdentity) {
	testBoardOwnerCommandsEnforceOwnerProofIdentityRange(t, identities, 0, 8)
}
func testBoardOwnerCommandsEnforceOwnerProofIdentityRange(t *testing.T, identities []boardOwnerIdentity, firstCommand, lastCommand int) {
	boardExe, _, err := buildTeamBoardCLI(t.Context(), t)
	if err != nil {
		t.Fatalf("build amq-board: %v", err)
	}
	amqExe := buildAnswerCLI(t)
	fixture := newAnswerFixture(t, amqExe, "")
	base := fixture.store.BaseRoot
	home := t.TempDir()
	for _, env := range fixture.env.Run.(execRunner).amqEnv {
		if value, ok := strings.CutPrefix(env, "HOME="); ok {
			home = value
		}
	}
	commands := []struct {
		name string
		args []string
	}{
		{name: "dismiss", args: []string{"dismiss", "--message", fixture.key}},
		{name: "attach", args: []string{"attach", "--task", "fresh-123", "--message", fixture.key}},
		{name: "detach", args: []string{"detach", "--task", "fresh-123", "--message", fixture.key}},
		{name: "cancel", args: []string{"cancel", "--scope", "action", "--message", fixture.key}},
		{name: "reopen", args: []string{"reopen", "--scope", "action", "--message", fixture.key}},
		{name: "bind-claude-list", args: []string{"bind-claude-list", "--home", home, "--list", "fixture-list"}},
		{name: "unbind-claude-list", args: []string{"unbind-claude-list", "--binding-key", "fixture-binding"}},
		{name: "retro assign", args: []string{"retro", "--assign", "closed", "--target", "2", "--owner", "worker"}},
	}
	run := func(home string, env []string, args []string) (int, string) {
		t.Helper()
		command := exec.Command(boardExe, args...)
		command.Dir = fixture.projectDir
		// The board child must use the test-built AMQ, never an installed one.
		path := filepath.Dir(amqExe) + string(os.PathListSeparator) + os.Getenv("PATH")
		command.Env = append([]string{"HOME=" + home, "PATH=" + path, "AMQ_NO_UPDATE_CHECK=1", "AM_ROOT=" + base}, env...)
		output, err := command.CombinedOutput()
		if err == nil {
			return 0, string(output)
		}
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), string(output)
		}
		t.Fatalf("run %v: %v", args, err)
		return -1, ""
	}
	if len(identities) == 0 {
		identities = boardOwnerIdentities(fixture.store.BaseRoot)
	}
	if t.Name() == "TestBoardOwnerCommandsEnforceOwnerProofIdentitySessionRoot" {
		identities = identities[len(identities)-1:]
	}
	for _, identity := range identities {
		for _, command := range commands[firstCommand:lastCommand] {
			t.Run(identity.name+"/"+command.name, func(t *testing.T) {
				freshHome := t.TempDir()
				before := boardOwnerTreeDigest(t, base)
				beforeHome := boardOwnerTreeDigest(t, freshHome)
				code, output := run(freshHome, identity.env, command.args)
				after := boardOwnerTreeDigest(t, base)
				afterHome := boardOwnerTreeDigest(t, freshHome)
				if code != 5 || before != after || beforeHome != afterHome {
					t.Fatalf("exit=%d queue_changed=%v home_changed=%v output=%s", code, before != after, beforeHome != afterHome, output)
				}
			})
		}
	}
	for _, args := range [][]string{
		{"dismiss", "--message", fixture.key},
		{"reopen", "--scope", "action", "--message", fixture.key},
	} {
		// The fixture store reads its host ID from the test process HOME.
		if code, output := run(os.Getenv("HOME"), nil, args); code != 0 {
			t.Fatalf("plain owner terminal %v: exit=%d output=%s", args, code, output)
		}
	}
}

func TestBoardOwnerActionSeamsEnforceOwnerProofIdentity(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	identities := boardOwnerIdentities(fixture.store.BaseRoot)
	for _, identity := range identities {
		for _, seam := range []string{"answer", "owner action", "launch"} {
			t.Run(identity.name+"/"+seam, func(t *testing.T) {
				clearBoardOwnerIdentity(t)
				t.Setenv("AM_ROOT", fixture.store.BaseRoot)
				for _, env := range identity.env {
					key, value, _ := strings.Cut(env, "=")
					t.Setenv(key, value)
				}
				id := ownerSendTestID("A-0000000000aa")
				q := board.AnswerRequest{Action: "answer", Item: fixture.key, Text: "Later", ActionID: id}
				var result board.AnswerResult
				switch seam {
				case "answer":
					result = submitAnswer(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
				case "owner action":
					q = board.AnswerRequest{Action: board.ActionSendHandle, Handle: "worker", Kind: "question", Text: "must not send", ActionID: id}
					exec := func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
						t.Fatal("owner action executed after an identity refusal")
						return nil, nil
					}
					result = runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, q, ownerSendSpec(), exec, func(context.Context) bool { return true })
				case "launch":
					q = ownerLaunchTestQuestion(board.ActionCloseSession, id, "")
					q.Session = "source"
					result = submitOwnerLaunch(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
				}
				if result.Reason != boardOwnerIdentityRefusal || strings.Contains(result.Reason, fixture.store.BaseRoot) {
					t.Fatalf("refusal is not the public owner-proof guard: %+v", result)
				}
				if seam != "answer" {
					if _, found, err := fixture.store.LookupOwnerAction(q); err != nil || found {
						t.Fatalf("identity refusal reserved an action: found=%v err=%v", found, err)
					}
				}
			})
		}
	}
}

func TestBoardOwnerHTTPActionsEnforceOwnerProofIdentity(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	identities := boardOwnerIdentities(fixture.store.BaseRoot)
	id := ownerSendTestID("A-0000000000aa")
	awayPayload := fmt.Sprintf(`{"started_at":%q,"until":%q}`, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
	awayReturnPayload := `{"id":"away-id"}`
	actions := []map[string]string{
		{"action": "add-order", "text": "must not write"},
		{"action": board.ActionStartAway, "payload": awayPayload},
		{"action": board.ActionReturnAway, "payload": awayReturnPayload},
		{"action": "withdraw-order", "item": fixture.key},
		{"action": "answer", "item": fixture.key, "option": "Later"},
		{"action": "overrule", "item": fixture.key, "option": "Today"},
		{"action": board.ActionSendHandle, "action_id": id, "handle": "worker", "kind": "todo", "text": "must not send"},
		{"action": board.ActionCloseSession, "action_id": id, "session": "source", "generation": "generation-1"},
		{"action": board.ActionResumeSession, "action_id": id, "session": "source"},
		{"action": board.ActionDispatchAssign, "action_id": id, "item": "proj-1", "handle": "worker", "text": "must not assign"},
		{"action": board.ActionDispatchReopen, "action_id": id, "item": "proj-1", "handle": "worker", "text": "must not reopen"},
		{"action": board.ActionDispatchMove, "action_id": id, "item": "proj-1", "handle": "worker", "reason": "must not move"},
		{"action": board.ActionDispatchFinish, "action_id": id, "item": "proj-1", "disposition": "done", "reason": "must not finish"},
		{"action": board.ActionInstructionDone, "action_id": id, "item": "capture-1", "expect": "promote-1"},
		{"action": board.ActionInstructionDrop, "action_id": id, "item": "capture-1", "expect": "promote-1"},
		{"action": board.ActionInstructionAgain, "action_id": id, "item": "capture-1", "expect": "promote-1"},
		{"action": board.ActionGateDeny, "action_id": id, "item": "g-0123456789abcdef0123456789abcdef"},
		{"action": board.ActionInstructionAccept, "action_id": id, "item": "capture-1", "expect": "deviation-1"},
	}
	for _, identity := range identities {
		for _, fields := range actions {
			t.Run(identity.name+"/"+fields["action"], func(t *testing.T) {
				clearBoardOwnerIdentity(t)
				t.Setenv("AM_ROOT", fixture.store.BaseRoot)
				for _, env := range identity.env {
					key, value, _ := strings.Cut(env, "=")
					t.Setenv(key, value)
				}
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
				response := fixture.serve(fixture.request(string(body)))
				after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
				var result board.AnswerResult
				if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
					t.Fatal(err)
				}
				if response.Code != 403 || result.Reason != boardOwnerIdentityRefusal || strings.Contains(result.Reason, fixture.store.BaseRoot) || before != after {
					t.Fatalf("HTTP=%d changed=%v result=%+v", response.Code, before != after, result)
				}
			})
		}
	}
	t.Run("identity refusal is logged without paths", func(t *testing.T) {
		clearBoardOwnerIdentity(t)
		t.Setenv("AM_ROOT", fixture.store.BaseRoot)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		fixture.log.Reset()
		id := ownerSendTestID("A-0000000000ae")
		response := fixture.serve(fixture.request(ownerSendBody(id, "must not send")))
		logged := fixture.log.String()
		want := "owner-proof action=" + id + " op=send.handle cause=agent-identity"
		if response.Code != 403 || !strings.Contains(logged, want) || strings.Contains(logged, fixture.store.BaseRoot) {
			t.Fatalf("HTTP=%d log=%q", response.Code, logged)
		}
	})
}

func TestBoardOwnerSavedActionReplayEnforcesOwnerProofIdentity(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	sendID := ownerSendTestID("A-0000000000aa")
	if response := fixture.serve(fixture.request(ownerSendBody(sendID, "owner saved request"))); response.Code != 200 {
		t.Fatalf("seed owner send: HTTP %d: %s", response.Code, response.Body.String())
	}
	closeQuery := ownerLaunchTestQuestion(board.ActionCloseSession, "A-0000000000ab", "generation-1")
	closeQuery.Session = "source"
	if _, found, err := fixture.store.ReserveOwnerAction(closeQuery, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve owner close: found=%v err=%v", found, err)
	}
	closeResult := board.AnswerResult{ActionID: closeQuery.ActionID, ID: closeQuery.ActionID, Recipient: closeQuery.Session, Outcome: "closed", OK: true}
	if err := fixture.store.CommitOwnerAction(closeQuery, board.OwnerActionPending, board.OwnerLaunchDone, closeResult, nil, true); err != nil {
		t.Fatal(err)
	}
	closeBody, err := json.Marshal(map[string]string{
		"action": closeQuery.Action, "action_id": closeQuery.ActionID,
		"session": closeQuery.Session, "generation": closeQuery.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	replays := []struct {
		name, actionID, body string
	}{
		{name: "send.handle", actionID: sendID, body: ownerSendBody(sendID, "owner saved request")},
		{name: "close.session", actionID: closeQuery.ActionID, body: string(closeBody)},
	}
	for _, identity := range boardOwnerIdentities(fixture.store.BaseRoot) {
		for _, replay := range replays {
			t.Run(identity.name+"/"+replay.name, func(t *testing.T) {
				clearBoardOwnerIdentity(t)
				t.Setenv("AM_ROOT", fixture.store.BaseRoot)
				for _, env := range identity.env {
					key, value, _ := strings.Cut(env, "=")
					t.Setenv(key, value)
				}
				before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
				response := fixture.serve(fixture.request(replay.body))
				after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
				var result board.AnswerResult
				if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
					t.Fatal(err)
				}
				if response.Code != 200 || !result.Replayed || result.ID == "" || result.ActionID != replay.actionID || before != after {
					t.Fatalf("saved replay HTTP=%d changed=%v result=%+v", response.Code, before != after, result)
				}
			})
		}
	}
	t.Run("seat check precedes saved replay", func(t *testing.T) {
		clearBoardOwnerIdentity(t)
		t.Setenv("AM_ROOT", fixture.store.BaseRoot)
		pinned := fixture.env
		runner := pinned.Run.(execRunner)
		runner.initialActor = "coder"
		pinned.Run = runner
		live := board.Live{WriteToken: "fixture-write-authority", AnswerNotice: ownerAnswerNotice(pinned), Submit: ownerAnswer(t.Context(), fixture.store, pinned), Gate: ownerGate(t.Context(), fixture.store, pinned, nil), Now: time.Now,
			Load:  func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
			Build: func(context.Context, board.FileConfig) board.Model { return fixture.model },
			Logf:  func(format string, args ...any) { fmt.Fprintf(&fixture.log, format, args...) }}
		live.Refresh(t.Context())
		handler := live.Handler("read", actionHost)
		before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, fixture.request(ownerSendBody(sendID, "owner saved request")))
		after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		var result board.AnswerResult
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		if response.Code != 409 || result.Replayed || !strings.Contains(result.Reason, "board pinned to seat coder") || before != after {
			t.Fatalf("seat replay HTTP=%d changed=%v result=%+v", response.Code, before != after, result)
		}
	})
	t.Run("ID conflict precedes identity refusal", func(t *testing.T) {
		clearBoardOwnerIdentity(t)
		t.Setenv("AM_ROOT", fixture.store.BaseRoot)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		response := fixture.serve(fixture.request(ownerSendBody(sendID, "conflicting request")))
		after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		if response.Code != 409 || !strings.Contains(response.Body.String(), "another request") || before != after {
			t.Fatalf("ID conflict HTTP=%d changed=%v body=%s", response.Code, before != after, response.Body.String())
		}
	})
	t.Run("pending recovery remains refused", func(t *testing.T) {
		pending := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-0000000000ad"), Handle: "worker", Kind: "todo", Text: "pending recovery"}
		if _, found, err := fixture.store.ReserveOwnerAction(pending, board.OwnerActionPending); err != nil || found {
			t.Fatalf("reserve pending action: found=%v err=%v", found, err)
		}
		clearBoardOwnerIdentity(t)
		t.Setenv("AM_ROOT", fixture.store.BaseRoot)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		response := fixture.serve(fixture.request(ownerSendBody(pending.ActionID, pending.Text)))
		after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		if response.Code != 403 || !strings.Contains(response.Body.String(), "owner terminal identity check refused the write") || before != after {
			t.Fatalf("pending recovery HTTP=%d changed=%v body=%s", response.Code, before != after, response.Body.String())
		}
	})
	t.Run("explicit child environment", func(t *testing.T) {
		clearBoardOwnerIdentity(t)
		t.Setenv("AM_ROOT", fixture.store.BaseRoot)
		runner := fixture.env.Run.(execRunner)
		runner.amqEnv = append(runner.amqEnv, "CLAUDE_CODE_SESSION_ID=agent-session")
		fixture.env.Run = runner
		submit := ownerAnswer(t.Context(), fixture.store, fixture.env)
		saved := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: sendID, Handle: "worker", Kind: "todo", Text: "owner saved request"}
		before := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		replay := submit(t.Context(), saved)
		if !replay.Replayed || replay.ActionID != sendID {
			t.Fatalf("child saved replay result=%+v", replay)
		}
		saved.ActionID = ownerSendTestID("A-0000000000ac")
		saved.Text = "new agent write"
		refusal := submit(t.Context(), saved)
		after := boardOwnerTreeDigest(t, fixture.store.BaseRoot)
		if refusal.Reason != boardOwnerIdentityRefusal || before != after {
			t.Fatalf("child new mutation changed=%v result=%+v", before != after, refusal)
		}
	})
}

func TestBoardOwnerProofUsesPreRoutingRootForNamedSession(t *testing.T) {
	fixture := newAnswerFixtureMode(t, buildAnswerCLI(t), "", true, false, "named_session")
	t.Setenv("AM_ROOT", fixture.store.BaseRoot)
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: "overrule", Item: fixture.key, Option: "Today"}
	result := submitAnswer(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
	if result.Reason != "" {
		t.Fatalf("pre-routing base pin refused the named-session answer: %s", result.Reason)
	}
}

func boardOwnerTreeDigest(t *testing.T, root string) string {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%s\x00", rel)
		_, _ = hash.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func TestBoardOwnerCommandsEnforceOwnerProofIdentityCoderPin(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentityRange(t, boardOwnerIdentities(t.TempDir())[:1], 0, 7)
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityCoderPinRetro(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentityRange(t, boardOwnerIdentities(t.TempDir())[:1], 7, 8)
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityEmptyPin(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, boardOwnerIdentities(t.TempDir())[1:2])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityNoncanonicalAndClaude(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, boardOwnerIdentities(t.TempDir())[2:4])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityClaudeChildren(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, boardOwnerIdentities(t.TempDir())[4:6])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityAgentMarkers(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, boardOwnerIdentities(t.TempDir())[6:8])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityPiAndAgentPin(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, boardOwnerIdentities(t.TempDir())[8:10])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentityManaged(t *testing.T) {
	identities := boardOwnerIdentities(t.TempDir())
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, identities[10:12])
}
func TestBoardOwnerCommandsEnforceOwnerProofIdentitySessionRoot(t *testing.T) {
	testBoardOwnerCommandsEnforceOwnerProofIdentity(t, nil)
}
