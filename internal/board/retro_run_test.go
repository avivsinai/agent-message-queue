package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetroRunRequiresAuthorityAndReportsProgress(t *testing.T) {
	const token, host = "fixture-token", "127.0.0.1:8080"
	attempted := false
	live := &Live{WriteToken: token, RetroRun: func(context.Context) (bool, error) { return attempted, nil }}
	handler := live.Handler(token, host)
	request := func(method string) *http.Request {
		r := httptest.NewRequest(method, "http://"+host+"/"+token+"/retro/run", strings.NewReader(`{}`))
		r.Host = host
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("X-AMQ-Write-Token", token)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	for _, tc := range []struct {
		name       string
		attempted  bool
		mutate     func(*http.Request)
		wantStatus int
		wantReason string
	}{
		{name: "success", attempted: true, wantStatus: http.StatusOK, wantReason: "Retro run complete."},
		{name: "already running", wantStatus: http.StatusConflict, wantReason: "a retro run is in progress"},
		{name: "bad token", attempted: true, mutate: func(r *http.Request) { r.Header.Set("X-AMQ-Write-Token", "wrong") }, wantStatus: http.StatusForbidden},
		{name: "get refused", attempted: true, mutate: func(r *http.Request) { r.Method = http.MethodGet }, wantStatus: http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempted = tc.attempted
			r := request(http.MethodPost)
			if tc.mutate != nil {
				tc.mutate(r)
			}
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, r)
			if out.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", out.Code, tc.wantStatus, out.Body.String())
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
