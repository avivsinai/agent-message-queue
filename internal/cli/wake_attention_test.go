package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWakeHumanNoticeAndTerminalSurfaces(t *testing.T) {
	title, body := wakeHumanNotice("a@demo:s1", []wakeMsgInfo{{from: "b", subject: "hello"}}, false, 60, "")
	if title != "AMQ: a@demo:s1" || body != "Mail from b: hello" {
		t.Fatalf("human new-mail notice = %q, %q", title, body)
	}
	if got := wakeSeatAddress("a", "demo", ""); got != "a@demo" {
		t.Fatalf("base-root address = %q", got)
	}
	base := filepath.Join(t.TempDir(), "demo", ".agent-mail")
	if err := os.MkdirAll(base, 0o700); err != nil || os.WriteFile(filepath.Join(base, ".amqrc"), []byte(`{"root":".agent-mail","project":"demo"}`), 0o600) != nil {
		t.Fatalf("create project fixture: %v", err)
	}
	if project := wakeRootProject(filepath.Join(base, "s1")); project != "demo" {
		t.Fatalf("session-root project = %q", project)
	}
	_, multi := wakeHumanNotice("a@demo:s1", []wakeMsgInfo{{from: "codex"}, {from: "claude"}, {from: "claude"}}, true, 60, "")
	if multi != "3 urgent messages: 2 from claude, 1 from codex" {
		t.Fatalf("multi-sender notice = %q", multi)
	}
	_, body = wakeHumanNotice("a@demo:s1", []wakeMsgInfo{{from: "b"}}, false, 60, "")
	if body != "Mail from b: (no subject)" {
		t.Fatalf("missing-subject body = %q", body)
	}
	for _, program := range []string{"ghostty", "vte"} {
		t.Run(program, func(t *testing.T) {
			var got strings.Builder
			cfg := &wakeConfig{
				me: "a", humanAddress: wakeSeatAddress("a", "demo", "s1"),
				settings:       wakeSettings{previewLen: 60},
				attentionIsTTY: func() bool { return true },
				attentionEnv: func(k string) string {
					if program == "vte" && k == "VTE_VERSION" {
						return "6000"
					}
					if program == "ghostty" && k == "TERM_PROGRAM" {
						return "ghostty"
					}
					return ""
				},
				attentionWrite: func(data []byte) (int, error) { return got.Write(data) },
			}
			notice := peerWakeNotification("agent text", wakeMsgInfo{from: "b", subject: "hello"})
			if err := emitWakeAttention(cfg, notice.output); err != nil {
				t.Fatal(err)
			}
			want := "\x1b]0;AMQ attention: a@demo:s1\a\a\x1b]9;AMQ: a@demo:s1 - Mail from b: hello\a"
			if program == "vte" {
				want = "\x1b]0;AMQ attention: a@demo:s1\a\a\x1b]777;notify;AMQ: a@demo:s1;Mail from b: hello\a"
			}
			if got.String() != want {
				t.Errorf("terminal human notice = %q, want %q", got.String(), want)
			}
		})
	}
}

func TestWakeHumanHeldNoticeUsesHeldReasonEverywhere(t *testing.T) {
	// Owner request: held banners named neither project nor reason.
	// This assert owns that shared human-output contract without a child.
	reason := "Mail waits behind a Bash permission dialog (open 12 min)."
	title, body := wakeHumanNotice("a@demo:s1", []wakeMsgInfo{{from: "b", subject: "agent text"}}, true, 60, reason)
	if title != "AMQ: a@demo:s1" || body != "1 message wait. "+reason {
		t.Fatalf("held notice = %q, %q", title, body)
	}
	var got strings.Builder
	cfg := &wakeConfig{
		me: "a", humanAddress: "a@demo:s1", settings: wakeSettings{previewLen: 60, heldNotice: true},
		attentionIsTTY: func() bool { return true },
		attentionEnv: func(k string) string {
			if k == "TERM_PROGRAM" {
				return "ghostty"
			}
			return ""
		},
		attentionWrite: func(data []byte) (int, error) { return got.Write(data) },
	}
	cfg.desktopNotify = func(desktopTitle, desktopBody string) error {
		if desktopTitle != title || desktopBody != body {
			t.Errorf("desktop = %q %q", desktopTitle, desktopBody)
		}
		return nil
	}
	notification := peerWakeNotification("agent input is unchanged")
	if err := presentWakeDialogHold(cfg, notification.output, 1, wakeDialogHoldCause{marker: true, noticeReason: func() string { return reason }}, false); err != nil {
		t.Fatal(err)
	}
	want := "\x1b]0;AMQ attention: a@demo:s1\a\a\x1b]9;AMQ: a@demo:s1 - 1 message wait. " + reason + "\a"
	if got.String() != want {
		t.Fatalf("held terminal = %q, want %q", got.String(), want)
	}
}

