package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestBoardOwnerCommandsEnforceOwnerProofIdentity(t *testing.T) {
	boardExe := filepath.Join(t.TempDir(), "amq-board")
	if output, err := exec.Command("go", "build", "-o", boardExe, ".").CombinedOutput(); err != nil {
		t.Fatalf("build amq-board: %v: %s", err, output)
	}
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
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
	}
	identities := []struct {
		name string
		env  []string
	}{
		{name: "coder pin", env: []string{"AM_ME=coder"}},
		{name: "set empty pin", env: []string{"AM_ME="}},
		{name: "noncanonical pin", env: []string{"AM_ME= lead"}},
		{name: "Claude marker", env: []string{"CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "Codex marker", env: []string{"CODEX_THREAD_ID=agent-session"}},
		{name: "Pi marker", env: []string{"AMQ_PI_SESSION_ID=agent-session"}},
		{name: "owner pin in agent session", env: []string{"AM_ME=" + thread.HumanHandle, "CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "managed pin without AM_ME", env: []string{"AM_BASE_ROOT=" + base, "AM_SESSION="}},
	}
	run := func(env []string, args []string) (int, string) {
		t.Helper()
		command := exec.Command(boardExe, args...)
		command.Dir = fixture.projectDir
		command.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1", "AM_ROOT=" + base}, env...)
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
	for _, identity := range identities {
		for _, command := range commands {
			t.Run(identity.name+"/"+command.name, func(t *testing.T) {
				before := boardOwnerTreeDigest(t, base)
				code, output := run(identity.env, command.args)
				after := boardOwnerTreeDigest(t, base)
				if code != 5 || before != after {
					t.Fatalf("exit=%d changed=%v output=%s", code, before != after, output)
				}
			})
		}
	}
	for _, args := range [][]string{
		{"dismiss", "--message", fixture.key},
		{"reopen", "--scope", "action", "--message", fixture.key},
	} {
		if code, output := run(nil, args); code != 0 {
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
	identities := []struct {
		name string
		env  []string
	}{
		{name: "coder pin", env: []string{"AM_ME=coder"}},
		{name: "set empty pin", env: []string{"AM_ME="}},
		{name: "noncanonical pin", env: []string{"AM_ME= lead"}},
		{name: "Claude marker", env: []string{"CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "Codex marker", env: []string{"CODEX_THREAD_ID=agent-session"}},
		{name: "Pi marker", env: []string{"AMQ_PI_SESSION_ID=agent-session"}},
		{name: "owner pin in agent session", env: []string{"AM_ME=" + thread.HumanHandle, "CLAUDE_CODE_SESSION_ID=agent-session"}},
		{name: "managed pin without AM_ME", env: []string{"AM_BASE_ROOT=" + fixture.store.BaseRoot, "AM_SESSION="}},
	}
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
				if result.Reason == "" {
					t.Fatalf("identity was accepted: %+v", result)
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
