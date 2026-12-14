package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func awayRequestBody(t *testing.T, action string, start, until time.Time, id ...string) string {
	t.Helper()
	fields := map[string]string{"action": action}
	if action == board.ActionStartAway || action == board.ActionReturnAway {
		value := map[string]string{"started_at": start.Format(time.RFC3339Nano), "until": until.Format(time.RFC3339Nano)}
		if action == board.ActionReturnAway {
			value = map[string]string{"id": id[0]}
		}
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		fields["payload"] = string(payload)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestAwayActionsStartReloadAndReturn(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	now := time.Now().UTC()
	start, until := now.Add(-time.Hour), now.Add(2*time.Hour)
	response := fixture.serve(fixture.request(awayRequestBody(t, board.ActionStartAway, start, until)))
	if response.Code != http.StatusOK {
		t.Fatalf("start away: HTTP %d: %s", response.Code, response.Body.String())
	}
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 1 {
		t.Fatalf("away did not reload: %+v", state.AwayPeriods)
	}
	awayID := state.AwayPeriods[0].ID
	if awayID == "" {
		t.Fatal("start did not assign a period id")
	}
	response = fixture.serve(fixture.request(awayRequestBody(t, board.ActionReturnAway, start, until, awayID)))
	if response.Code != http.StatusOK {
		t.Fatalf("return away: HTTP %d: %s", response.Code, response.Body.String())
	}
	state, err = fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, active := activeAwayPeriodForTest(state.AwayPeriods, time.Now().UTC()); active {
		t.Fatal("return left an active away period")
	}
}

func TestAwayStaleReturnDoesNotEndReplacementPeriod(t *testing.T) {
	for _, test := range []struct {
		name       string
		legacy     bool
		wantStatus int
	}{
		{name: "delayed legacy retry", legacy: true, wantStatus: http.StatusBadRequest},
		{name: "stale rendered period", wantStatus: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
			now := time.Now().UTC()
			firstStart, firstUntil := now.Add(-2*time.Hour), now.Add(time.Hour)
			secondStart, secondUntil := now, now.Add(3*time.Hour)
			state, err := fixture.store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			state.AwayPeriods = []board.AwayPeriod{
				{ID: "first-period", StartedAt: firstStart, Until: secondStart},
				{ID: "replacement-period", StartedAt: secondStart, Until: secondUntil},
			}
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fixture.store.Dir, "snapshot.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			staleReturn := awayRequestBody(t, board.ActionReturnAway, firstStart, firstUntil, "first-period")
			if test.legacy {
				staleReturn = `{"action":"away.return"}`
			}
			response := fixture.serve(fixture.request(staleReturn))
			if response.Code != test.wantStatus {
				t.Fatalf("stale return: HTTP %d, want %d: %s", response.Code, test.wantStatus, response.Body.String())
			}
			state, err = fixture.store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			active, ok := activeAwayPeriodForTest(state.AwayPeriods, time.Now().UTC())
			if !ok || !active.StartedAt.Equal(secondStart) || !active.Until.Equal(secondUntil) {
				t.Fatalf("stale return ended the replacement period: %+v", state.AwayPeriods)
			}
		})
	}
}

func activeAwayPeriodForTest(periods []board.AwayPeriod, now time.Time) (board.AwayPeriod, bool) {
	for _, period := range periods {
		if !period.StartedAt.After(now) && now.Before(period.Until) {
			return period, true
		}
	}
	return board.AwayPeriod{}, false
}

func TestAwayActionRefusalsPreserveState(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	now := time.Now().UTC()
	start := awayRequestBody(t, board.ActionStartAway, now.Add(-time.Hour), now.Add(15*24*time.Hour))
	response := fixture.serve(fixture.request(start))
	if response.Code != http.StatusConflict || response.Body.String() == "" {
		t.Fatalf("overlong away: HTTP %d: %s", response.Code, response.Body.String())
	}
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AwayPeriods) != 0 {
		t.Fatalf("invalid write changed periods: %+v", state.AwayPeriods)
	}
	for _, token := range []string{"", "stale"} {
		request := fixture.request(start)
		request.Header.Set("X-AMQ-Write-Token", token)
		response = fixture.serve(request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("token %q: HTTP %d, want 403", token, response.Code)
		}
	}
}
