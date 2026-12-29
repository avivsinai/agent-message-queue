package host

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func writeSeatSettings(t *testing.T, root, handle, content string) {
	t.Helper()
	ext := filepath.Join(root, "agents", handle, "extensions", extensionLayer)
	if err := os.MkdirAll(ext, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "settings.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func reloadSeatSettings(t *testing.T, h *Host, root string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	dr, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dr.Close() }()
	h.reloadSettings(dr)
}

func extractSelectedOption(t *testing.T, answer any) (outcome, optionID string) {
	t.Helper()
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal answer %s: %v", raw, err)
	}
	return parsed.Outcome.Outcome, parsed.Outcome.OptionID
}

func TestLocalPermissionPolicyAllowOnceAuditsAndNeverWidensToAlways(t *testing.T) {
	root := newRoot(t)
	var logBuf bytes.Buffer
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode", Log: &logBuf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	h.setSession("s1")
	turn := &turnCollect{sessionID: "s1", cancelled: make(chan struct{}), done: make(chan struct{})}
	h.mu.Lock()
	h.turn = turn
	h.mu.Unlock()

	paramsWithAlwaysFirst := json.RawMessage(`{"sessionId":"s1","toolCall":{"toolCallId":"tc-1","title":"run tests"},"options":[{"optionId":"always","name":"Always","kind":"allow_always"},{"optionId":"once","name":"Once","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`)

	// Default (no settings.json) stays fail-closed deny.
	reloadSeatSettings(t, h, root)
	got, rpcErr := h.onRequest("session/request_permission", paramsWithAlwaysFirst)()
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, opt := extractSelectedOption(t, got); opt != "reject" {
		t.Fatalf("default policy selected %q; want reject", opt)
	}
	if turn.refused != 1 {
		t.Fatalf("default refused = %d; want 1", turn.refused)
	}

	// Local settings.json with permission_policy=allow_once selects allow_once
	// (never allow_always) and logs an audit line.
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)
	if h.timeout != defaultTurnTimeout {
		t.Fatalf("timeout = %s; want default %s when omitted", h.timeout, defaultTurnTimeout)
	}
	got, rpcErr = h.onRequest("session/request_permission", paramsWithAlwaysFirst)()
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if outcome, opt := extractSelectedOption(t, got); outcome != "selected" || opt != "once" {
		t.Fatalf("allow_once policy selected (%q, %q); want (selected, once)", outcome, opt)
	}
	if turn.refused != 1 {
		t.Fatalf("refused incremented on allow_once approval: %d", turn.refused)
	}
	if !strings.Contains(logBuf.String(), `auto-approved session "s1" tool call "tc-1" ("run tests") under local permission_policy=allow_once (option "once")`) {
		t.Fatalf("missing audit log line; got:\n%s", logBuf.String())
	}

	// Adversarial negative: when agent offers ONLY allow_always + reject_once,
	// permission_policy=allow_once must NEVER widen to allow_always.
	paramsOnlyAlways := json.RawMessage(`{"sessionId":"s1","toolCall":{"toolCallId":"tc-2","title":"persist"},"options":[{"optionId":"always","name":"Always","kind":"allow_always"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`)
	got, rpcErr = h.onRequest("session/request_permission", paramsOnlyAlways)()
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, opt := extractSelectedOption(t, got); opt != "reject" {
		t.Fatalf("allow_once widened to %q when only allow_always offered; want reject", opt)
	}
	if turn.refused != 2 {
		t.Fatalf("refused = %d; want 2 after refusing allow_always-only request", turn.refused)
	}
}

