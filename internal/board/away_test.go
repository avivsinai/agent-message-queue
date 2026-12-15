package board

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestPausedDeadline(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	period := func(from, to time.Time) AwayPeriod { return AwayPeriod{StartedAt: from, Until: to} }
	for _, test := range []struct {
		name              string
		created, deadline time.Time
		periods           []AwayPeriod
		want              time.Time
	}{
		{name: "no periods", created: start, deadline: start.Add(5 * time.Hour), want: start.Add(5 * time.Hour)},
		{name: "overlap", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(time.Hour), start.Add(2*time.Hour))}, want: start.Add(6 * time.Hour)},
		{name: "already overdue", created: start, deadline: start.Add(time.Hour), periods: []AwayPeriod{period(start.Add(2*time.Hour), start.Add(3*time.Hour))}, want: start.Add(time.Hour)},
		{name: "before creation", created: start.Add(2 * time.Hour), deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start, start.Add(3*time.Hour))}, want: start.Add(6 * time.Hour)},
		{name: "repeated", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(time.Hour), start.Add(2*time.Hour)), period(start.Add(3*time.Hour), start.Add(4*time.Hour))}, want: start.Add(7 * time.Hour)},
		{name: "back to back", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(time.Hour), start.Add(2*time.Hour)), period(start.Add(2*time.Hour), start.Add(4*time.Hour))}, want: start.Add(8 * time.Hour)},
		{name: "overlap merged", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(time.Hour), start.Add(3*time.Hour)), period(start.Add(2*time.Hour), start.Add(4*time.Hour))}, want: start.Add(8 * time.Hour)},
		{name: "remaining time resumes at until", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(4*time.Hour), start.Add(10*time.Hour))}, want: start.Add(11 * time.Hour)},
		{name: "moving deadline overlap", created: start, deadline: start.Add(5 * time.Hour), periods: []AwayPeriod{period(start.Add(4*time.Hour), start.Add(6*time.Hour)), period(start.Add(5*time.Hour), start.Add(10*time.Hour))}, want: start.Add(11 * time.Hour)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := pausedDeadline(test.created, test.deadline, test.periods); !got.Equal(test.want) {
				t.Fatalf("paused deadline = %s, want %s", got, test.want)
			}
		})
	}
}

func TestAwayStartReloadAndReturn(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	start, until := now.Add(-time.Hour), now.Add(2*time.Hour)
	if err := store.startAway(t.Context(), start, until, now); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 || !state.AwayPeriods[0].StartedAt.Equal(start) || !state.AwayPeriods[0].Until.Equal(until) {
		t.Fatalf("reloaded periods = %+v", state.AwayPeriods)
	}
	returned := now.Add(30 * time.Minute)
	expected := state.AwayPeriods[0]
	if state.AwayPeriods[0].ID == "" {
		t.Fatal("start did not assign a period id")
	}
	if err := store.returnAway(t.Context(), state.AwayPeriods[0].ID, returned); err != nil {
		t.Fatal(err)
	}
	state, err = store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 || !state.AwayPeriods[0].Until.Equal(returned) {
		t.Fatalf("return did not persist: %+v", state.AwayPeriods)
	}
	// A replacement with the same Until differs only by its start.
	if err := store.startAway(t.Context(), returned, until, returned); err != nil {
		t.Fatal(err)
	}
	if err := store.returnAway(t.Context(), expected.ID, returned.Add(time.Minute)); err == nil {
		t.Fatal("stale return ended a replacement period with the same until")
	}
	state, err = store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 2 || !state.AwayPeriods[1].StartedAt.Equal(returned) || !state.AwayPeriods[1].Until.Equal(until) {
		t.Fatalf("stale return changed the replacement period: %+v", state.AwayPeriods)
	}
}

func TestAwayStaleReturnWithReusedDates(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	start, until := now.Add(-2*time.Hour), now.Add(2*time.Hour)
	if err := store.startAway(t.Context(), start, until, now); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	first := state.AwayPeriods[0]
	if first.ID == "" {
		t.Fatal("start did not assign a period id")
	}
	if err := store.returnAway(t.Context(), first.ID, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.startAway(t.Context(), start, until, now); err != nil {
		t.Fatal(err)
	}
	state, err = store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatalf("replacement periods = %+v", state.AwayPeriods)
	}
	second := state.AwayPeriods[0]
	if second.ID == "" || second.ID == first.ID {
		t.Fatalf("replacement did not receive a new id: first=%q second=%q", first.ID, second.ID)
	}
	if err := store.returnAway(t.Context(), first.ID, now); err == nil {
		t.Fatal("stale return ended a replacement with the same dates")
	}
	state, err = store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 || !state.AwayPeriods[0].StartedAt.Equal(second.StartedAt) || !state.AwayPeriods[0].Until.Equal(second.Until) {
		t.Fatalf("stale return changed the replacement: %+v", state.AwayPeriods)
	}
}

