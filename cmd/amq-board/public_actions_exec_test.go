package main

import (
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

// Review of t-leak-argv-root: syntax checks passed commands that read or
// wrote a different queue. Execute the printed text with a poisoned parent
// routing environment so the command must establish its own route.
func TestPublicReadCommandsKeepTheirSession(t *testing.T) {
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	f.run("send", "--root", filepath.Join(f.model.Dir, ".agent-mail", "source"), "--me", "worker", "--to", "asker", "--kind", "status", "--thread", "publish", "--body", "Wrong session status")
	if len(f.model.Inbox.Decided) != 1 || f.model.Inbox.Decided[0].Read == nil {
		t.Fatalf("decided records = %+v", f.model.Inbox.Decided)
	}
	subdir := filepath.Join(f.projectDir, "nested", "read-location")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	poison := filepath.Join(f.model.Dir, ".agent-mail", "source")
	read := f.model.Inbox.Decided[0].Read.Command
	out, err := runPrintedCommand(t, read, subdir, poison, "")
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
	out, err = runPrintedCommand(t, show.Command, subdir, poison, "")
	if err != nil || !strings.Contains(string(out), "Went with Later") || strings.Contains(string(out), "Wrong session status") {
		t.Fatalf("show thread selected the wrong session: %v\n%s", err, out)
	}
}

func TestPublicBaseAnswerRefusesAnotherProject(t *testing.T) {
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
				dir = initPublicCommandProject(t)
			}
			if !tc.anotherProject {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			poison := filepath.Join(f.model.Dir, "wrong-queue")
			out, err := runPrintedCommand(t, f.model.Inbox.Items[0].Answer[0].Command, dir, poison, "")
			if tc.wantExit != 0 {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != tc.wantExit || !strings.Contains(string(out), "message not found") {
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
	for _, tc := range []struct {
		name, session string
		base          bool
	}{
		{name: "base", base: true},
		{name: "named session", session: "source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, tc.base, "")
			action, ok := board.MessageAgent(filepath.Join(f.model.Dir, ".agent-mail"), tc.session, "worker")
			if !ok {
				t.Fatal("message action is unavailable")
			}
			dir := filepath.Join(f.projectDir, "nested", "send-location")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			poison := filepath.Join(f.model.Dir, ".agent-mail", "owner")
			out, err := runPrintedCommand(t, action.Command, dir, poison, "Copied command body")
			if err != nil {
				t.Fatalf("message command: %v\n%s", err, out)
			}
			root := f.rootDir
			if tc.session != "" {
				root = filepath.Join(f.model.Dir, ".agent-mail", tc.session)
			}
			raw := f.run("list", "--root", root, "--me", "worker", "--new", "--json")
			var entries []struct{ From string }
			if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 || entries[0].From != "user" {
				t.Fatalf("delivered entries = %s, error %v", raw, err)
			}
		})
	}
}

func initPublicCommandProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	cmd := exec.Command(buildAnswerCLI(t), "init", "--root", base, "--agents", "asker,user,worker")
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init other project: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