func TestWakeAttentionAlternateScreenAgentKeepsSupportedOSCNotification(t *testing.T) {
	var recorded wakeAttentionEmission
	var written strings.Builder
	cfg := &wakeConfig{
		me:                    "codex",
		attentionEnv:          func(key string) string { return map[string]string{"TERM_PROGRAM": "ghostty"}[key] },
		attentionIsTTY:        func() bool { return true },
		attentionIsForeground: func() bool { return false },
		attentionWrite: func(data []byte) (int, error) {
			return written.Write(data)
		},
		recordAttention: func(emission wakeAttentionEmission) error {
			recorded = emission
			return nil
		},
	}
	payload := wakePayload{
		text:       "AMQ [session1]: safe;notice",
		provenance: wakePayloadPeerHeaders,
	}

	if err := emitWakeAttention(cfg, payload); err != nil {
		t.Fatalf("emit supported OSC attention: %v", err)
	}

	got := written.String()
	if !strings.Contains(got, "\x1b]9;AMQ [session1]: safe,notice\a") {
		t.Fatalf("supported OSC notification missing: %q", got)
	}
	if strings.HasSuffix(got, payload.text+"\n") {
		t.Fatalf("alternate-screen attention appended plain text: %q", got)
	}
	if !reflect.DeepEqual(recorded.Effects, []string{
		wakeAttentionEffectBell,
		wakeAttentionEffectTitle,
		wakeAttentionEffectOSC9,
	}) {
		t.Fatalf("effects = %#v", recorded.Effects)
	}
}

// A wake prints doorbell text into a terminal only as its foreground process
// group and never under coop exec; otherwise only non-printing signals go out.
func TestWakeAttentionTerminalTextNeedsForegroundOwnership(t *testing.T) {
	tests := []struct {
		name       string
		cfg        wakeConfig
		foreground bool
		want       string
	}{
		{
			// field: agy TUI showed staircased doorbell text (2026-10-26).
			// The coop child may share the harness's foreground group.
			name:       "coop-agy",
			cfg:        wakeConfig{me: "agy", harness: "agy", injectMode: wakeInjectModePaste, wakeOwner: &wakeOwner{PID: 1}},
			foreground: true,
			want:       "\x1b]0;AMQ attention\a\a",
		},
		{
			// field: agy TUI showed staircased doorbell text (2026-10-26);
			// review: the COOP.md notify-only recipe runs as a background job
			// behind the Claude composer.
			name:       "background-notify-only-claude",
			cfg:        wakeConfig{me: "claude", injectMode: wakeInjectModeNone, requestedInjectMode: wakeInjectModeNone},
			foreground: false,
			want:       "\x1b]0;AMQ attention\a\a",
		},
		{
			name:       "foreground-notify-only",
			cfg:        wakeConfig{me: "claude", injectMode: wakeInjectModeNone, requestedInjectMode: wakeInjectModeNone},
			foreground: true,
			want:       "\x1b]0;AMQ attention\a\aAMQ [collab]: message from claude - W2\r\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var written strings.Builder
			cfg := tt.cfg
			cfg.attentionEnv = func(string) string { return "" }
			cfg.attentionIsTTY = func() bool { return true }
			cfg.attentionIsForeground = func() bool { return tt.foreground }
			cfg.attentionWrite = func(data []byte) (int, error) { return written.Write(data) }
			payload := wakePayload{
				text:       "AMQ [collab]: message from claude - W2",
				provenance: wakePayloadPeerHeaders,
			}
			if err := emitWakeAttention(&cfg, payload); err != nil {
				t.Fatalf("emit attention: %v", err)
			}
			if got := written.String(); got != tt.want {
				t.Fatalf("terminal attention = %q, want %q", got, tt.want)
			}
		})
	}
}