// Review of #3108: cancellation and turn identity are decision-time guards.
func TestPermissionPolicyRequiresLiveMatchingTurn(t *testing.T) {
	root := newRoot(t)
	var logBuf bytes.Buffer
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode", Log: &logBuf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	h.setSession("s1")
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)

	for _, test := range []struct {
		name         string
		cancelled    bool
		done         bool
		nilTurn      bool
		otherSession bool
		wantOutcome  string
		wantOption   string
	}{
		{name: "cancelled", cancelled: true, wantOutcome: "cancelled"},
		{name: "done", done: true, wantOutcome: "cancelled"},
		{name: "nil turn", nilTurn: true, wantOutcome: "selected", wantOption: "reject"},
		{name: "other session", otherSession: true, wantOutcome: "selected", wantOption: "reject"},
	} {
		t.Run(test.name, func(t *testing.T) {
			turn := &turnCollect{sessionID: "s1", cancelled: make(chan struct{}), done: make(chan struct{})}
			h.mu.Lock()
			if test.nilTurn {
				h.turn = nil
			} else {
				h.turn = turn
			}
			h.mu.Unlock()
			sessionID := "s1"
			if test.otherSession {
				sessionID = "other"
			}
			params, err := json.Marshal(map[string]any{
				"sessionId": sessionID,
				"toolCall":  map[string]any{"toolCallId": "tc-cancel", "title": "rm"},
				"options": []map[string]any{
					{"optionId": "once", "name": "Once", "kind": "allow_once"},
					{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			answer := h.onRequest("session/request_permission", params)
			if test.cancelled {
				close(turn.cancelled)
			}
			if test.done {
				close(turn.done)
			}
			logBuf.Reset()
			got, rpcErr := answer()
			if rpcErr != nil {
				t.Fatal(rpcErr)
			}
			outcome, option := extractSelectedOption(t, got)
			if outcome != test.wantOutcome || option != test.wantOption {
				t.Fatalf("answer = (%q, %q); want (%q, %q)", outcome, option, test.wantOutcome, test.wantOption)
			}
			if strings.Contains(logBuf.String(), "auto-approved") {
				t.Fatalf("unexpected approval audit:\n%s", logBuf.String())
			}
		})
	}
}

// Review of #3108: every settings error, including an invalid turn_timeout,
// must retain the last good timeout but reset an active allow_once to deny.
func TestLocalPermissionPolicyInvalidSettingsFailsClosedToDeny(t *testing.T) {
	root := newRoot(t)
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })

	const lastGood = `{"turn_timeout":"23m","permission_policy":"allow_once"}`
	for _, test := range []struct {
		name     string
		settings string
	}{
		{name: "corrupt JSON", settings: `{not-json`},
		{name: "unknown policy", settings: `{"permission_policy":"allow_always"}`},
		{name: "invalid timeout", settings: `{"turn_timeout":"not-a-duration","permission_policy":"allow_once"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeSeatSettings(t, root, "grok", lastGood)
			reloadSeatSettings(t, h, root)
			if got := h.permissionPolicy(); got != permissionPolicyAllowOnce {
				t.Fatalf("policy = %q; want %q", got, permissionPolicyAllowOnce)
			}
			writeSeatSettings(t, root, "grok", test.settings)
			reloadSeatSettings(t, h, root)
			if got := h.permissionPolicy(); got != permissionPolicyDeny {
				t.Fatalf("invalid settings retained policy %q; want %q", got, permissionPolicyDeny)
			}
			if h.timeout != 23*time.Minute {
				t.Fatalf("invalid settings changed timeout to %s; want last good 23m", h.timeout)
			}
		})
	}
}

// Review of #3108: unreadable bindings, unrecordable answers, and unknown
// options became allow_once; only no binding or a recorded expiry may apply it.
func TestInteractiveBuzzDenialOverridesLocalAllowOncePolicy(t *testing.T) {
	for _, test := range []struct {
		name             string
		option           int
		unrecorded       bool
		corruptBinding   bool
		unrelatedCorrupt bool
	}{
		{name: "explicit denial", option: 2},
		{name: "denial cannot be recorded", option: 2, unrecorded: true},
		{name: "unknown option", option: 9},
		{name: "unreadable binding", corruptBinding: true},
		{name: "unrelated unreadable binding", option: 2, unrelatedCorrupt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.unrecorded && runtime.GOOS == "windows" {
				t.Skip("directory mode bits do not reliably deny creation on Windows")
			}
			if test.unrecorded && os.Geteuid() == 0 {
				t.Skip("root ignores filesystem permission denials")
			}
			root := newRoot(t)
			dir := bindRemote(t, root)
			writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
			var logBuf bytes.Buffer
			h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode", Log: &logBuf})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { h.Close() })
			reloadSeatSettings(t, h, root)
			h.setSession("s1")

			if test.corruptBinding || test.unrelatedCorrupt {
				_, bindingsDir, err := binding.WatchPaths()
				if err != nil {
					t.Fatal(err)
				}
				name := "grok.json"
				if test.unrelatedCorrupt {
					name = "other.json"
				}
				if err := os.WriteFile(filepath.Join(bindingsDir, name), []byte(`{not-json`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			params := json.RawMessage(`{"sessionId":"s1","toolCall":{"toolCallId":"tc-3","title":"rm"},"options":[{"optionId":"once","name":"Once","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`)
			answer := h.onRequest("session/request_permission", params)
			if test.corruptBinding {
				got, _ := answer()
				if _, opt := extractSelectedOption(t, got); opt != "reject" {
					t.Fatalf("unreadable binding became local allow_once option %q; want reject", opt)
				}
				if !strings.Contains(logBuf.String(), "grok.json") {
					t.Fatalf("refusal does not name the unreadable binding; log:\n%s", logBuf.String())
				}
				return
			}
			done := make(chan any, 1)
			go func() { got, _ := answer(); done <- got }()

			req := waitDialog(t, dir)
			if test.unrecorded {
				// Reading an absent resolution still works; creating one does not.
				resolved := filepath.Join(dir, "resolved")
				if err := os.Chmod(resolved, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(resolved, 0o700) })
			}
			answerDialog(t, dir, req, test.option)
			if _, opt := extractSelectedOption(t, <-done); opt != "reject" {
				t.Fatalf("owner answer became local allow_once option %q; want reject", opt)
			}
		})
	}
}

// Review of #3108: a denial written at timer fire must beat allow_once,
// whether it was already waiting or arrived before the expiry record.
func TestOwnerDialogExpiryPreservesDenial(t *testing.T) {
	for _, test := range []struct {
		name           string
		beforeTimer    bool
		duringExpiry   bool
		wantResult     ownerAnswerResult
		wantOutcome    string
		wantOptionZero int
	}{
		{name: "waiting before timer", beforeTimer: true, wantResult: ownerAnswered, wantOutcome: dialog.OutcomeDenied, wantOptionZero: 1},
		{name: "written before expiry record", duringExpiry: true, wantResult: ownerRefused, wantOutcome: dialog.OutcomeExpired},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := newRoot(t)
			dir := bindRemote(t, root)
			options := []dialog.Option{
				{N: 1, Label: "Once", Value: "once", Scope: dialog.ScopeOnce},
				{N: 2, Label: "Reject", Value: "reject", Deny: true, Scope: dialog.ScopeOnce},
			}
			req := dialog.Request{ID: dialog.NewID(), Harness: "acp", Kind: dialog.HistoryKindPermission, Options: options, OpenedAt: time.Now().UTC()}
			if err := dialog.Open(dir, req); err != nil {
				t.Fatal(err)
			}
			if test.beforeTimer {
				answerDialog(t, dir, req, 2)
			}
			resolve := func(outcome, label, by string) bool {
				if test.duringExpiry && outcome == dialog.OutcomeExpired {
					answerDialog(t, dir, req, 2)
				}
				won, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: outcome, Label: label, By: by, At: time.Now().UTC()})
				return won && err == nil
			}
			chosen, result := finishOwnerDialog(dir, req.ID, options, resolve)
			if result != test.wantResult || chosen != test.wantOptionZero {
				t.Fatalf("finishOwnerDialog = (%d, %v); want (%d, %v)", chosen, result, test.wantOptionZero, test.wantResult)
			}
			resolved, ok, err := dialog.ReadResolved(dir, req.ID)
			if err != nil || !ok || resolved.Outcome != test.wantOutcome {
				t.Fatalf("resolution = %+v, %v, %v; want outcome %q", resolved, ok, err, test.wantOutcome)
			}
		})
	}
}

