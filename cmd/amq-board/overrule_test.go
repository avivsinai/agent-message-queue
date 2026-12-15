package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runPrintedCommand(t *testing.T, command, dir, poisonRoot, stdin string, home ...string) ([]byte, error) {
	t.Helper()
	return runPrintedCommandWithCLI(t, buildAnswerCLI(t), command, dir, poisonRoot, stdin, home...)
}

func runPrintedCommandWithCLI(t *testing.T, exe, command, dir, poisonRoot, stdin string, home ...string) ([]byte, error) {
	t.Helper()
	// The shared binary is already named amq; put its directory on PATH rather
	// than writing a wrapper script, which races concurrent fork/exec (ETXTBSY).
	binDir := filepath.Dir(exe)
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	userHome := os.Getenv("HOME")
	if len(home) > 0 {
		userHome = home[0]
	}
	cmd.Env = []string{
		"HOME=" + userHome, "USERPROFILE=" + userHome,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + poisonRoot, "AM_ROOT=" + poisonRoot, "AM_BASE_ROOT=" + poisonRoot,
		"AM_SESSION=wrong", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong",
	}
	return cmd.CombinedOutput()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// The decided list's overrule button rides the one routed answer builder.
// This test reads the command the published model prints for a record that
// arrived in a session, runs it under a real shell, and checks the reply the
// decider receives: from the owner, in the record's thread, referencing the
// record, asking for the option that was not taken.
func TestOverruleCommandDeliversToTheDecider(t *testing.T) {
	testenv.ClearSessionRouting()
	exe := buildAnswerCLI(t)
	f := newDecisionRecordFixture(t, exe)
	rec := f.model.Inbox.Decided
	if len(rec) != 1 || len(rec[0].Overrule) != 1 {
		t.Fatalf("decided = %+v, want one record with one overrule command", rec)
	}
	cmd := rec[0].Overrule[0].Command
	for _, want := range []string{"--me user", "--id " + f.opener, "--kind todo", "Overrule: choose Today", "amq env --session owner"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("overrule = %q, want it to carry %q", cmd, want)
		}
	}
	subdir := filepath.Join(f.projectDir, "nested", "copy-location")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	poison := filepath.Join(f.model.Dir, ".agent-mail", "source")
	out, err := runPrintedCommand(t, cmd, subdir, poison, "", f.home)
	if err != nil {
		t.Fatalf("run overrule command: %v\n%s", err, out)
	}
	raw := f.run("thread", "--root", filepath.Join(f.model.Dir, ".agent-mail", "source"), "--id", "publish", "--agents", "asker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	// The thread shows the record itself plus the overrule reply.
	var replies []thread.Entry
	for _, e := range entries {
		if e.Kind == format.KindTodo && e.From == "user" {
			replies = append(replies, e)
		}
	}
	if len(replies) != 1 {
		t.Fatalf("decider received %d overrule replies", len(replies))
	}
	e := replies[0]
	ownerOutbox := f.run("thread", "--root", f.model.Dir+"/.agent-mail/owner", "--id", "publish", "--agents", "user", "--json")
	if !strings.Contains(string(ownerOutbox), e.ID) {
		t.Fatalf("owner outbox lacks the reply %s", e.ID)
	}
	if e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Kind != format.KindTodo || !slices.Equal(e.Refs, []string{f.opener}) || !strings.Contains(e.Body, "Overrule: choose Today") {
		t.Fatalf("delivered reply does not match the route: from=%s to=%v kind=%s refs=%v body=%q", e.From, e.To, e.Kind, e.Refs, e.Body)
	}
}
