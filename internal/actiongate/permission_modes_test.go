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

var permissionModeCases = []struct {
	name string
	mode string
	asks bool
}{
	{name: "default", mode: "default", asks: true},
	{name: "acceptEdits", mode: "acceptEdits", asks: true},
	{name: "dontAsk", mode: "dontAsk"},
	{name: "bypassPermissions", mode: "bypassPermissions"},
	{name: "plan", mode: "plan"},
	{name: "auto", mode: "auto"},
	{name: "manual", mode: "manual"},
	{name: "missing", mode: "missing"},
	{name: "unknown", mode: "unknown"},
	{name: "legacy empty", mode: ""},
}

func forcePermissionMode(t *testing.T, s *Store, requestID, mode string, at time.Time) {
	t.Helper()
	if err := s.transaction(at, func(state *State) error {
		r := state.Requests[requestID]
		r.PermissionMode = mode
		state.Requests[requestID] = r
		state.attempt(r.Attempt).PermissionMode = mode
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionModeAllowListOnCreation(t *testing.T) {
	for _, test := range permissionModeCases {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("create-mode")
			call.PermissionMode = test.mode
			auth, err := s.Prepare(call, testTime)
			want := gate.Deny
			if test.asks {
				want = gate.Ask
			}
			if err != nil || auth.Decision != want || auth.AttemptID == "" {
				t.Fatalf("creation = %+v, %v", auth, err)
			}
		})
	}
}

func TestPermissionModeAllowListOnFirstResolution(t *testing.T) {
	for _, test := range permissionModeCases {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("resolve-mode")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			forcePermissionMode(t, s, first.RequestID, test.mode, testTime.Add(time.Second))
			call.PermissionMode = test.mode
			dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(2*time.Second))
			resolveDialog(t, dir, mustDialogID(t, s, first.RequestID), dialog.ByBuzz, true, testTime.Add(3*time.Second))
			auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(4*time.Second))
			want := gate.Deny
			if test.asks {
				want = gate.Allow
			}
			if err != nil || auth.Decision != want || auth.AttemptID == "" {
				t.Fatalf("first resolution = %+v, %v", auth, err)
			}
		})
	}
}

func TestPermissionModeAllowListOnActiveReuse(t *testing.T) {
	for _, test := range permissionModeCases {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("active-mode")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			approve(t, s, call, first.RequestID, dialog.ByBuzz)
			forcePermissionMode(t, s, first.RequestID, test.mode, testTime.Add(4*time.Second))
			call.PermissionMode = test.mode
			auth, err := s.Prepare(call, testTime.Add(5*time.Second))
			want := gate.Deny
			if test.asks {
				want = gate.Allow
			}
			if err != nil || auth.Decision != want || auth.AttemptID == "" {
				t.Fatalf("active reuse = %+v, %v", auth, err)
			}
		})
	}
}

func TestPermissionModeAllowListOnIdleReuse(t *testing.T) {
	for _, test := range permissionModeCases {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("idle-mode")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			approve(t, s, call, first.RequestID, dialog.ByBuzz)
			forcePermissionMode(t, s, first.RequestID, test.mode, testTime.Add(4*time.Second))
			if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(5*time.Second)); err != nil {
				t.Fatal(err)
			}
			retry := classified("idle-mode-retry")
			retry.PermissionMode = test.mode
			auth, err := s.Prepare(retry, testTime.Add(6*time.Second))
			want := gate.Deny
			if test.asks {
				want = gate.Allow
			}
			if err != nil || auth.Decision != want || auth.AttemptID == "" {
				t.Fatalf("idle reuse = %+v, %v", auth, err)
			}
		})
	}
}

func TestPermissionModeAllowListOnTerminalFailure(t *testing.T) {
	for _, test := range permissionModeCases {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("terminal-mode")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			forcePermissionMode(t, s, first.RequestID, test.mode, testTime.Add(time.Second))
			call.PermissionMode = test.mode
			found, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(2*time.Second))
			if err != nil || found != test.asks {
				t.Fatalf("terminal failure = %t, %v", found, err)
			}
			request, err := s.View(first.RequestID, testTime.Add(2*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if test.asks && request.Status != Approved || !test.asks && request.Status != Pending {
				t.Fatalf("terminal request = %+v", request)
			}
		})
	}
}

func TestApprovalWithoutStoredToolFailsClosed(t *testing.T) {
	s := newTestStore(t)
	call := classified("legacy-missing-tool")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	path := filepath.Join(s.root.Base(), statePath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	for _, value := range state["requests"].(map[string]any) {
		delete(value.(map[string]any), "tool_name")
	}
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if auth, err := s.Prepare(classified("legacy-missing-tool-retry"), testTime.Add(4*time.Second)); err == nil || auth.Decision == gate.Allow {
		t.Fatalf("legacy reuse = %+v, %v", auth, err)
	}
	if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(4*time.Second)); err == nil || auth.Decision == gate.Allow {
		t.Fatalf("legacy resolution = %+v, %v", auth, err)
	}
}
