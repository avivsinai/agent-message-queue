package host

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

	// Operator-owned settings.json with permission_policy=allow_once selects
	// allow_once (never allow_always) and logs an audit line.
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
	if !strings.Contains(logBuf.String(), `auto-approved tool call tc-1 ("run tests") under local permission_policy=allow_once (option once)`) {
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

func TestLocalPermissionPolicyInvalidSettingsFailsClosedToDeny(t *testing.T) {
	root := newRoot(t)
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })

	// Enable allow_once first.
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)
	if got := h.permissionPolicy(); got != permissionPolicyAllowOnce {
		t.Fatalf("policy = %q; want %q", got, permissionPolicyAllowOnce)
	}

	// Corrupt JSON must reset permission_policy fail-closed to deny.
	writeSeatSettings(t, root, "grok", `{not-json`)
	reloadSeatSettings(t, h, root)
	if got := h.permissionPolicy(); got != permissionPolicyDeny {
		t.Fatalf("corrupted settings retained policy %q; want %q", got, permissionPolicyDeny)
	}

	// Re-enable, then set an unsupported policy value ("allow_always"): must reset to deny.
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	reloadSeatSettings(t, h, root)
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_always"}`)
	reloadSeatSettings(t, h, root)
	if got := h.permissionPolicy(); got != permissionPolicyDeny {
		t.Fatalf("invalid policy value retained %q; want %q", got, permissionPolicyDeny)
	}
}

func TestInteractiveBuzzDenialOverridesLocalAllowOncePolicy(t *testing.T) {
	root := newRoot(t)
	dir := bindRemote(t, root)
	writeSeatSettings(t, root, "grok", `{"permission_policy":"allow_once"}`)
	h, err := Open(Config{Root: root, Me: "grok", Cwd: root, Version: "test", Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	reloadSeatSettings(t, h, root)
	h.setSession("s1")

	params := json.RawMessage(`{"sessionId":"s1","toolCall":{"toolCallId":"tc-3","title":"rm"},"options":[{"optionId":"once","name":"Once","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`)
	answer := h.onRequest("session/request_permission", params)
	done := make(chan any, 1)
	go func() { got, _ := answer(); done <- got }()

	req := waitDialog(t, dir)
	answerDialog(t, dir, req, 2) // owner explicitly denies
	if _, opt := extractSelectedOption(t, <-done); opt != "reject" {
		t.Fatalf("owner Buzz denial was overridden by local allow_once: got %q", opt)
	}
}
