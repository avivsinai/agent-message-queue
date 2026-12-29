package cli

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

const (
	wakeAttentionEffectOutput = "stderr_output_written"
	wakeAttentionEffectBell   = "bell_byte_written"
	wakeAttentionEffectTitle  = "title_sequence_written"
	wakeAttentionEffectOSC9   = "osc9_sequence_written"
	wakeAttentionEffectOSC777 = "osc777_sequence_written"

	wakeAttentionTitle = "AMQ attention"
)

// wakeLogNoticeFold folds repeated notices in a log destination: a notice
// identical to the last one written there is counted, not written again, and
// the count is written before the next different notice.
type wakeLogNoticeFold struct {
	mu      sync.Mutex
	last    string
	repeats int
}

// fold reports whether text repeats the last notice in the log, and otherwise
// returns the line that reports the folded repeats, if any. A new notice
// becomes the last one only through wrote, after the log holds it.
func (f *wakeLogNoticeFold) fold(text string) (repeat bool, folded string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if text == f.last {
		f.repeats++
		return true, ""
	}
	if f.repeats > 0 {
		folded = fmt.Sprintf("%s amq wake: the notice above repeated %d more times\n",
			time.Now().UTC().Format(time.RFC3339), f.repeats)
	}
	return false, folded
}

// wrote records text as the last notice the log holds, with its count
// written.
func (f *wakeLogNoticeFold) wrote(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last, f.repeats = text, 0
}

type wakeAttentionEmission struct {
	Effects          []string
	OutputProvenance wakePayloadProvenance
}

type wakeAttentionDeliveryError struct {
	written int
	total   int
	err     error
}

func (err *wakeAttentionDeliveryError) Error() string {
	return fmt.Sprintf(
		"output attention write failed after %d/%d bytes: %v",
		err.written,
		err.total,
		err.err,
	)
}

func (err *wakeAttentionDeliveryError) Unwrap() error {
	return err.err
}

// writeWakeDiagnostic keeps human-readable diagnostics in a log destination
// (the coop .wake.log). A terminal gets them only under wakeMayPrintToTerminal;
// otherwise a harness TUI owns that terminal and they are dropped. Each line
// starts with the UTC wall time, so the wake log dates every hold.
func writeWakeDiagnostic(cfg *wakeConfig, format string, args ...any) error {
	if wakeDiagnosticIsTerminal(cfg) &&
		!wakeMayPrintToTerminal(cfg, wakeDiagnosticIsForeground) {
		return nil
	}
	return writeWakeLogLine(format, args...)
}

