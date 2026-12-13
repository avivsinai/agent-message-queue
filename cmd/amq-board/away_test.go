package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func awayRequestBody(t *testing.T, action string, start, until time.Time) string {
	t.Helper()
	fields := map[string]string{"action": action}
	if action == board.ActionStartAway {
		payload, err := json.Marshal(map[string]string{"started_at": start.Format(time.RFC3339Nano), "until": until.Format(time.RFC3339Nano)})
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
	response := fixture.serve(fixture.request(awayRequestBody(t, board.ActionStartAway, now.Add(-time.Hour), now.Add(2*time.Hour))))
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
	response = fixture.serve(fixture.request(awayRequestBody(t, board.ActionReturnAway, time.Time{}, time.Time{})))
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