func TestAwayStartPrunesIrrelevantPeriodsAtCap(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxAwayPeriods {
		start := now.Add(time.Duration(i-maxAwayPeriods-1) * time.Hour)
		state.AwayPeriods = append(state.AwayPeriods, AwayPeriod{StartedAt: start, Until: start.Add(time.Hour)})
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.startAway(t.Context(), now.Add(-time.Minute), now.Add(time.Hour), now); err != nil {
		t.Fatalf("safe retention did not make room: %v", err)
	}
	state, err = store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 || !state.AwayPeriods[0].Until.Equal(now.Add(time.Hour)) {
		t.Fatalf("periods after capped start = %+v", state.AwayPeriods)
	}
}

// Every stored period overlaps an open owner question's clock, so retention
// may drop none of them. The start is refused with an actionable message.
func TestAwayStartAtCapOfNeededPeriodsKeepsHistory(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Now().UTC()
	created := now.Add(-200 * time.Hour)
	entry := thread.Entry{ID: "cap-needed-question", Thread: "p2p/lead__user", From: "lead", To: []string{"user"}, Kind: "question", Subject: "Needs every period", Body: "Choose", Created: created.Format(time.RFC3339Nano), ReplyBy: now.Add(24 * time.Hour).Format(time.RFC3339Nano)}
	wire, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	question := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(wire))
	if err := store.Commit(t.Context(), Acquisition{ProjectID: project, Messages: []Message{question}, Evidence: [][]byte{wire}, Input: Input{Config: DefaultConfig(), Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}); err != nil {
		t.Fatal(err)
	}
	periods := make([]AwayPeriod, maxAwayPeriods)
	for i := range periods {
		start := created.Add(time.Duration(2*i+1) * time.Hour)
		periods[i] = AwayPeriod{StartedAt: start, Until: start.Add(time.Hour)}
	}
	if err := store.update(t.Context(), func(state *Snapshot) error { state.AwayPeriods = periods; return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = store.startAway(t.Context(), now.Add(-time.Minute), now.Add(time.Hour), now)
	if !errors.Is(err, ErrAwayPeriodCap) {
		t.Fatalf("start at a cap of needed periods: %v, want ErrAwayPeriodCap", err)
	}
	if strings.Contains(err.Error(), "recovery required") || !strings.Contains(err.Error(), "answer older owner questions") {
		t.Fatalf("cap message does not say what to do: %q", err)
	}
	after, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(after.AwayPeriods) != maxAwayPeriods {
		t.Fatalf("cap refusal dropped needed periods: %d left", len(after.AwayPeriods))
	}
	for i := range after.AwayPeriods {
		if after.AwayPeriods[i] != before.AwayPeriods[i] {
			t.Fatalf("cap refusal changed period %d: %+v -> %+v", i, before.AwayPeriods[i], after.AwayPeriods[i])
		}
	}
}

// Periods stored before identifiers existed cannot be returned with an empty
// id. The next full write gives each a unique id that later writes keep.
func TestAwayLegacyPeriodsGetIDsOnFullWrite(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state.AwayPeriods = []AwayPeriod{{StartedAt: now.Add(-time.Hour), Until: now.Add(time.Hour)}}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.ReturnAway(t.Context(), ""); err == nil {
		t.Fatal("an empty id ended a legacy period")
	}
	ids := make([]string, 2)
	for i := range ids {
		if err := store.update(t.Context(), func(*Snapshot) error { return nil }); err != nil {
			t.Fatal(err)
		}
		state, err := store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = state.AwayPeriods[0].ID
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("legacy period ids after two full writes = %q", ids)
	}
	if err := store.ReturnAway(t.Context(), ids[0]); err != nil {
		t.Fatalf("return with the migrated id: %v", err)
	}
}

func TestAwayHistoryIsBounded(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	periods := make([]AwayPeriod, maxAwayPeriods+1)
	for i := range periods {
		periods[i] = AwayPeriod{StartedAt: start.Add(time.Duration(i) * time.Hour), Until: start.Add(time.Duration(i+1) * time.Hour)}
	}
	if err := (Snapshot{AwayPeriods: periods}).validateAwayPeriods(); err == nil {
		t.Fatal("unbounded away history passed")
	}
}

func TestAwayRequiresUntil(t *testing.T) {
	state := Snapshot{AwayPeriods: []AwayPeriod{{StartedAt: time.Now().UTC()}}}
	if err := state.validateAwayPeriods(); err == nil {
		t.Fatal("away period without Until passed")
	}
}

func TestAwayRejectsInvalidStoredPeriods(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state.AwayPeriods = []AwayPeriod{
		{StartedAt: now.Add(-2 * time.Hour), Until: now.Add(time.Hour)},
		{StartedAt: now.Add(-time.Hour), Until: now.Add(2 * time.Hour)},
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadContext(t.Context()); err == nil {
		t.Fatal("overlapping stored away periods were accepted")
	}
}

func TestAwayRejectsInvalidWrites(t *testing.T) {
	store := newLockTestStore(t)
	now := time.Now().UTC()
	if err := store.startAway(t.Context(), now.Add(-time.Hour), now.Add(4*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		start, until time.Time
		wantReason   string
	}{
		{name: "future", start: now.Add(5 * time.Hour), until: now.Add(6 * time.Hour)},
		{name: "end before start", start: now.Add(-2 * time.Hour), until: now.Add(-time.Hour)},
		{name: "over fourteen days", start: now.Add(-time.Hour), until: now.Add(15 * 24 * time.Hour)},
		{name: "backdated over fourteen days", start: now.Add(-13 * 24 * time.Hour), until: now.Add(2 * 24 * time.Hour), wantReason: "away requires start <= now < until <= now + 14 days and until - start <= 14 days"},
		{name: "overlap", start: now.Add(-30 * time.Minute), until: now.Add(time.Hour)},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := store.startAway(t.Context(), test.start, test.until, now)
			if err == nil {
				t.Fatal("invalid away write passed")
			}
			if test.wantReason != "" && err.Error() != test.wantReason {
				t.Fatalf("validation reason = %q, want %q", err, test.wantReason)
			}
			state, err := store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(state.AwayPeriods) != 1 || !state.AwayPeriods[0].Until.Equal(now.Add(4*time.Hour)) {
				t.Fatalf("invalid write changed periods: %+v", state.AwayPeriods)
			}
		})
	}
}