// review: a foreground --inject-via wake in its own pane lost its failure
// diagnostics, which have no other destination there.
func TestWakeDiagnosticForegroundInjectViaWakePrints(t *testing.T) {
	cfg := &wakeConfig{
		me:                     "pi",
		injectVia:              "/bin/true",
		injectMode:             wakeInjectModeAuto,
		requestedInjectMode:    wakeInjectModeAuto,
		diagnosticIsTTY:        func() bool { return true },
		diagnosticIsForeground: func() bool { return true },
	}
	stderr := captureWakeStderr(t, func() {
		if err := writeWakeDiagnostic(cfg, "amq wake: --inject-via failed: boom\n"); err != nil {
			t.Fatal(err)
		}
	})
	// Diagnostics start with the UTC time (writeWakeDiagnostic).
	if _, line, ok := strings.Cut(stderr, "Z "); !ok || line != "amq wake: --inject-via failed: boom\n" {
		t.Fatalf("foreground diagnostic = %q", stderr)
	}
}

func TestWakeAttentionRedirectedOutputOmitsControls(t *testing.T) {
	var recorded wakeAttentionEmission
	cfg := &wakeConfig{
		me:             "codex",
		attentionIsTTY: func() bool { return false },
		recordAttention: func(emission wakeAttentionEmission) error {
			recorded = emission
			return nil
		},
	}
	payload := wakePayload{
		text:       "peer\x1b]2;spoof\a",
		provenance: wakePayloadPeerHeaders,
	}

	stderr := captureWakeStderr(t, func() {
		if err := emitWakeAttention(cfg, payload); err != nil {
			t.Fatalf("emit redirected attention: %v", err)
		}
	})
	if stderr != "peer ]2;spoof \n" {
		t.Fatalf("redirected output = %q", stderr)
	}
	if !reflect.DeepEqual(recorded.Effects, []string{wakeAttentionEffectOutput}) {
		t.Fatalf("redirected effects = %#v", recorded.Effects)
	}
}

// A wake log holds one line per repeated notice plus a count, not the notice
// again on every re-ring (.wake.log repeated identical lines, bead
// agent-message-queue-9df).
func TestWakeLogFoldsRepeatedNotices(t *testing.T) {
	var log strings.Builder
	cfg := &wakeConfig{
		me:             "codex",
		logNotices:     &wakeLogNoticeFold{},
		attentionIsTTY: func() bool { return false },
		attentionWrite: func(b []byte) (int, error) { return log.Write(b) },
	}
	for _, text := range []string{"AMQ: message from claude - a", "AMQ: message from claude - a", "AMQ: message from claude - a", "AMQ: message from claude - b"} {
		if err := emitWakeAttention(cfg, wakePayload{text: text, provenance: wakePayloadPeerHeaders}); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
	if len(lines) != 3 || lines[0] != "AMQ: message from claude - a" ||
		!strings.HasSuffix(lines[1], "Z amq wake: the notice above repeated 2 more times") ||
		lines[2] != "AMQ: message from claude - b" {
		t.Fatalf("wake log = %q", lines)
	}
}

// Review of the disk bounds: a folded repeat, which writes nothing, recorded
// an output effect.
func TestWakeLogFoldedRepeatRecordsNoOutput(t *testing.T) {
	var log strings.Builder
	var effects [][]string
	cfg := &wakeConfig{
		me:             "codex",
		logNotices:     &wakeLogNoticeFold{},
		attentionIsTTY: func() bool { return false },
		attentionWrite: func(b []byte) (int, error) { return log.Write(b) },
		recordAttention: func(e wakeAttentionEmission) error {
			effects = append(effects, e.Effects)
			return nil
		},
	}
	for range 3 {
		if err := emitWakeAttention(cfg, wakePayload{text: "AMQ: a", provenance: wakePayloadPeerHeaders}); err != nil {
			t.Fatal(err)
		}
	}
	if len(effects) != 3 || len(effects[0]) != 1 || len(effects[1]) != 0 || len(effects[2]) != 0 {
		t.Fatalf("effects = %#v, want output only for the first notice", effects)
	}
}
