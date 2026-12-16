package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

// coreBoundRequest builds one bound request for the refusal tests.
func coreBoundRequest() core.BoundRequest {
	return core.BoundRequest{
		Key:      requests.Key{CreatorHost: "local", TargetID: "claude:9", RequestID: "11111111-1111-4111-8111-111111111111"},
		Epoch:    SentinelUnpinned,
		Input:    protocol.SubmitInput{Text: "hello"},
		NotAfter: "2099-01-01T00:00:00Z",
	}
}

// tempHome builds a fake Claude home with a session registry for pid and
// optionally a transcript.
func tempHome(t *testing.T, pid int, reg *sessionRegistry) string {
	t.Helper()
	home := t.TempDir()
	dir := registryDir(defaultConfigDir(home))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestAttachResolvesRegistryAndTarget(t *testing.T) {
	home := tempHome(t, 4242, &sessionRegistry{
		Pid: 4242, SessionID: "abc-123", Cwd: "/tmp/proj", Kind: "interactive",
		MessagingSocketPath: "/tmp/cc-socks/4242.sock", Name: "sess/claude",
	})
	// cfg.Target wins: the manifest target is the identity the
	// endpoint addresses the adapter under; the registry name crosses a
	// trust boundary (local-process-writable file) and is only a fallback.
	att, err := Attach(config{Pid: 4242, Home: home, Target: "cc-1"})
	if err != nil {
		t.Fatalf("Attach refused a registered interactive session: %v", err)
	}
	s := att.Inspect()
	if s.Harness != "claude_code" {
		t.Fatalf("harness = %q, want claude_code (schema enum)", s.Harness)
	}
	if s.TargetID != "cc-1" {
		t.Fatalf("target = %q, want the manifest target cc-1", s.TargetID)
	}
	if s.Epoch != SentinelUnpinned {
		t.Fatalf("epoch = %q, want the unpinned sentinel (attach binds nothing)", s.Epoch)
	}
	// Honest projection: inspect and submit (the socket wire), nothing in
	// the interrupt family, and no approvals without cfg.Approve.
	if want := (protocol.Capabilities{Inspect: true, Submit: true, Terminal: "unavailable"}); s.Capabilities != want {
		t.Fatalf("capabilities = %+v, want %+v", s.Capabilities, want)
	}
	// Submit proves delivery only, so the projection is submitted, never
	// admitted: a relay share for Claude sets min_evidence submitted.
	if s.Evidence == nil || s.Evidence.Submit != protocol.EvidenceSubmitted {
		t.Fatalf("evidence projection = %+v, want submit evidence submitted", s.Evidence)
	}
}

// #2605 review: a registry session change must move the live sentinel.
func TestNativeSessionIDTracksChangedRegistrySession(t *testing.T) {
	if !noFollowSupported {
		t.Skip("stop-hook sentinels need no-follow files")
	}
	pid := os.Getpid()
	home := tempHome(t, pid, &sessionRegistry{Pid: pid, SessionID: "session-old", Kind: "interactive"})
	stateDir := filepath.Join(home, "state")
	att, err := Attach(config{Pid: pid, Home: home, Target: "cc-owner"}, WithStateDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	oldToken := att.boundToken
	raw, err := json.Marshal(sessionRegistry{Pid: pid, SessionID: "session-new", Kind: "interactive"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registryDir(defaultConfigDir(home)), strconv.Itoa(pid)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := att.NativeSessionID(); got != "session-new" {
		t.Fatalf("native session = %q", got)
	}
	current := PromptEndpoints(home, "session-new")
	if len(current) != 1 || current[0].StateDir != stateDir || current[0].Target != "cc-owner" || current[0].Instance == oldToken {
		t.Fatalf("new-session sentinels = %#v", current)
	}
	if stale := PromptEndpoints(home, "session-old"); len(stale) != 0 {
		t.Fatalf("old-session sentinels = %#v", stale)
	}
	staleToken, err := bindStopSession(home, "session-old", att.locator())
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(sessionRegistry{Pid: pid, SessionID: "session-old", Kind: "interactive"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registryDir(defaultConfigDir(home)), strconv.Itoa(pid)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := att.NativeSessionID(); got != "session-old" {
		t.Fatalf("resumed native session = %q", got)
	}
	resumed := PromptEndpoints(home, "session-old")
	if len(resumed) != 1 || resumed[0].Instance == staleToken || resumed[0].Instance == oldToken {
		t.Fatalf("crash-stale resumed-session sentinels = %#v", resumed)
	}
	if stale := PromptEndpoints(home, "session-new"); len(stale) != 0 {
		t.Fatalf("previous-session sentinels = %#v", stale)
	}
}

// #2605 review: a crash must not leave two sentinels for one attachment,
// and a serve that loses the owner lock must not remove the live one.
func TestSubscribeReplacesOnlyMatchingStaleSentinels(t *testing.T) {
	if !noFollowSupported {
		t.Skip("stop-hook sentinels need no-follow files")
	}
	pid := os.Getpid()
	home := tempHome(t, pid, &sessionRegistry{Pid: pid, SessionID: "session-crash", Kind: "interactive"})
	stateA, stateB := filepath.Join(home, "state-a"), filepath.Join(home, "state-b")
	attach := func(target, state string) *Attachment {
		t.Helper()
		att, err := Attach(config{Pid: pid, Home: home, Target: target}, WithStateDir(state))
		if err != nil {
			t.Fatal(err)
		}
		return att
	}
	stale := attach("cc-owner", stateA)     // its endpoint was killed: never unsubscribed
	otherRoot := attach("cc-owner", stateB) // another root's endpoint on the same tab
	otherTarget := attach("cc-other", stateA)
	replacement := attach("cc-owner", stateA)
	unsubscribe := replacement.Subscribe(func(core.NativeEvent) {})
	t.Cleanup(unsubscribe)
	loser := attach("cc-owner", stateA) // a second serve builds it, then loses the owner lock
	seen := map[string]bool{}
	for _, endpoint := range PromptEndpoints(home, "session-crash") {
		seen[endpoint.Instance] = true
	}
	for _, row := range []struct {
		name, token string
		want        bool
	}{
		{"stale", stale.boundToken, false},
		{"other root", otherRoot.boundToken, true},
		{"other target", otherTarget.boundToken, true},
		{"live replacement", replacement.boundToken, true},
		{"losing serve", loser.boundToken, true},
	} {
		if seen[row.token] != row.want {
			t.Errorf("%s sentinel present = %v, want %v", row.name, seen[row.token], row.want)
		}
	}
}

func TestAttachRefusesUnknownPidAndNonInteractive(t *testing.T) {
	home := t.TempDir()
	if _, err := Attach(config{Pid: 1, Home: home}); err == nil {
		t.Fatal("Attach accepted a pid with no session registry entry")
	}
	home = tempHome(t, 7, &sessionRegistry{Pid: 7, SessionID: "x", Kind: "background"})
	if _, err := Attach(config{Pid: 7, Home: home}); err == nil {
		t.Fatal("Attach accepted a non-interactive session")
	}
}

func TestSubmitRefusesWithoutInboundPrecondition(t *testing.T) {
	home := tempHome(t, 9, &sessionRegistry{Pid: 9, SessionID: "s9", Kind: "interactive", Cwd: "/tmp"})
	att, err := Attach(config{Pid: 9, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	admission, err := att.Submit(coreBoundRequest())
	if err != nil {
		t.Fatalf("Submit returned an error instead of a typed admission refusal: %v", err)
	}
	if admission.Admitted {
		t.Fatal("Submit admitted a request with no messaging socket (inbound precondition)")
	}
	if string(admission.Code) != "unsupported" {
		t.Fatalf("refusal code = %q, want unsupported", admission.Code)
	}
	// The refusal names the documented inbound precondition, not a
	// transient transport state.
	if !strings.Contains(admission.Message, "messaging socket") {
		t.Fatalf("refusal message does not state the inbound precondition: %q", admission.Message)
	}
}

func TestDeriveTargetValidatesAndFallsBack(t *testing.T) {
	// A protocol-invalid registry name falls back to the pid form:
	// the published id must always be addressable (ValidTargetID).
	got := deriveTarget(4242, &sessionRegistry{Name: "sess/claude"})
	if got != "claude:4242" {
		t.Fatalf("deriveTarget with invalid name = %q, want claude:4242", got)
	}
	if got := deriveTarget(4242, &sessionRegistry{Name: "cc-1"}); got != "cc-1" {
		t.Fatalf("deriveTarget with valid name = %q, want cc-1", got)
	}
	// Attach refuses an unvalidatable derived target rather than publishing it.
	home := tempHome(t, 5, &sessionRegistry{Pid: 5, SessionID: "s5", Kind: "interactive"})
	// "claude:5" is protocol-valid (letters, digits, ':' allowed), so a
	// plain pid fallback must attach and publish the pid form.
	att, err := Attach(config{Pid: 5, Home: home})
	if err != nil {
		t.Fatalf("Attach refused the pid-form fallback: %v", err)
	}
	if s := att.Inspect(); s.TargetID != "claude:5" {
		t.Fatalf("target = %q, want claude:5", s.TargetID)
	}
}

func TestNormalizeStatusProjectionVocabulary(t *testing.T) {
	// P2-1: the registry's foreign vocabulary is never published raw.
	for _, tc := range []struct{ in, want string }{
		{"idle", "idle"}, {"busy", "busy"}, {"shell", "busy"}, {"tool", "busy"},
		{"waitingForUserInput", "unknown"}, {"", "unknown"}, {"hostile:value", "unknown"},
	} {
		if got := normalizeStatus(tc.in); got != tc.want {
			t.Fatalf("normalizeStatus(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestRegistryLeafMustBeRegularFile pins that the session-registry path
// is local-process-writable: a non-regular file there (FIFO, directory) is
// refused by lstat BEFORE any read — os.ReadFile on a FIFO blocks
// unbounded, and this read runs under the endpoint's mutex.
func TestRegistryLeafMustBeRegularFile(t *testing.T) {
	home := tempHome(t, 77, &sessionRegistry{Pid: 77, SessionID: "s77", Kind: "interactive"})
	regPath := filepath.Join(registryDir(defaultConfigDir(home)), "77.json")
	// Directory at the leaf: refused, never read.
	if err := os.Remove(regPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(regPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readSessionRegistry(defaultConfigDir(home), 77); err == nil {
		t.Fatal("accepted a directory at the session-registry path")
	} else if !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("refusal does not name the file-type rule: %v", err)
	}
	testRegistryFIFO(t, home, regPath)
}

// TestRegistryOversizedRefusedBeforeRead pins that a registry
// file over the 64 KiB bound is refused on fi.Size() BEFORE any read —
// no os.ReadFile of a multi-GB file under the endpoint mutex — and the
// LimitReader caps the lstat-to-read growth window.
func TestRegistryOversizedRefusedBeforeRead(t *testing.T) {
	home := tempHome(t, 42, &sessionRegistry{Pid: 42, SessionID: "s42", Kind: "interactive"})
	regPath := filepath.Join(registryDir(defaultConfigDir(home)), "42.json")
	if err := os.Truncate(regPath, maxRegistryBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readSessionRegistry(defaultConfigDir(home), 42); err == nil {
		t.Fatal("accepted an oversized session registry")
	} else if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("refusal does not state the size bound: %v", err)
	}
	// Just under the bound parses fine.
	if err := os.Truncate(regPath, maxRegistryBytes-1); err != nil {
		t.Fatal(err)
	}
	// Truncated to a non-JSON blob is a parse error, NOT a size refusal —
	// proving the read path runs for in-bound files.
	if _, err := readSessionRegistry(defaultConfigDir(home), 42); err == nil {
		t.Fatal("expected a JSON parse error for the truncated blob")
	} else if strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("in-bound file was size-refused: %v", err)
	}
}

// Regression (review of the reattach branch): a registry entry left by an
// earlier process with the same pid named that process's session, and was
// read as the live process's. An entry written before the process started
// is refused.
func TestSessionOfProcessRefusesAnEntryFromBeforeTheProcess(t *testing.T) {
	dir, pid, started := t.TempDir(), os.Getpid(), time.Now()
	raw, _ := json.Marshal(sessionRegistry{Pid: pid, SessionID: "s-old", UpdatedAt: started.Add(-time.Hour).UnixMilli()})
	path := filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := SessionOfProcess(dir, pid, started); err == nil {
		t.Fatalf("session = %+v; want the earlier process's entry refused", s)
	}
}
