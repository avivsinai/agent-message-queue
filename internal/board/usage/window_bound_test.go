package usage

import (
	"testing"
	"time"
)

func TestTurnsBoundsWindowAndReportsTruncation(t *testing.T) {
	from := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	session := Session{prompts: make([]prompt, TurnPromptLimit+3)}
	for i := range session.prompts {
		session.prompts[i] = prompt{at: from.Add(time.Duration(i) * time.Millisecond), class: promptOwner}
	}
	session.events = []event{
		{at: session.prompts[3].at, model: "within", Counts: Counts{In: 1}},
		{at: to, model: "boundary", Counts: Counts{In: 2}},
		{at: to.Add(time.Minute), model: "after", Counts: Counts{In: 4}},
	}
	counts, _ := session.Totals(from, to)
	if counts.In != 3 {
		t.Fatalf("Totals input = %d, want 3 through inclusive window end", counts.In)
	}
	models := session.ByModel(from, to)
	if models["within"].In != 1 || models["boundary"].In != 2 || models["after"].In != 0 {
		t.Fatalf("ByModel = %+v, want only events through window end", models)
	}
	if reversed := session.Turns(to, from); reversed != nil {
		t.Fatalf("reversed window returned %#v, want nil", reversed)
	}
	turns := session.Turns(from, to)
	if turns == nil {
		t.Fatal("no turns")
	}
	if turns.Owner.Turns != TurnPromptLimit || turns.Truncated != 3 {
		t.Fatalf("owner turns = %d, truncated = %d; want %d retained and 3 omitted", turns.Owner.Turns, turns.Truncated, TurnPromptLimit)
	}
	if turns.Owner.In != 3 {
		t.Fatalf("turn input = %d, want 3 through inclusive window end", turns.Owner.In)
	}
	if !turns.From.Equal(session.prompts[3].at) {
		t.Fatalf("PromptsSince = %v, want first retained prompt %v", turns.From, session.prompts[3].at)
	}
}

func TestTurnsRetainsTruncationWithoutCountedTurns(t *testing.T) {
	from := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	session := Session{prompts: []prompt{{at: from, class: promptOwner}}}
	for i := 0; i < TurnPromptLimit; i++ {
		session.prompts = append(session.prompts, prompt{at: from.Add(time.Duration(i+1) * time.Millisecond), class: promptOther})
	}
	if reversed := session.Turns(to, from); reversed != nil {
		t.Fatalf("reversed window returned %#v, want nil", reversed)
	}
	turns := session.Turns(from, to)
	if turns == nil {
		t.Fatal("truncation disappeared with no counted turns")
	}
	if turns.Truncated != 1 || turns.Owner.Turns != 0 || !turns.From.IsZero() {
		t.Fatalf("truncated = %d, owner turns = %d, from = %v; want 1, 0, zero", turns.Truncated, turns.Owner.Turns, turns.From)
	}
}
