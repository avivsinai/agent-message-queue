package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Syntax checks passed commands that read or
// wrote a different queue. Execute the printed text with a poisoned parent
// routing environment so the command must establish its own route.
func TestPublicReadCommandsKeepTheirSession(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	f.run("send", "--root", filepath.Join(f.model.Dir, ".agent-mail", "source"), "--me", "worker", "--to", "asker", "--kind", "status", "--notify", "passive", "--thread", "publish", "--body", "Wrong session status")
	if len(f.model.Inbox.Decided) != 1 || f.model.Inbox.Decided[0].Read == nil {
		t.Fatalf("decided records = %+v", f.model.Inbox.Decided)
	}
	subdir := filepath.Join(f.projectDir, "nested", "read-location")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	poison := filepath.Join(f.model.Dir, ".agent-mail", "source")
	read := f.model.Inbox.Decided[0].Read.Command
	out, err := runPrintedCommand(t, read, subdir, poison, "", f.home)
	if err != nil {
		t.Fatalf("run read command: %v\n%s", err, out)
	}
	var entries []thread.Entry
	if err := json.Unmarshal(out, &entries); err != nil {
		t.Fatalf("read command output: %v\n%s", err, out)
	}
	if len(entries) != 1 || entries[0].ID != f.opener || strings.Contains(string(out), "Wrong session status") {
		t.Fatalf("read command selected the wrong session: %+v", entries)
	}

	show, ok := board.ShowThread(filepath.Join(f.model.Dir, ".agent-mail", "owner"), "owner", "publish")
	if !ok {
		t.Fatal("named show-thread action is unavailable")
	}
	out, err = runPrintedCommand(t, show.Command, subdir, poison, "", f.home)
	if err != nil || !strings.Contains(string(out), "Went with Later") || strings.Contains(string(out), "Wrong session status") {
		t.Fatalf("show thread selected the wrong session: %v\n%s", err, out)
	}
}

func TestPublicBaseAnswerRefusesAnotherProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		anotherProject bool
		wantExit       int
		wantAnswers    int
	}{
		{name: "project subfolder", wantAnswers: 1},
		{name: "another project", anotherProject: true, wantExit: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "")
			if len(f.model.Inbox.Items) != 1 || len(f.model.Inbox.Items[0].Answer) == 0 {
				t.Fatalf("inbox items = %+v", f.model.Inbox.Items)
			}
			dir := filepath.Join(f.projectDir, "nested", "answer-location")
			if tc.anotherProject {
				dir = initPublicCommandProject(t, f.home)
			}
			if !tc.anotherProject {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			poison := filepath.Join(f.model.Dir, "wrong-queue")
			out, err := runPrintedCommand(t, f.model.Inbox.Items[0].Answer[0].Command, dir, poison, "", f.home)
			if tc.wantExit != 0 {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != tc.wantExit || !strings.Contains(string(out), "run this from the project folder") {
					t.Fatalf("wrong-project answer: error=%v output=%s", err, out)
				}
			} else if err != nil {
				t.Fatalf("answer command: %v\n%s", err, out)
			}
			raw := f.run("thread", "--root", f.rootDir, "--id", "publish", "--agents", "asker", "--include-body", "--json")
			var entries []thread.Entry
			if err := json.Unmarshal(raw, &entries); err != nil {
				t.Fatal(err)
			}
			answers := 0
			for _, entry := range entries {
				if entry.Kind == format.KindAnswer && entry.From == thread.HumanHandle {
					answers++
				}
			}
			if answers != tc.wantAnswers {
				t.Fatalf("base answers = %d, want %d; entries=%+v", answers, tc.wantAnswers, entries)
			}
		})
	}
}

func TestPublicMessageActionsWriteTheirAddressedQueue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		base, foreign bool
	}{
		{name: "base", base: true},
		{name: "named session", session: "source"},
		{name: "base foreign project", base: true, foreign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, tc.base, "", func(f *answerFixture) {
				f.staticRouteValidation = true
			})
			action, ok := board.MessageAgent(filepath.Join(f.model.Dir, ".agent-mail"), tc.session, "worker")
			if !ok {
				t.Fatal("message action is unavailable")
			}
			dir := filepath.Join(f.projectDir, "nested", "send-location")
			if tc.foreign {
				dir = initPublicCommandProject(t, f.home)
			} else if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			poison := filepath.Join(f.model.Dir, ".agent-mail", "owner")
			out, err := runPrintedCommand(t, action.Command, dir, poison, "Copied command body", f.home)
			if tc.foreign {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "run this from the project folder") {
					t.Fatalf("foreign message command: %v\n%s", err, out)
				}
			} else if err != nil {
				t.Fatalf("message command: %v\n%s", err, out)
			}
			root := f.rootDir
			if tc.session != "" {
				root = filepath.Join(f.model.Dir, ".agent-mail", tc.session)
			}
			raw := f.run("list", "--root", root, "--me", "worker", "--new", "--json")
			var entries []struct{ From string }
			want := 1
			if tc.foreign {
				want = 0
			}
			if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != want || want == 1 && entries[0].From != "user" {
				t.Fatalf("delivered entries = %s, error %v", raw, err)
			}
			if tc.foreign {
				raw := f.run("list", "--root", filepath.Join(dir, ".agent-mail"), "--me", "worker", "--new", "--json")
				if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 0 {
					t.Fatalf("foreign queue received the send = %s, error %v", raw, err)
				}
			}
		})
	}
}

func TestWebAnswerCheckThreadExecutesInAnswerSession(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	f.run("send", "--root", filepath.Join(f.model.Dir, ".agent-mail", "source"), "--me", "asker", "--to", "user", "--kind", "question", "--thread", "publish", "--body", "Wrong web-answer session")
	runner := f.env.Run.(execRunner)
	wrapper := filepath.Join(t.TempDir(), "reply-fails")
	script := "#!/bin/sh\nif [ \"$1\" = reply ]; then exit 1; fi\nexec " + shellQuote(buildAnswerCLI(t)) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.amqExe = wrapper
	f.env.Run = runner
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	result := submitAnswer(t.Context(), f.store, f.env, state, board.AnswerRequest{Action: "answer", Item: f.key, Option: "Later"}, func(context.Context) bool { return true })
	if result.CheckThread == "" || result.ID != "" {
		t.Fatalf("failed web answer did not return its recovery command: %+v", result)
	}
	subdir := filepath.Join(f.projectDir, "nested", "web-answer-recovery")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runPrintedCommand(t, result.CheckThread, subdir, filepath.Join(f.model.Dir, ".agent-mail", "source"), "", f.home)
	if err != nil || !strings.Contains(string(out), "When?") || strings.Contains(string(out), "Wrong web-answer session") {
		t.Fatalf("web-answer recovery selected the wrong session: %v\n%s", err, out)
	}
}

func initPublicCommandProject(t *testing.T, home ...string) string {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	cmd := exec.Command(buildAnswerCLI(t), "init", "--root", base, "--agents", "asker,user,worker")
	userHome := os.Getenv("HOME")
	if len(home) > 0 {
		userHome = home[0]
	}
	cmd.Env = []string{"HOME=" + userHome, "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init other project: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
