//go:build darwin || linux

package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
func grokRelayWake(t *testing.T) (*wakeHoldHarness, *osc7501Parser) {
	t.Helper()
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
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
	return h, &osc7501Parser{onState: sink.onState}
}

// Grok reports an open permission, question or sign-in prompt only as an
// OSC 7501 blocked status. The doorbell waits while one is open and rings
// once Grok reports working, done, idle, error or clear. A child's record
// (with an id), a clear of it included, does not close the prompt, and the
// fields may come in any order. Grok's output passes through unchanged.
func TestGrokStatusHoldsTheDoorbellUntilThePromptCloses(t *testing.T) {
	h, parser := grokRelayWake(t)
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
		if shown := string(parser.feed([]byte(step.out))); shown != step.out {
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

// A Grok seat whose terminal never answers the status query gets no status
// and keeps the plain doorbell: the query and Grok's other output pass
// through, no marker is written, and mail rings at once.
func TestGrokWithoutTheStatusKeepsThePlainDoorbell(t *testing.T) {
	h, parser := grokRelayWake(t)
	out := "\x1b]7501;?\x1b\\\x1b]0;grok\x07Grok ready\r\n> "
	if shown := string(parser.feed([]byte(out))); shown != out {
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
