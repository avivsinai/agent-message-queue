package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestGateHTTPExternalRequestsAreListAndDenyOnly(t *testing.T) {
	clearAgentSessionForTest(t)
	t.Run("page offers only deny", func(t *testing.T) {
		f := newGateHTTPFixtureChannel(t, true, "external")
		defer f.close()
		page := httptest.NewRecorder()
		f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-gate-action="gate.deny"`) {
			t.Fatalf("external controls: HTTP %d body=%s", page.Code, page.Body.String())
		}
	})
	t.Run("deny writes only the once-denied answer", func(t *testing.T) {
		f := newGateHTTPFixtureChannel(t, false, "external")
		defer f.close()
		response := f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
		view := f.view(t)
		if response.Code != http.StatusOK || view.Status != actiongate.Pending || view.DecidedAt != nil || view.EvidenceChannel != "" {
			t.Fatalf("external board deny: HTTP %d %s; record=%+v", response.Code, response.Body.String(), view)
		}
		dir, err := dialog.DirRead(view.DialogBinding)
		if err != nil {
			t.Fatal(err)
		}
		_, _, answer, resolved, err := dialog.Lookup(dir, view.DialogID)
		if err != nil || answer == nil || answer.By != dialog.ByBoard || resolved == nil || resolved.Outcome != dialog.OutcomeDenied {
			t.Fatalf("external board denial missing: answer=%+v resolved=%+v err=%v", answer, resolved, err)
		}
		f.nonce = f.nonce[:len(f.nonce)-1] + "5"
		response = f.serve(f.request(f.body(board.ActionGateDeny, f.id)))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "Already denied. The agent's next retry records the denial.") {
			t.Fatalf("second external denial: HTTP %d %s", response.Code, response.Body.String())
		}
	})
}
