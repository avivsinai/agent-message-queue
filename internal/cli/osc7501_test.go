//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Bead agent-message-queue-vd4.4 (agy doorbell probe): the doorbell's Enter
// answered agy's "Run this command?" prompt. With AGY_CLI_OSC7501=on, which
// the person sets, agy reports the prompt as OSC 7501
// blocked:kind=permission; the relay holds the doorbell while it is open and
// passes agy's output through unchanged.
// field: agy doorbell parked while busy (2026-10-26): working removed the
// marker, so the wake spent its attempts on a busy agy and never rang at
// the end of the turn. working holds the doorbell until done or idle.
func TestAgyStatusHoldsTheDoorbellWhileAPromptOrTurnIsOpen(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "agy"); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "agy", agyStatus, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	parser := &osc7501Parser{onState: sink.onState}
	marker := filepath.Join(fsq.AgentBase(root, "agy"), wakeDialogFileName)

	// The steps run in order; kind is the marker kind after the step, ""
	// for no marker.
	steps := []struct {
		name   string
		chunks []string
		kind   string
	}{
		{"permission opens", []string{
			"Run this command?\x1b]0;agy\x07\x1b]7501;state=blocked:kind=perm",
			"ission:app=antigravity:msg=QQ==\x07 1. Yes",
		}, "permission"},
		{"working keeps", []string{"\x1b]7501;state=working:app=antigravity\x1b\\done"}, "working"},
		{"done clears", []string{"\x1b]7501;state=done:app=antigravity\x07"}, ""},
		{"working opens", []string{"\x1b]7501;state=working:app=antigravity\x07"}, "working"},
		{"idle clears", []string{"\x1b]7501;state=idle:app=antigravity\x07"}, ""},
	}
	var shown, sent string
	for _, step := range steps {
		for _, chunk := range step.chunks {
			sent += chunk
			shown += string(parser.feed([]byte(chunk)))
		}
		raw, err := os.ReadFile(marker)
		switch {
		case step.kind == "" && !os.IsNotExist(err):
			t.Fatalf("%s: marker %q (%v), want none", step.name, raw, err)
		case step.kind != "" && err != nil:
			t.Fatalf("%s: no marker: %v", step.name, err)
		case step.kind != "":
			var got wakeDialogMarker
			if err := json.Unmarshal(raw, &got); err != nil || got.Kind != step.kind {
				t.Fatalf("%s: marker %q, want kind %q", step.name, raw, step.kind)
			}
		}
	}
	if shown != sent {
		t.Fatalf("shown %q, want agy's output %q", shown, sent)
	}
}

