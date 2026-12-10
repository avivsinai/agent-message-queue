package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The decided list's overrule button rides the one routed answer builder.
// This test reads the command the published model prints for a record that
// arrived in a session, runs it under a real shell, and checks the reply the
// decider receives: from the owner, in the record's thread, referencing the
// record, asking for the option that was not taken.
func TestOverruleCommandDeliversToTheDecider(t *testing.T) {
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
	// The rendered command names the bare amq executable; bind it to the
	// binary built for this test so no installed amq is needed on PATH.
	for _, sub := range []string{"env", "reply"} {
		cmd = strings.ReplaceAll(cmd, "amq "+sub, strconv.Quote(exe)+" "+sub)
	}
	c := exec.Command("/bin/sh", "-c", cmd)
	c.Dir = f.projectDir
	c.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1"}
	out, err := c.CombinedOutput()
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