// writeWakeLogLine writes to the wake's stderr, which is .wake.log for a
// detached wake, after the UTC wall time. It shows the line wherever
// writeStderr would.
func writeWakeLogLine(format string, args ...any) error {
	return writeStderr("%s %s", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

func wakeDiagnosticIsTerminal(cfg *wakeConfig) bool {
	if cfg != nil && cfg.diagnosticIsTTY != nil {
		return cfg.diagnosticIsTTY()
	}
	return term.IsTerminal(int(os.Stderr.Fd()))
}

// emitWakeAttention is the non-input destination for a wake notification.
// Effects record only a complete write by AMQ; they do not assert that a
// terminal rendered them or that a person observed them. In a log
// destination a repeated notice is folded into a count and writes nothing, so
// it records no output effect.
func emitWakeAttention(cfg *wakeConfig, payload wakePayload) error {
	if err := cfg.checkPeerDispatch(); err != nil {
		return err
	}
	isTerminal := wakeAttentionIsTerminal(cfg)
	writePlainOutput := !isTerminal || wakeMayPrintToTerminal(cfg, wakeAttentionIsForeground)
	var effects []string
	if writePlainOutput {
		effects = append(effects, wakeAttentionEffectOutput)
	}
	var output strings.Builder

	safeText := sanitizeForTTY(payload.text)
	humanTitle, humanBody := payload.humanTitle, payload.humanBody
	if isTerminal {
		effects = append(effects, wakeAttentionEffectBell, wakeAttentionEffectTitle)
		// OSC 0 and a standalone BEL form the portable terminal-attention floor.
		// The BEL terminating OSC 0 is not relied on to ring. Plain text goes to
		// a terminal only under wakeMayPrintToTerminal: otherwise a harness TUI
		// owns the screen and printed text lands in it.
		terminalTitle := wakeAttentionTitle
		if humanTitle != "" {
			terminalTitle += ": " + cfg.humanAddress
		}
		fmt.Fprintf(&output, "\x1b]0;%s\a\a", sanitizeForTTY(terminalTitle))

		notification, viaTmux := supportedWakeAttentionNotification(cfg)
		switch notification {
		case wakeAttentionEffectOSC9:
			oscBody := strings.ReplaceAll(safeText, ";", ",")
			if humanTitle != "" {
				oscBody = strings.ReplaceAll(sanitizeForTTY(humanTitle+" - "+humanBody), ";", ",")
			}
			osc := "\x1b]9;" + oscBody + "\a"
			if viaTmux {
				osc = tmuxPassthrough(osc)
			}
			output.WriteString(osc)
			effects = append(effects, wakeAttentionEffectOSC9)
		case wakeAttentionEffectOSC777:
			oscTitle, oscBody := "AMQ", strings.ReplaceAll(safeText, ";", ",")
			if humanTitle != "" {
				oscTitle = strings.ReplaceAll(sanitizeForTTY(humanTitle), ";", ",")
				oscBody = strings.ReplaceAll(sanitizeForTTY(humanBody), ";", ",")
			}
			fmt.Fprintf(&output, "\x1b]777;notify;%s;%s\a", oscTitle, oscBody)
			effects = append(effects, wakeAttentionEffectOSC777)
		}
	}
	repeat := false
	if writePlainOutput && !isTerminal && cfg != nil && cfg.logNotices != nil {
		var folded string
		repeat, folded = cfg.logNotices.fold(safeText)
		output.WriteString(folded)
		if repeat {
			effects = slices.DeleteFunc(effects, func(e string) bool { return e == wakeAttentionEffectOutput })
		}
	}
	if writePlainOutput && !repeat {
		output.WriteString(safeText)
		if isTerminal {
			// A terminal in raw mode does not map LF to CRLF.
			output.WriteByte('\r')
		}
		output.WriteByte('\n')
	}

	write := func(data []byte) (int, error) {
		return os.Stderr.Write(data)
	}
	if cfg != nil && cfg.attentionWrite != nil {
		write = cfg.attentionWrite
	}
	data := []byte(output.String())
	n, err := 0, error(nil)
	if len(data) > 0 {
		n, err = write(data)
	}
	if err != nil || n != len(data) {
		if err == nil {
			err = io.ErrShortWrite
		}
		_ = writeWakeDiagnostic(cfg, "amq wake: output attention write failed after %d/%d bytes: %v\n", n, len(data), err)
		return &wakeAttentionDeliveryError{
			written: n,
			total:   len(data),
			err:     err,
		}
	}

	if writePlainOutput && !isTerminal && cfg != nil && cfg.logNotices != nil && !repeat {
		cfg.logNotices.wrote(safeText)
	}
	if cfg != nil && cfg.recordAttention != nil {
		emission := wakeAttentionEmission{
			Effects:          append([]string(nil), effects...),
			OutputProvenance: payload.provenance,
		}
		if err := cfg.recordAttention(emission); err != nil {
			_ = writeWakeDiagnostic(cfg, "amq wake: record output attention write: %v\n", err)
		}
	}
	return nil
}

// wakeMayPrintToTerminal reports whether the wake may print text to a
// terminal destination: only as that terminal's foreground process group, so
// a wake running behind a harness (a background job, or a coop child that the
// harness replaced in the foreground) never prints into its screen. A wake
// under coop exec never prints, because it may share the harness's group.
func wakeMayPrintToTerminal(cfg *wakeConfig, isForeground func(*wakeConfig) bool) bool {
	return (cfg == nil || cfg.wakeOwner == nil) && isForeground(cfg)
}

func wakeAttentionIsForeground(cfg *wakeConfig) bool {
	if cfg != nil && cfg.attentionIsForeground != nil {
		return cfg.attentionIsForeground()
	}
	return wakeFileIsForeground(os.Stderr)
}

func wakeDiagnosticIsForeground(cfg *wakeConfig) bool {
	if cfg != nil && cfg.diagnosticIsForeground != nil {
		return cfg.diagnosticIsForeground()
	}
	return wakeFileIsForeground(os.Stderr)
}

func wakeAttentionIsTerminal(cfg *wakeConfig) bool {
	if cfg != nil && cfg.attentionIsTTY != nil {
		return cfg.attentionIsTTY()
	}
	return term.IsTerminal(int(os.Stderr.Fd()))
}

// supportedWakeAttentionNotification names the notification sequence the
// terminal shows, and whether it must pass through tmux to reach it.
func supportedWakeAttentionNotification(cfg *wakeConfig) (string, bool) {
	lookup := os.Getenv
	if cfg != nil && cfg.attentionEnv != nil {
		lookup = cfg.attentionEnv
	}
	// Keep this as a verified-upstream allowlist. Unknown terminals receive the
	// portable bell/title floor plus plain output when it is safe for the target.
	switch lookup("TERM_PROGRAM") {
	case "iTerm.app", "ghostty":
		return wakeAttentionEffectOSC9, false
	case "tmux":
		// tmux names itself here; ask it which terminals show this pane.
		terminals, err := tmuxPaneTerminals(lookup)
		if err != nil && cfg != nil && cfg.debug {
			_ = writeWakeDiagnostic(cfg, "amq wake [debug]: tmux outer terminal unknown: %v\n", err)
		}
		if err == nil && slices.ContainsFunc(terminals, tmuxOuterShowsOSC9) {
			return wakeAttentionEffectOSC9, true
		}
	}
	if isPositiveDecimal(lookup("VTE_VERSION")) {
		return wakeAttentionEffectOSC777, false
	}
	return "", false
}

func isPositiveDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return strings.TrimLeft(value, "0") != ""
}
