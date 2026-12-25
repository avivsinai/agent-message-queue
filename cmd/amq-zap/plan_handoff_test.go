package main

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func TestSelectHandoffsUsesCurrentTenureAndRoot(t *testing.T) {
	tenure := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	candidates := []handoffCandidate{
		{Root: "base", Seat: "builder", ID: "old", Created: tenure.Add(-time.Second)},
		{Root: "base", Seat: "builder", ID: "first", Created: tenure.Add(time.Second)},
		{Root: "base", Seat: "builder", ID: "newest", Created: tenure.Add(2 * time.Second)},
		{Root: "session/child", Seat: "builder", ID: "child", Created: tenure.Add(time.Second)},
	}
	mailboxes := []zapstate.Handoff{{Root: "base", Seat: "builder"}, {Root: "session/child", Seat: "builder"}, {Root: "session/child", Seat: "reviewer"}}
	got, err := selectHandoffs(candidates, mailboxes, tenure, true, map[zapstate.Handoff]bool{{Root: "session/child", Seat: "reviewer"}: true}, "/queue root")
	if err != nil {
		t.Fatal(err)
	}
	want := []zapstate.Handoff{{Root: "base", Seat: "builder", ID: "newest"}, {Root: "session/child", Seat: "builder", ID: "child"}, {Root: "session/child", Seat: "reviewer", Waived: true}}
	if len(got) != len(want) {
		t.Fatalf("handoffs = %#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("handoff %d = %#v, want %#v", i, got[i], want[i])
		}
	}
}

func TestSelectHandoffsPrintsRunnableMissingHandoffCommand(t *testing.T) {
	for _, test := range []struct {
		name    string
		mailbox zapstate.Handoff
		root    string
	}{
		{name: "base", mailbox: zapstate.Handoff{Root: "base", Seat: "builder"}, root: "'/Ann'\\''s Work/.agent-mail'"},
		{name: "session", mailbox: zapstate.Handoff{Root: "session/work", Seat: "reviewer"}, root: "'/Ann'\\''s Work/.agent-mail/work'"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := selectHandoffs(nil, []zapstate.Handoff{test.mailbox}, time.Time{}, false, nil, "/Ann's Work/.agent-mail")
			if err == nil {
				t.Fatal("missing handoff succeeded")
			}
			for _, want := range []string{"--root " + test.root, "--me " + test.mailbox.Seat, "--to " + test.mailbox.Seat, "--body 'Continue the saved work of this seat after the transfer.'"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("handoff remedy %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "@handoff.md") {
				t.Fatalf("handoff remedy needs a file that does not exist: %s", err)
			}
		})
	}
}

func TestParseTransferArgsAcceptsEnvBeforeFlags(t *testing.T) {
	env, peer, waivers, err := parseTransferArgs("plan", []string{"work", "--to", "host-1", "--no-handoff", "session/child:builder"})
	if err != nil || env != "work" || peer != "host-1" || !waivers[zapstate.Handoff{Root: "session/child", Seat: "builder"}] {
		t.Fatalf("env=%q peer=%q waivers=%v err=%v", env, peer, waivers, err)
	}
}
