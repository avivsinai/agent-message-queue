package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestReportedModelNormalizesIDsAndMatchesApprovedAliasFamilies(t *testing.T) {
	if !SameModel(" Example-Model ", " example-model ") {
		t.Fatal("model ID normalization was not applied to both sides")
	}
	for name, test := range map[string]struct {
		declared, native, want string
	}{
		"opus":   {declared: " OpUS ", native: "CLAUDE-OPUS-4-5-20251101", want: "claude-opus-4-5-20251101"},
		"sonnet": {declared: "sonnet", native: "claude-sonnet-4-5-20250929", want: "claude-sonnet-4-5-20250929"},
		"haiku":  {declared: "haiku", native: "claude-haiku-4-5-20251001", want: "claude-haiku-4-5-20251001"},
		"fable":  {declared: "fable", native: "claude-fable-5", want: "claude-fable-5"},
	} {
		t.Run(name, func(t *testing.T) {
			state, created := modelAttributionFixture(t, []team.SeatModel{{Model: test.declared, Since: "2026-01-02T03:00:00Z"}}, time.Time{})
			state.ModelUses = usage.ModelUses{"alpha/alpha-1": {modelUse(created, "native-1", test.native, 2, 60, false)}}
			at := created.Add(time.Hour)
			got := state.reportModelAt(state.newModelAttributionContext(), usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created, at)
			if got.Model != test.want || got.Status != ModelConfirmed {
				t.Fatalf("family attribution = %#v", got)
			}
		})
	}
}

func TestDeclaredModelKeepsFutureInsideAnOpenRecordUnknown(t *testing.T) {
	state, created := modelAttributionFixture(t, []team.SeatModel{{Model: "model-a", Since: "2026-01-02T04:00:00Z"}}, time.Time{})
	got, _ := state.declaredModelAt(state.newModelAttributionContext(), usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	if got.Status != ModelUnknown || got.Reason != "model_history_missing" || got.Team != "alpha" || got.Repo == nil {
		t.Fatalf("future model declaration hid declared seat facts: %#v", got)
	}
}