// #1190 review: the relay deleted .wake.dialog unconditionally when it
// started, on idle and on exit, so it could remove a live owner's
// permission hold or a marker that replaced its own. It removes only the
// exact marker it wrote.
func TestAgyRelayKeepsMarkersItDidNotWrite(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "agy"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(fsq.AgentBase(root, "agy"), wakeDialogFileName)
	foreign := []byte(`{"schema":1,"event":"PermissionRequest","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	sink, err := newOSC7501Sink(root, "agy", agyStatus, nil)
	if err != nil {
		t.Fatal(err)
	}
	sink.onState("idle", "")
	if got, _ := os.ReadFile(marker); string(got) != string(foreign) {
		t.Fatalf("marker after relay start and idle = %q, want the foreign one", got)
	}
	sink.onState("blocked", "permission")
	if err := os.WriteFile(marker, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(marker); string(got) != string(foreign) {
		t.Fatalf("marker after relay exit = %q, want the one that replaced the relay's", got)
	}
}

// coop exec relays the terminal of agy (only with its status on) and of
// Grok. Claude Code and Codex keep their dialog hooks, even though Codex
// writes the status unasked.
func TestOSC7501RelayIsForAgyAndGrokOnly(t *testing.T) {
	on := []string{"AGY_CLI_OSC7501=on"}
	for _, tc := range []struct {
		name, binary string
		env          []string
		terminal     bool
		want         string
	}{
		{"grok", "/opt/bin/grok", nil, true, harness.Grok},
		{"grok without a terminal", "/opt/bin/grok", nil, false, ""},
		{"agy with its status on", "/opt/bin/agy", on, true, harness.Agy},
		{"agy without it", "/opt/bin/agy", nil, true, ""},
		{"codex", "/opt/bin/codex", on, true, ""},
		{"claude", "/opt/bin/claude", on, true, ""},
		{"cursor", "/opt/bin/agent", on, true, ""},
		{"pi", "/opt/bin/pi", on, true, ""},
	} {
		got := ""
		if relay := osc7501RelayPlan(tc.binary, tc.env, tc.terminal); relay != nil {
			got = relay.name
		}
		if got != tc.want {
			t.Errorf("%s: relay = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// grokRelayWake is a wake whose doorbell the relay of a Grok seat guards.
// feed passes Grok's output through the relay's output side and returns what
// the relay shows.
func grokRelayWake(t *testing.T) (h *wakeHoldHarness, feed func(string) string) {
	t.Helper()
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	// The relay dates its marker with the real clock.
	h.now = time.Now()
	agentDir, err := openWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	h.cfg.dialogSource = wakeDialogSourceInDir(agentDir, harness.Grok)
	relay := osc7501RelayPlan("/opt/bin/grok", nil, true)
	if relay == nil {
		t.Fatal("no relay for grok")
	}
	sink, err := newOSC7501Sink(h.root, "codex", *relay, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	var shown bytes.Buffer
	out := osc7501RelayOutput(sink, new(sync.Mutex), &shown)(io.Discard)
	return h, func(data string) string {
		shown.Reset()
		if _, err := out.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		return shown.String()
	}
}

// Grok reports an open permission, question or sign-in prompt only as an
// OSC 7501 blocked status. The doorbell waits while one is open and rings
// once Grok reports working, done, idle, error or clear. A child's record
// (with an id), a clear of it included, does not close the prompt, and the
// fields may come in any order. Grok's output passes through unchanged.
func TestGrokStatusHoldsTheDoorbellUntilThePromptCloses(t *testing.T) {
	h, feed := grokRelayWake(t)
	b64 := base64.StdEncoding.EncodeToString
	steps := []struct {
		name, out string
		held      bool
	}{
		{"permission opens", "Run make test?\x1b]7501;state=blocked:kind=permission:app=grok-build:msg=" + b64([]byte("approve Bash: make test")) + "\x07 1. Yes", true},
		{"answered", "\x1b]7501;state=working:app=grok-build:msg=" + b64([]byte("Responding")) + "\x1b\\", false},
		{"question opens", "\x1b]7501;app=grok-build:kind=question:state=blocked\x07", true},
		{"a child finishes", "\x1b]7501;state=done:id=task-1:app=grok-build\x07", true},
		{"done", "\x1b]7501;state=done:app=grok-build\x07", false},
		{"sign-in opens", "\x1b]7501;state=blocked:kind=auth:app=grok-build\x07", true},
		{"a child is cleared", "\x1b]7501;state=clear:id=task-1\x07", true},
		{"clear", "\x1b]7501;state=clear\x07", false},
		{"permission opens again", "\x1b]7501;state=blocked:kind=permission:app=grok-build\x07", true},
		{"error", "\x1b]7501;state=error:app=grok-build\x07", false},
		{"sign-in opens again", "\x1b]7501;state=blocked:kind=auth:app=grok-build\x07", true},
		{"idle", "\x1b]7501;state=idle:app=grok-build\x07", false},
	}
	waiting := false
	for i, step := range steps {
		if shown := feed(step.out); shown != step.out {
			t.Fatalf("%s: shown %q, want Grok's output %q", step.name, shown, step.out)
		}
		if !waiting {
			h.send(fmt.Sprintf("m%d", i), format.PriorityNormal)
		}
		h.advance(wakeDialogRecheck)
		h.scan(h.cfg)
		if got, want := h.rings(), map[bool]int{true: 0, false: 1}[step.held]; got != want {
			t.Fatalf("%s: doorbells = %d, want %d", step.name, got, want)
		}
		if waiting = step.held; !waiting {
			h.drain()
		}
	}
}

// A Grok that sends no status, even after the relay answers its status
// query, keeps the plain doorbell: its other output passes through, no
// marker is written, and mail rings at once.
func TestGrokWithoutTheStatusKeepsThePlainDoorbell(t *testing.T) {
	h, feed := grokRelayWake(t)
	out := "\x1b]0;grok\x07Grok ready\r\n> "
	if shown := feed("\x1b]7501;?\x1b\\" + out); shown != out {
		t.Fatalf("shown %q, want %q", shown, out)
	}
	marker := filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
	if raw, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Fatalf("marker %q (%v), want none", raw, err)
	}
	h.send("a", format.PriorityNormal)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("doorbells = %d, want 1", got)
	}
}

// relayOutputFor is the relay's output side for the harness coop exec plans
// for binary, with what it shows, what it writes to the harness's input, and
// its log.
func relayOutputFor(t *testing.T, binary string, env []string) (w func([]byte), shown, input, log *bytes.Buffer) {
	t.Helper()
	relay := osc7501RelayPlan(binary, env, true)
	if relay == nil {
		t.Fatalf("no relay for %s", binary)
	}
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, relay.name); err != nil {
		t.Fatal(err)
	}
	shown, input, log = new(bytes.Buffer), new(bytes.Buffer), new(bytes.Buffer)
	sink, err := newOSC7501Sink(root, relay.name, *relay, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	out := osc7501RelayOutput(sink, new(sync.Mutex), shown)(input)
	return func(data []byte) {
		if n, err := out.Write(data); err != nil || n != len(data) {
			t.Fatalf("write = %d, %v", n, err)
		}
	}, shown, input, log
}

// Grok sends its status only after its terminal answers the status query
// (OSC 7501 ; ?), and tmux and most terminals do not answer it. The relay
// answers as Grok's terminal, once per query and with the query's own
// terminator, and does not pass the query on, so an outer terminal cannot
// answer a second time.
func TestGrokRelayAnswersTheStatusQuery(t *testing.T) {
	const reply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth"
	for _, tc := range []struct {
		name   string
		chunks []string
		want   string
		// split: the first write ends inside the query.
		split bool
	}{
		{"ESC \\ query", []string{"a\x1b]7501;?\x1b\\b"}, reply + "\x1b\\", false},
		{"query split across two writes", []string{"a\x1b]7501;", "?\x1b\\b"}, reply + "\x1b\\", true},
		{"BEL query", []string{"a\x1b]7501;?\x07b"}, reply + "\x07", false},
		{"two queries", []string{"a\x1b]7501;?\x07", "\x1b]7501;?\x07b"}, reply + "\x07" + reply + "\x07", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write, shown, input, log := relayOutputFor(t, "/opt/bin/grok", nil)
			for i, chunk := range tc.chunks {
				write([]byte(chunk))
				if i == 0 && tc.split && (input.Len() != 0 || shown.String() != "a") {
					t.Fatalf("after half a query: reply %q, shown %q", input, shown)
				}
			}
			if shown.String() != "ab" || input.String() != tc.want {
				t.Fatalf("shown %q, reply %q; want shown \"ab\", reply %q", shown, input, tc.want)
			}
			if got := strings.Count(log.String(), "answered grok's status query"); got != 1 {
				t.Fatalf("log %q, want one answer line", log)
			}
		})
	}
}

// agy's status is turned on by AGY_CLI_OSC7501=on, so its relay does not
// answer the query: the query reaches the outer terminal byte for byte.
func TestAgyRelayPassesTheStatusQueryOn(t *testing.T) {
	write, shown, input, _ := relayOutputFor(t, "/opt/bin/agy", []string{"AGY_CLI_OSC7501=on"})
	out := "a\x1b]7501;?\x1b\\b\x1b]7501;?\x07"
	write([]byte(out))
	if shown.String() != out || input.Len() != 0 {
		t.Fatalf("shown %q, reply %q; want agy's output unchanged and no reply", shown, input)
	}
}
