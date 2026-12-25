package main

import (
	"context"
	"strings"
	"testing"
)

type retroMailRunner struct {
	calls [][]string
	out   [][]byte
}

func (r *retroMailRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	r.calls = append(r.calls, append([]string(nil), argv...))
	if len(r.out) == 0 {
		return []byte(`[]`), nil
	}
	out := r.out[0]
	r.out = r.out[1:]
	return out, nil
}

func TestRetroMailboxChecksOwnerMailAndSendsRealCommand(t *testing.T) {
	runner := &retroMailRunner{out: [][]byte{[]byte(`[]`), []byte(`[{"id":"retro"}]`)}}
	mail := retroScheduleCLIMailbox{root: "/base", sender: "observer", dir: "/work", run: runner}
	found, err := mail.HasSlot(context.Background(), "retro-slot-one")
	if err != nil || !found {
		t.Fatalf("HasSlot = %t, %v", found, err)
	}
	if len(runner.calls) != 2 || strings.Join(runner.calls[0], " ") != "amq list --root /base --me user --new --label retro-slot-one --limit 1 --json" ||
		!strings.Contains(strings.Join(runner.calls[1], " "), "--cur --label retro-slot-one") {
		t.Fatalf("mailbox argv = %v", runner.calls)
	}
	if err := mail.SendRetro(context.Background(), "retro-slot-one"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(runner.calls[2], " ")
	// Review finding: the mail named amq-board retro, which measures 14 days,
	// not the week the schedule measured.
	for _, want := range []string{"amq send", "--me observer", "--to user", "--kind status", "--notify wake", "--subject Your weekly retro is ready", "--labels retro-slot-one", "--body Your weekly retro is ready. To see it, run amq-board retro --since 7d in the project folder."} {
		if !strings.Contains(got, want) {
			t.Errorf("send argv lacks %q: %s", want, got)
		}
	}
}