// Review of #3108: a transient answer read error must not close the poll.
func TestOwnerDialogDamagedAnswerFailsClosed(t *testing.T) {
	root := newRoot(t)
	dir := bindRemote(t, root)
	options := []dialog.Option{{N: 1, Label: "Once", Value: "once", Scope: dialog.ScopeOnce}}
	req := dialog.Request{ID: dialog.NewID(), Harness: "acp", Kind: dialog.HistoryKindPermission, Options: options, OpenedAt: time.Now().UTC()}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "answers", req.ID+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	resolve := func(outcome, label, by string) bool {
		outcomes = append(outcomes, outcome)
		won, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: outcome, Label: label, By: by, At: time.Now().UTC()})
		return won && err == nil
	}
	chosen, result, open, err := readOwnerAnswer(dir, req.ID, options, resolve)
	if err == nil || !open || result != ownerRefused || chosen != 0 {
		t.Fatalf("poll = (%d, %v, %v, %v); want (0, ownerRefused, true, read error)", chosen, result, open, err)
	}
	if len(outcomes) != 0 {
		t.Fatalf("poll resolved dialog with %v; want still open", outcomes)
	}
	chosen, result = finishOwnerDialog(dir, req.ID, options, resolve)
	if result != ownerRefused || chosen != 0 {
		t.Fatalf("timer = (%d, %v); want (0, ownerRefused)", chosen, result)
	}
	if len(outcomes) != 1 || outcomes[0] != dialog.OutcomeTerminal {
		t.Fatalf("timer resolutions = %v; want [terminal]", outcomes)
	}
}

