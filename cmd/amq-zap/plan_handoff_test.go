package main

import (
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
	got, err := selectHandoffs(candidates, mailboxes, tenure, true, map[zapstate.Handoff]bool{{Root: "session/child", Seat: "reviewer"}: true})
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

func TestParseTransferArgsAcceptsEnvBeforeFlags(t *testing.T) {
	env, peer, waivers, err := parseTransferArgs("plan", []string{"work", "--to", "host-1", "--no-handoff", "session/child:builder"})
	if err != nil || env != "work" || peer != "host-1" || !waivers[zapstate.Handoff{Root: "session/child", Seat: "builder"}] {
		t.Fatalf("env=%q peer=%q waivers=%v err=%v", env, peer, waivers, err)
	}
}

func TestSelectHandoffsDoesNotConsumeWaivers(t *testing.T) {
	waivers := map[zapstate.Handoff]bool{{Root: "base", Seat: "builder"}: true}
	mailboxes := []zapstate.Handoff{{Root: "base", Seat: "builder"}}
	for call := 0; call < 2; call++ {
		got, err := selectHandoffs(nil, mailboxes, time.Time{}, false, waivers)
		if err != nil || len(got) != 1 || !got[0].Waived || len(waivers) != 1 {
			t.Fatalf("call %d: got=%v waivers=%v err=%v", call, got, waivers, err)
		}
	}
}
