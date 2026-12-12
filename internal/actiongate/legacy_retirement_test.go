package actiongate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestLegacyRetirementValidatesEveryShapeAndKeepsGoodRecords(t *testing.T) {
	for _, shape := range []string{"pending", "approved", "approved_retried", "denied", "expired", "dialog_without_digest"} {
		t.Run(shape, func(t *testing.T) {
			s := newTestStore(t)
			good := classified("good-" + shape)
			good.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 501"}`)
			goodFirst, err := s.Prepare(good, testTime)
			if err != nil {
				t.Fatal(err)
			}
			approve(t, s, good, goodFirst.RequestID, dialog.ByBuzz)
			if err := s.Finish(goodFirst.RequestID, good.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
				t.Fatal(err)
			}

			call := classified("legacy-" + shape)
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			switch shape {
			case "approved", "approved_retried":
				approve(t, s, call, first.RequestID, dialog.ByBuzz)
				if shape == "approved_retried" {
					if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
						t.Fatal(err)
					}
					if _, err := s.Prepare(classified("legacy-retry-call"), testTime.Add(5*time.Second)); err != nil {
						t.Fatal(err)
					}
				}
			case "denied":
				if err := s.DenyTool(first.RequestID, call.ToolCallID, "fixture denial", testTime.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			case "expired":
				if _, err := s.View(first.RequestID, testTime.Add(2*time.Hour)); err != nil {
					t.Fatal(err)
				}
			case "dialog_without_digest":
				openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
			}

			path := filepath.Join(s.root.Base(), statePath)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var state State
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			legacy := state.Requests[first.RequestID]
			if shape == "dialog_without_digest" {
				legacy.DialogDigest = ""
			} else {
				legacy.ToolName = ""
			}
			state.Requests[first.RequestID] = legacy
			retireLegacyRecords(&state)
			if _, found := state.Requests[first.RequestID]; found {
				t.Fatal("legacy request survived retirement")
			}
			for _, attempt := range state.Attempts {
				if attempt.Request == first.RequestID {
					t.Fatalf("legacy attempt survived retirement: %+v", attempt)
				}
			}
			if _, found := state.Requests[goodFirst.RequestID]; !found {
				t.Fatal("legacy retirement removed the good request")
			}
			if err := state.Validate(); err != nil {
				t.Fatalf("retired state is invalid: %v", err)
			}
			raw, err = json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			retry := classified("good-retry-" + shape)
			retry.Facts.ToolInput = good.Facts.ToolInput
			auth, err := s.Prepare(retry, testTime.Add(10*time.Second))
			if err != nil || auth.Decision != gate.Allow {
				t.Fatalf("good approval after mixed legacy load = %+v, %v", auth, err)
			}
		})
	}
}