// Review of #3108: agy-stream read but silently ignored allow_once.
func TestAgyStreamLogsPermissionPolicyIgnoredOnce(t *testing.T) {
	root := newRoot(t)
	var logBuf bytes.Buffer
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "agy", Log: &logBuf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	h.notice = AgyAutonomyNotice
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)
	reloadSeatSettings(t, h, root)
	const notice = `permission_policy="allow_once" is ignored by agy-stream`
	if got := strings.Count(logBuf.String(), notice); got != 1 {
		t.Fatalf("agy-stream policy notice count = %d; want 1; log:\n%s", got, logBuf.String())
	}
}

// Review of #3108: raw agent identifiers could split the audit log line.
func TestPermissionPolicyAuditQuotesAgentIdentifiers(t *testing.T) {
	root := newRoot(t)
	var logBuf bytes.Buffer
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode", Log: &logBuf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	h.setSession("s1\nforged")
	h.mu.Lock()
	h.turn = &turnCollect{sessionID: "s1\nforged", cancelled: make(chan struct{}), done: make(chan struct{})}
	h.mu.Unlock()
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)
	params := json.RawMessage(`{"sessionId":"s1\nforged","toolCall":{"toolCallId":"tc\nforged","title":"rm"},"options":[{"optionId":"once\nforged","name":"Once","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`)
	got, rpcErr := h.onRequest("session/request_permission", params)()
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if outcome, _ := extractSelectedOption(t, got); outcome != "selected" {
		t.Fatalf("outcome = %q; want selected", outcome)
	}
	log := logBuf.String()
	if !strings.Contains(log, `session "s1\nforged" tool call "tc\nforged" ("rm")`) || !strings.Contains(log, `(option "once\nforged")`) || strings.Contains(log, "tc\nforged") {
		t.Fatalf("audit line does not quote agent identifiers:\n%s", log)
	}
}
