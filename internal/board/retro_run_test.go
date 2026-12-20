package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Retro Run reports success and a held claim through the existing write endpoint.
func TestRetroRunRequiresAuthorityAndReportsProgress(t *testing.T) {
	const token, host = "fixture-token", "127.0.0.1:8080"
	attempted := false
	calls := 0
	live := &Live{WriteToken: token, RetroRun: func(context.Context) (bool, error) { calls++; return attempted, nil }}
	handler := live.Handler(token, host)
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+"/"+token+"/retro/run", strings.NewReader(`{}`))
		r.Host = host
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("X-AMQ-Write-Token", token)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	for _, tc := range []struct {
		name       string
		attempted  bool
		wantStatus int
		wantReason string
		wantCalls  int
	}{
		{name: "success", attempted: true, wantStatus: http.StatusOK, wantReason: "Retro run complete.", wantCalls: 1},
		{name: "already running", wantStatus: http.StatusConflict, wantReason: "a retro run is in progress", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempted = tc.attempted
			calls = 0
			r := request()
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, r)
			if out.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", out.Code, tc.wantStatus, out.Body.String())
			}
			if calls != tc.wantCalls {
				t.Fatalf("RetroRun calls = %d, want %d", calls, tc.wantCalls)
			}
			if tc.wantReason != "" {
				var body retroRunResult
				if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil || body.Reason != tc.wantReason {
					t.Fatalf("result = %+v, %v", body, err)
				}
			}
		})
	}
}

// Run now appeared on a seat-pinned board.
func TestRetroRunButtonHiddenForSeatPinnedBoard(t *testing.T) {
	model := Model{Config: DefaultConfig(), RetroRunEnabled: true, Retro: &RetroScheduleData{View: &RetroView{}}}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "write-token", "board pinned to seat coder"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "data-retro-run>") {
		t.Fatal("seat-pinned board rendered Retro Run now")
	}
}
