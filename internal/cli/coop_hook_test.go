package cli

// Purpose: guards the co-op hooks that amq coop install-hooks writes. The
// preamble test breaks if a participant's SessionStart misses its handle,
// session or unread count, or prints anything but the hook JSON. The stop
// tests break if new mail does not block once, a repeat in the chain blocks
// again, or a live wake's doorbell mail blocks. The installer test breaks if
// an entry loses its participant gate or matcher, if the waiter entries are
// missing or replace the others, or if old project entries that run the
// co-op scripts go unreported. Its Codex part breaks if the Codex wait hook
// is not written to $CODEX_HOME/hooks.json as an async entry on SessionStart
// and Stop behind the gate on the Codex identity store.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

func TestCoopHookSessionStartPrintsThePreamble(t *testing.T) {
	clearSendMailboxTestEnv(t)
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	root := filepath.Join(base, "collab")
	queue := filepath.Join(dir, "queue")
	for _, r := range []string{root, filepath.Join(base, "other"), queue} {
		if err := runInit([]string{"--root", r, "--agents", "claude,codex"}); err != nil {
			t.Fatal(err)
		}
		if _, err := captureStdout(t, func() error {
			return runSend([]string{"--root", r, "--me", "codex", "--to", "claude", "--body", "hi"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name             string
		root, base, sesh string
		want             []string // empty: the hook prints nothing
	}{
		{"pinned session", root, base, "collab", []string{"me=claude session=collab peers=codex", "Inbox: 1 unread.", "Requests still owed an answer: amq thread open --owed-by claude."}},
		// Regression (#1171 review): AM_ROOT names one session and the pin
		// another; amq env refuses this, so the hook must not pick a side.
		{"pin names another session", filepath.Join(base, "other"), base, "collab", nil},
		// Regression (#1171 review): the session came from .amqrc discovery,
		// so a malformed .amqrc near AM_ROOT printed a warning.
		{"no pin, malformed .amqrc nearby", queue, "", "", []string{"me=claude peers=codex", "Inbox: 1 unread.", "Requests still owed an answer: amq thread open --owed-by claude."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envMe, "claude")
			t.Setenv(envRoot, tc.root)
			setOptionalEnv(t, envBaseRoot, tc.base, tc.base != "")
			setOptionalEnv(t, envSession, tc.sesh, tc.sesh != "")
			stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
			if stderr != "" {
				t.Fatalf("stderr = %q, want none", stderr)
			}
			if tc.want == nil {
				if stdout != "" {
					t.Fatalf("stdout = %q, want none", stdout)
				}
				return
			}
			var got struct {
				HookSpecificOutput struct {
					HookEventName     string `json:"hookEventName"`
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("output %q: %v", stdout, err)
			}
			for _, want := range tc.want {
				if got.HookSpecificOutput.HookEventName != "SessionStart" || !strings.Contains(got.HookSpecificOutput.AdditionalContext, want) {
					t.Fatalf("preamble = %+v, want SessionStart with %q", got.HookSpecificOutput, want)
				}
			}
		})
	}
}

func TestCoopSessionStartShowsActiveStandingOrders(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	if err := runInit([]string{"--root", base, "--agents", "user,claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runSession([]string{"create", "collab", "--root", base}) }); err != nil {
		t.Fatal(err)
	}
	send := func(body string, labels []string, context string, refs string) string {
		t.Helper()
		created := time.Now().UTC()
		id, err := format.NewMessageID(created)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if context != "" {
			if err := json.Unmarshal([]byte(context), &fields); err != nil {
				t.Fatal(err)
			}
		}
		message := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: "standing-orders", Kind: "decision", Labels: labels, Context: fields, Created: created.Format(time.RFC3339Nano)}, Body: body + "\n"}
		if refs != "" {
			message.Header.Refs = []string{refs}
		}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(base, "user"), id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	releaseID := send("Use the release checklist.", []string{"standing-order"}, "", "")
	send("Review every diff.", []string{"standing-order"}, `{"order_audience_role":"reviewer"}`, "")
	send("Keep collab synchronized.", []string{"standing-order"}, `{"order_audience_session":"collab"}`, "")
	send("Builders only.", []string{"standing-order"}, `{"order_audience_role":"builder"}`, "")
	send("Another session.", []string{"standing-order"}, `{"order_audience_session":"other"}`, "")
	old := send("Withdraw this order.", []string{"standing-order"}, "", "")
	send("Standing order withdrawn.", []string{"standing-order-withdrawn"}, "", old)

	root := filepath.Join(base, "collab")
	identity := []byte(`{"schema":1,"handle":"claude","harness":"claude","observed_at":"2026-12-12T00:00:00Z","launch":{"role":"reviewer"}}`)
	if err := os.WriteFile(filepath.Join(root, "agents", "claude", "identity.json"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	setOptionalEnv(t, envBaseRoot, base, true)
	setOptionalEnv(t, envSession, "collab", true)
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	warmed, err := readStandingOrders(root, "claude", "collab", time.Now(), true)
	if err != nil || len(warmed.orders) != 3 {
		t.Fatalf("warm orders = %+v, err=%v", warmed, err)
	}
	stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
	if stderr != "" {
		t.Fatalf("stderr = %q, want none", stderr)
	}
	var got struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	context := got.HookSpecificOutput.AdditionalContext
	for _, want := range []string{"Standing order: Use the release checklist.", "Standing order: Review every diff.", "Standing order: Keep collab synchronized."} {
		if !strings.Contains(context, want) {
			t.Errorf("preamble = %q, want %q", context, want)
		}
	}
	for _, unwanted := range []string{"Builders only.", "Another session.", "Withdraw this order."} {
		if strings.Contains(context, unwanted) {
			t.Errorf("preamble = %q, must omit %q", context, unwanted)
		}
	}
	t.Setenv(envMe, "user")
	t.Setenv(envRoot, base)
	setOptionalEnv(t, envSession, "", false)
	send("Standing order withdrawn.", []string{"standing-order-withdrawn"}, "", releaseID)
	send("Use the replacement checklist.", []string{"standing-order"}, "", releaseID)
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	setOptionalEnv(t, envSession, "collab", true)
	cached, stderr := captureOutput(t, func() error {
		return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now().Add(15*24*time.Hour))
	})
	if stderr != "" || !strings.Contains(cached, "Standing order: Use the replacement checklist.") ||
		!strings.Contains(cached, "Standing order: Review every diff.") || !strings.Contains(cached, "Standing order: Keep collab synchronized.") ||
		strings.Contains(cached, "Standing order: Use the release checklist.") {
		t.Fatalf("cached preamble = %q, stderr = %q", cached, stderr)
	}
}

func TestCoopStandingOrderScanCountsOnlyNewHeaders(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	if err := runInit([]string{"--root", base, "--agents", "user,claude"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("2026-01-01T00-00-00.000Z_pid1_%08x", i)
		message := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: "history", Kind: "status", Created: "2026-01-01T00:00:00Z"}, Body: "old\n"}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(base, "user"), id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, base)
	setOptionalEnv(t, envBaseRoot, base, true)
	now := time.Now()
	cachePath := filepath.Join(base, "extensions", "thread-turn-cache", "user", "standing-orders-v2.json")
	first, err := readStandingOrders(base, "claude", "", now, false)
	if err != nil || first.warning != nil || first.headerReads != 0 || len(first.orders) != 0 {
		t.Fatalf("read without cache = %+v, err=%v", first, err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("SessionStart created a cache file: %v", err)
	}
	cold, err := readStandingOrders(base, "claude", "", now, true)
	if err != nil || cold.warning != nil || cold.headerReads != 20 || len(cold.orders) != 0 {
		t.Fatalf("cold owner read = %+v, err=%v", cold, err)
	}
	before, _, err := fsq.LstatVersion(cachePath, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := readStandingOrders(base, "claude", "", now.Add(time.Second), false)
	if err != nil || second.warning != nil || second.headerReads != 0 {
		t.Fatalf("warm empty read = %+v, err=%v", second, err)
	}
	after, _, err := fsq.LstatVersion(cachePath, now.Add(time.Second))
	if err != nil || before != after {
		t.Fatalf("warm SessionStart rewrote the cache: before=%+v after=%+v err=%v", before, after, err)
	}
	id, err := format.NewMessageID(now.Add(2 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	order := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: "standing-orders", Kind: "decision", Labels: []string{"standing-order"}, Created: now.Add(2 * time.Second).UTC().Format(time.RFC3339Nano)}, Body: "new order\n"}
	data, err := order.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(base, "user"), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	third, err := readStandingOrders(base, "claude", "", now.Add(2*time.Second), false)
	if err != nil || third.warning != nil || third.headerReads != 1 || len(third.orders) != 1 {
		t.Fatalf("read with one new order = %+v, err=%v", third, err)
	}
	if _, err := readStandingOrders(base, "claude", "", now.Add(2*time.Second), true); err != nil {
		t.Fatal(err)
	}
	fourth, err := readStandingOrders(base, "claude", "", now.Add(3*time.Second), false)
	if err != nil || fourth.warning != nil || fourth.headerReads != 0 || len(fourth.orders) != 1 {
		t.Fatalf("warmed new order read = %+v, err=%v", fourth, err)
	}
}

func TestCoopStandingOrderScanIncludesDelayedRename(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	if err := runInit([]string{"--root", base, "--agents", "user,claude"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, base)
	setOptionalEnv(t, envBaseRoot, base, true)
	now := time.Now().UTC()
	t.Setenv(envMe, "user")
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", base, "--me", "user", "--to", "user", "--allow-self", "--notify", "passive", "--kind", "decision", "--thread", "standing-orders", "--labels", "standing-order", "--body", "initial order", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(base, "extensions", "thread-turn-cache", "user", "standing-orders-v2.json")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("owner send did not create the cache: %v", err)
	}
	t.Setenv(envMe, "claude")
	created := now.Add(-50 * time.Millisecond)
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	order := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: "standing-orders", Kind: "decision", Labels: []string{"standing-order"}, Created: created.Format(time.RFC3339Nano)}, Body: "late order\n"}
	data, err := order.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(base, "user"), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := readStandingOrders(base, "claude", "", now.Add(time.Millisecond), false)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, order := range read.orders {
		if order.Body == "late order\n" {
			found = true
		}
	}
	if !found {
		t.Fatalf("delayed rename read = %+v", read)
	}
}

func TestCoopStandingOrderOwnerActionCreatesWarningBaseline(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	if err := runInit([]string{"--root", base, "--agents", "user,claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runSession([]string{"create", "collab", "--root", base}) }); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(fsq.AgentBase(base, "user"), "inbox", "cur", "2026-01-01T00-00-00.000Z_pid1_deadbeef.md")
	if err := os.WriteFile(badPath, []byte("not valid frontmatter\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "user")
	t.Setenv(envRoot, base)
	setOptionalEnv(t, envBaseRoot, base, true)
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", base, "--me", "user", "--to", "user", "--allow-self", "--notify", "passive", "--kind", "decision", "--thread", "standing-orders", "--labels", "standing-order", "--body", "Never skip tests", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(base, "extensions", "thread-turn-cache", "user", "standing-orders-v2.json")
	data, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var cache turnOwedCacheDocument
	if err := json.Unmarshal(data, &cache); err != nil || cache.ScannedAt != "" {
		t.Fatalf("baseline scanned_at = %q, err=%v", cache.ScannedAt, err)
	}
	root := filepath.Join(base, "collab")
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	setOptionalEnv(t, envSession, "collab", true)
	stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
	if stderr != "" || !strings.Contains(stdout, "Standing order: Never skip tests") || !strings.Contains(stdout, "Some standing-order messages could not be read") {
		t.Fatalf("preamble = %q, stderr = %q", stdout, stderr)
	}
}

func TestCoopStandingOrderScanKeepsUnsettledMove(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	if err := runInit([]string{"--root", base, "--agents", "user,claude"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, base)
	setOptionalEnv(t, envBaseRoot, base, true)
	created := time.Now().Add(-time.Hour).UTC()
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	message := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: "standing-orders", Kind: "decision", Labels: []string{"standing-order"}, Created: created.Format(time.RFC3339Nano)}, Body: "keep me\n"}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(fsq.AgentBase(base, "user"), "inbox", "new", id+".md")
	if err := os.WriteFile(newPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	now := time.Now()
	initial, err := readStandingOrders(base, "claude", "", now, true)
	if err != nil || len(initial.orders) != 1 {
		t.Fatalf("initial read = %+v, err=%v", initial, err)
	}
	curPath := filepath.Join(fsq.AgentBase(base, "user"), "inbox", "cur", id+".md")
	if err := os.Rename(newPath, curPath); err != nil {
		t.Fatal(err)
	}
	moved, err := readStandingOrders(base, "claude", "", now.Add(time.Second), false)
	if err != nil || len(moved.orders) != 1 {
		t.Fatalf("unsettled move read = %+v, err=%v", moved, err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	settled, err := readStandingOrders(base, "claude", "", now.Add(2*time.Second), false)
	if err != nil || len(settled.orders) != 1 || settled.orders[0].Body != "keep me\n" {
		t.Fatalf("settled move read = %+v, err=%v", settled, err)
	}
}

func TestCoopSessionStartAttendedPreamble(t *testing.T) {
	clearSendMailboxTestEnv(t)
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	setAttendedForTest(t, root, "claude")

	stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
	if stderr != "" {
		t.Fatalf("stderr = %q, want none", stderr)
	}
	var got struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("output %q: %v", stdout, err)
	}
	want := "Attended seat: no automatic wake."
	if !strings.Contains(got.HookSpecificOutput.AdditionalContext, want) {
		t.Fatalf("attended preamble = %q, want it to contain %q", got.HookSpecificOutput.AdditionalContext, want)
	}
	if strings.Contains(got.HookSpecificOutput.AdditionalContext, "At a prompt") || !strings.Contains(got.HookSpecificOutput.AdditionalContext, "When mail shows at a prompt or turn end, run amq drain --for-turn. Do not run a watcher or polling loop.") {
		t.Fatalf("attended preamble lost its drain or polling instructions: %q", got.HookSpecificOutput.AdditionalContext)
	}
	if strings.Contains(got.HookSpecificOutput.AdditionalContext, "A wake rings this terminal") {
		t.Fatalf("attended preamble = %q, want no typed-doorbell case", got.HookSpecificOutput.AdditionalContext)
	}
}

func TestCoopCompactionStartsAndCompletesInOneSession(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "claude")
	base := `{"hook_event_name":"SessionStart","session_id":"session-one","source":"compact"}`
	path := filepath.Join(fsq.AgentBase(root, "claude"), coopCompactionStateFile)
	if err := writeCoopCompaction(strings.NewReader(`{"hook_event_name":"PreCompact","session_id":"session-one"}`)); err != nil {
		t.Fatal(err)
	}
	var before coopCompactionState
	if _, ok := readCoopHookRecord(path, &before); !ok || before.Schema != 1 || before.Session != "session-one" {
		t.Fatalf("PreCompact record = %+v, valid=%t", before, ok)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	// The resumed session ends its own pending grace; it cannot extend it.
	// (The raw input is actual Claude JSON, not a clock-controlled record.)
	completeCoopCompaction(strings.NewReader(base), root, "claude")
	var after coopCompactionState
	if _, ok := readCoopHookRecord(path, &after); !ok || after.Source != "compact" || after.Session != "session-one" {
		t.Fatalf("compact session record = %+v, valid=%t", after, ok)
	}
}

func TestCoopInstallHooksWritesTheGatedEntryAndListsOldOnes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"scripts/claude-session-start.sh"}]}]}}`
	if err := os.WriteFile(filepath.Join(project, ".claude", "settings.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)

	out, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "claude-session-start.sh") {
		t.Fatalf("install output does not list the old project entry:\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command     string `json:"command"`
				Timeout     int    `json:"timeout"`
				AsyncRewake bool   `json:"asyncRewake"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	// Every entry starts no amq in a session that does not take part: one
	// with no AM_ME and no binding file for its Claude session or its chat.
	store := `[ -e '` + filepath.Join(home, ".amq", "claude-sessions", "sessions") + `/'"${`
	gate := coopHookMarker + `[ -n "${AM_ME-}" ] || ` + store + `CLAUDE_CODE_SESSION_ID-}".json ] || ` + store + `CLAUDE_CODE_HOST_SESSION_ID-}".json ] || exit 0; `
	amq := hookfile.GuardAbsentBinary(mustExecutable(t), "", "--no-update-check coop hook ")
	for _, want := range []struct {
		event, matcher, command string
		rewake                  bool
	}{
		{"SessionStart", coopSessionStartSources, gate + hookfile.GuardAbsentBinary(mustExecutable(t), "exec ", "--no-update-check coop hook session-start"), false},
		{"PreCompact", "", gate + amq + "pre-compact || true", false},
		{"Stop", "", gate + amq + "stop || true", false},
		{"UserPromptSubmit", "", gate + amq + "prompt || true", false},
		// The waiter rings with exit 10; only that becomes the 2 that wakes
		// the session, so a usage error of an older amq never rings.
		{"SessionStart", coopSessionStartSources, gate + amq + "wait; [ $? -ne 10 ] || exit 2", true},
		{"Stop", "", gate + amq + "wait; [ $? -ne 10 ] || exit 2", true},
	} {
		found := 0
		for _, group := range settings.Hooks[want.event] {
			if len(group.Hooks) == 1 && group.Hooks[0].Command == want.command {
				found++
				if group.Matcher != want.matcher || group.Hooks[0].AsyncRewake != want.rewake ||
					(want.rewake && group.Hooks[0].Timeout != coopWaitTimeout) ||
					(!want.rewake && group.Hooks[0].Timeout != 2) {
					t.Fatalf("%s entry = %+v, want matcher %q asyncRewake %v", want.event, group, want.matcher, want.rewake)
				}
			}
		}
		wantGroups := 2
		if want.event == "UserPromptSubmit" || want.event == "PreCompact" {
			wantGroups = 1
		}
		if found != 1 || len(settings.Hooks[want.event]) != wantGroups {
			t.Fatalf("%s = %+v, want the co-op entry and the waiter entry, with %q once", want.event, settings.Hooks[want.event], want.command)
		}
	}
	// A second install converges: the waiter does not replace the guard.
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) }); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil || !bytes.Equal(again, raw) {
		t.Fatalf("second install changed the settings (%v):\n%s", err, again)
	}

	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--harness", "codex"}) }); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join(codexHome, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var codex struct {
		Hooks map[string][]struct {
			Matcher *string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &codex); err != nil {
		t.Fatal(err)
	}
	wait := coopHookMarker + `[ -n "${AM_ME-}" ] || [ -d '` + filepath.Join(home, ".amq", "codex-threads", "threads") + `' ] || exit 0; ` +
		amq + "codex-wait || true"
	stopCount := 0
	for _, event := range []string{"SessionStart", "Stop"} {
		for _, group := range codex.Hooks[event] {
			if len(group.Hooks) != 1 || group.Matcher != nil {
				t.Errorf("Codex %s group = %+v, want one handler and no matcher", event, group)
				continue
			}
			hook := group.Hooks[0]
			switch {
			case hook.Command == wait:
				if !hook.Async || hook.Timeout != coopWaitTimeout {
					t.Errorf("Codex %s wait = %+v, want an async long-running waiter", event, hook)
				}
			case strings.HasPrefix(hook.Command, codexStopHookMarker) && event == "Stop" && !hook.Async && hook.Timeout == 2 && strings.Contains(hook.Command, " coop hook codex-stop || true"):
				stopCount++
			default:
				t.Errorf("Codex %s unexpected entry = %+v", event, group)
			}
		}
	}
	if stopCount != 1 {
		t.Errorf("Codex Stop entries = %d, want one synchronous attended-stop hook", stopCount)
	}
	prompt := strings.Replace(wait, "codex-wait", "codex-prompt", 1)
	if groups := codex.Hooks["UserPromptSubmit"]; len(codex.Hooks) != 3 || len(groups) != 1 || groups[0].Matcher != nil || len(groups[0].Hooks) != 1 ||
		groups[0].Hooks[0].Command != prompt || groups[0].Hooks[0].Async || groups[0].Hooks[0].Timeout != 2 {
		t.Fatalf("Codex UserPromptSubmit = %+v of %d events, want one entry running %q", groups, len(codex.Hooks), prompt)
	}
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--harness", "codex"}) }); err != nil {
		t.Fatal(err)
	}
	if again, err := os.ReadFile(filepath.Join(codexHome, "hooks.json")); err != nil || !bytes.Equal(again, raw) {
		t.Fatalf("second Codex install changed the hooks (%v):\n%s", err, again)
	}
	if _, err := captureStdout(t, func() error { return runCoopUninstallHooks([]string{"--harness", "codex"}) }); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadFile(filepath.Join(codexHome, "hooks.json")); err != nil || bytes.Contains(left, []byte(coopHookMarker)) {
		t.Fatalf("Codex uninstall left co-op entries (%v):\n%s", err, left)
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestCoopHookStopBlocksOnceForNewMail(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "collab")

	stop := func(active string) string {
		t.Helper()
		var out bytes.Buffer
		if err := writeCoopStop(strings.NewReader(`{"stop_hook_active":`+active+`}`), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := stop("false"); !strings.Contains(got, `"decision":"block"`) || !strings.Contains(got, "session=collab") {
		t.Fatalf("first stop = %q, want a block naming the session", got)
	}
	if got := stop("true"); got != "" {
		t.Fatalf("repeat stop = %q, want no output", got)
	}
	info, err := os.Stat(filepath.Join(root, "agents", "claude", coopStopStateFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file = %v, %v; want mode 0600", info, err)
	}
}

func TestCoopPromptAddsUnreadContextOnlyForAHumanPrompt(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi", "--notify", "passive"})
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "collab")

	// Issue #1660: the same unread passive message counts on a human
	// prompt but cannot block Stop.
	var stop bytes.Buffer
	if err := writeCoopStop(strings.NewReader(`{}`), &stop); err != nil || stop.Len() != 0 {
		t.Fatalf("passive-only Stop: output %q, error %v", stop.String(), err)
	}

	var out bytes.Buffer
	if err := writeCoopPrompt(strings.NewReader(`{"prompt":"hello"}`), &out); err != nil {
		t.Fatal(err)
	}
	var response struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if got := response.HookSpecificOutput; got.HookEventName != "UserPromptSubmit" ||
		!strings.Contains(got.AdditionalContext, "1 unread AMQ message") || !strings.Contains(got.AdditionalContext, "session=collab") {
		t.Fatalf("prompt response = %+v", got)
	}
	out.Reset()
	// review of agent-message-queue-4tid: a long prompt lost the notice
	longPrompt := fmt.Sprintf(`{"prompt":%q}`, strings.Repeat("a", 1<<20))
	if err := writeCoopPrompt(strings.NewReader(longPrompt), &out); err != nil || !strings.Contains(out.String(), `"hookEventName":"UserPromptSubmit"`) {
		t.Fatalf("long prompt: output %q, error %v", out.String(), err)
	}
	out.Reset()
	for _, doorbell := range []string{harness.Doorbell, harness.LegacyDoorbell} {
		if err := writeCoopPrompt(strings.NewReader(`{"prompt":"`+doorbell+`"}`), &out); err != nil || out.Len() != 0 {
			t.Fatalf("own doorbell %q: output %q, error %v", doorbell, out.String(), err)
		}
	}
	listed, err := captureStdout(t, func() error {
		return runList([]string{"--new", "--json"})
	})
	if err != nil || !strings.Contains(listed, `"notify": "passive"`) {
		t.Fatalf("passive list: output %q, error %v", listed, err)
	}
	drained := runDrainJSON(t, root, "claude", 100, false)
	if len(drained.Drained) != 1 || drained.Drained[0].Notify != format.NotifyPassive {
		t.Fatalf("passive drain = %+v", drained)
	}
	read, err := captureStdout(t, func() error {
		return runRead([]string{"--id", drained.Drained[0].ID, "--json"})
	})
	if err != nil || !strings.Contains(read, `"notify": "passive"`) {
		t.Fatalf("passive read: output %q, error %v", read, err)
	}
	out.Reset()
	if err := writeCoopPrompt(strings.NewReader(`{"prompt":"hello"}`), &out); err != nil || out.Len() != 0 {
		t.Fatalf("empty inbox: output %q, error %v", out.String(), err)
	}

	// Issue #1660: malformed intent still reaches Stop so drain can
	// diagnose the corrupt message and move it to the DLQ.
	original, err := os.ReadFile(filepath.Join(fsq.AgentInboxCur(root, "claude"), drained.Drained[0].ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	malformed := bytes.Replace(original, []byte(`"passive"`), []byte(`false`), 1)
	if _, err := deliverToInboxForTest(t, root, "claude", "malformed.md", malformed); err != nil {
		t.Fatal(err)
	}
	if err := writeCoopStop(strings.NewReader(`{}`), &stop); err != nil || !strings.Contains(stop.String(), `"decision":"block"`) {
		t.Fatalf("malformed notify Stop: output %q, error %v", stop.String(), err)
	}
	invalid := runDrainJSON(t, root, "claude", 100, true)
	if len(invalid.Drained) != 1 || !invalid.Drained[0].MovedToDLQ {
		t.Fatalf("malformed notify drain = %+v", invalid)
	}
}

// Regression (#1152): under a live wake every turn end blocked for mail the
// doorbell was about to deliver. Only mail created at or before the wake's
// baseline_at, the cohort it never rings for, may block.
func TestCoopStopUnderALiveWakeCountsOnlyBaselineMail(t *testing.T) {
	baseline := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	before := coopStopMessage{ID: "before", Created: baseline.Add(-time.Second).Format(time.RFC3339Nano)}
	after := coopStopMessage{ID: "after", Created: baseline.Add(time.Second).Format(time.RFC3339Nano)}
	fresh := coopStopState{Schema: 1, BlockedIDs: []string{}}

	if _, out := decideCoopStop([]coopStopMessage{after}, &baseline, fresh, false, "root=r session=s"); out != nil {
		t.Fatalf("mail after the baseline: %v, want no block", out)
	}
	next, out := decideCoopStop([]coopStopMessage{before, after}, &baseline, fresh, false, "root=r session=s")
	if out["decision"] != "block" || !slices.Equal(next.BlockedIDs, []string{"before"}) {
		t.Fatalf("mail at the baseline: %v blocked %v, want a block for before only", out, next.BlockedIDs)
	}
}

// An attended seat has no baseline cut: the attended wake
// types nothing, so mail created after its baseline would never be
// reported anywhere else. The decide function takes no baseline, so the
// unit case is that mail after a live wake's baseline is reported.
func sendCodexToClaudeForAttendedTest(t *testing.T, root string) {
	t.Helper()
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
}

// setAttendedForTest writes the agent's settings file with attended on.
func setAttendedForTest(t *testing.T, root, me string) {
	t.Helper()
	path := filepath.Join(fsq.AgentBase(root, me), wakeSettingsFileName)
	raw, err := json.Marshal(map[string]any{"schema": 1, "settings": map[string]bool{"attended": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An attended seat reports pending mail at a real turn end through
// writeCoopStop: the notice shows, no block is returned, a repeat for the
// same mail prints nothing, and a second message gets exactly one more
// notice. No live wake exists here, so there is no baseline to cut with —
// and the attended path never cuts by baseline anyway.
func TestCoopStopAttendedReportsPendingMailWithoutAWake(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	sendCodexToClaudeForAttendedTest(t, root)
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "collab")
	setAttendedForTest(t, root, "claude")

	var out bytes.Buffer
	stop := func() string {
		t.Helper()
		out.Reset()
		if err := writeCoopStop(strings.NewReader(`{"stop_hook_active":false}`), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := stop()
	if !strings.Contains(first, "unread message(s)") {
		t.Fatalf("attended stop = %q, want the unread notice", first)
	}
	if strings.Contains(first, `"decision":"block"`) {
		t.Fatalf("attended stop = %q, want no block", first)
	}
	// A repeat for the same mail prints nothing: NoticedIDs already covers it.
	if got := stop(); got != "" {
		t.Fatalf("repeat attended stop = %q, want no output", got)
	}
	// A second message prints one more notice, once.
	sendCodexToClaudeForAttendedTest(t, root)
	second := stop()
	if !strings.Contains(second, "2 unread message(s)") {
		t.Fatalf("second attended stop = %q, want the notice for both messages", second)
	}
	if got := stop(); got != "" {
		t.Fatalf("repeat after both noticed = %q, want no output", got)
	}
}

// A drained message leaves the attended Stop state at the next turn end:
// the state holds exactly the ids still pending, so it does not grow with
// every message ever reported. The previous ids are what keeps the notice
// from repeating, not what the state keeps.
func TestCoopStopAttendedStateHoldsOnlyPendingIDs(t *testing.T) {
	old := coopStopState{Schema: 1, NoticedIDs: []string{"already-drained"}}
	if got := decideCoopStopAttended(nil, old); len(got.NoticedIDs) != 0 {
		t.Fatalf("empty inbox still records %v, want an empty state", got.NoticedIDs)
	}
	kept := coopStopMessage{ID: "kept", Created: "2026-11-22T12:00:00Z"}
	got := decideCoopStopAttended([]coopStopMessage{kept}, old)
	if !slices.Equal(got.NoticedIDs, []string{"kept"}) {
		t.Fatalf("drained mail kept in state: %v, want [kept]", got.NoticedIDs)
	}
	if !slices.Equal(got.BlockedIDs, old.BlockedIDs) {
		t.Fatalf("attended seat changed BlockedIDs: %v, want it untouched", got.BlockedIDs)
	}
	// An id an earlier unattended block reported stays reported: an attended
	// seat that keeps it pending reports it again only as a systemMessage
	// count, never as a second block. Called with the OLD state, as the hook
	// does — against the next state every pending id is already noticed.
	blockedOld := coopStopState{Schema: 1, BlockedIDs: []string{"kept"}}
	if fresh := freshAttendedIDs([]coopStopMessage{kept}, blockedOld.NoticedIDs, blockedOld.BlockedIDs); len(fresh) != 0 {
		t.Fatalf("blocked id reported again by freshAttendedIDs: %v, want none", fresh)
	}
	// Drained mail leaves the unattended state too: decideCoopStop prunes
	// NoticedIDs to ids still pending at the same turn end.
	drained := coopStopState{Schema: 1, NoticedIDs: []string{"gone", "kept"}}
	next, out := decideCoopStop([]coopStopMessage{kept}, nil, drained, false, "root=r session=s")
	if !slices.Equal(next.NoticedIDs, []string{"kept"}) {
		t.Fatalf("unattended state keeps drained mail: %v, want [kept]", next.NoticedIDs)
	}
	if out == nil {
		t.Fatal("unattended stop with fresh mail blocked, want a block decision")
	}
	// A noticed id that is pending but after the wake baseline stays in
	// NoticedIDs: the wake does not ring for it, yet it is unread, so
	// attended on again must not print a second systemMessage for it.
	baseline := time.Now().Add(-time.Hour)
	after := coopStopMessage{ID: "after", Created: baseline.Add(time.Second).Format(time.RFC3339Nano)}
	noticed := coopStopState{Schema: 1, NoticedIDs: []string{"after"}}
	keptNext, _ := decideCoopStop([]coopStopMessage{after}, &baseline, noticed, false, "root=r session=s")
	if !slices.Equal(keptNext.NoticedIDs, []string{"after"}) {
		t.Fatalf("noticed id after the baseline pruned: %v, want [after]", keptNext.NoticedIDs)
	}
}

func TestCoopStopAllowsTheStopAfterFiveBlocksInAChain(t *testing.T) {
	old := coopStopState{Schema: 1, BlockedIDs: []string{"a"}, ChainBlocks: coopStopBlockLimit}
	next, out := decideCoopStop([]coopStopMessage{{ID: "a"}, {ID: "b"}}, nil, old, true, "root=r session=s")
	if !strings.Contains(out["systemMessage"], "budget exhausted") || next.ChainBlocks != 0 {
		t.Fatalf("sixth block: %v chain %d, want a notice and a reset chain", out, next.ChainBlocks)
	}
}

// The preamble's unread count skips a corrupt message, as amq list --new
// does (audit 2026-11-10).
func TestCoopHookUnreadSkipsACorruptMessage(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "claude", "inbox", "new", "corrupt.md"), []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := coopHookUnread(root, "claude"); got != 1 || err != nil {
		t.Fatalf("unread = %d, %v, want 1, nil", got, err)
	}
}

// A mailbox that cannot be listed at all is reported as unreadable in the
// preamble, not as zero unread.
func TestCoopSessionStartReportsAnUnreadableInbox(t *testing.T) {
	clearSendMailboxTestEnv(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	newDir := fsq.AgentInboxNew(root, "claude")
	if err := os.RemoveAll(newDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
	if stderr != "" {
		t.Fatalf("stderr = %q, want none", stderr)
	}
	var got struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("output %q: %v", stdout, err)
	}
	ctx := got.HookSpecificOutput.AdditionalContext
	for _, want := range []string{
		"Inbox: could not read the inbox (",
		"Requests still owed an answer: amq thread open --owed-by claude.",
	} {
		if !strings.Contains(ctx, want) {
			t.Fatalf("preamble = %q, want %q", ctx, want)
		}
	}
}

func TestCoopHookSessionStartListsClaimedBead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture uses POSIX sh")
	}
	clearSendMailboxTestEnv(t)
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeBD := filepath.Join(binDir, "bd")
	for _, tc := range []struct {
		name string
		body string
	}{
		{"plain array", `[{"id":"demo-ab12","status":"in_progress","assignee":"claude"}]`},
		// Regression (qg6r review): BD_JSON_ENVELOPE=1 wraps list output under "data".
		{"json envelope", `{"data":[{"id":"demo-ab12","status":"in_progress","assignee":"claude"}],"schema_version":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s\\n' '" + tc.body + "'\n"
			if err := os.WriteFile(fakeBD, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv(envMe, "claude")
			t.Setenv(envRoot, root)
			t.Setenv(envBaseRoot, base)
			t.Setenv(envSession, "collab")

			stdout, stderr := captureOutput(t, func() error { return writeCoopSessionStart(os.Stdout, strings.NewReader("{}"), time.Now()) })
			if stderr != "" {
				t.Fatalf("stderr = %q, want none", stderr)
			}
			var got struct {
				HookSpecificOutput struct {
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("output %q: %v", stdout, err)
			}
			want := "Active claimed bead: demo-ab12 (bd show demo-ab12; renew lease with bd --actor claude heartbeat demo-ab12)."
			if !strings.Contains(got.HookSpecificOutput.AdditionalContext, want) {
				t.Fatalf("preamble = %q, want %q", got.HookSpecificOutput.AdditionalContext, want)
			}
		})
	}
}
