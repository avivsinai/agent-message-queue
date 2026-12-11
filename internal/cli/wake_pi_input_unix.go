//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

const (
	piFirstInputTimeout = 5 * time.Second
	piFirstInputPoll    = 50 * time.Millisecond
	piTmuxProbeTimeout  = 500 * time.Millisecond
)

// waitForPiFirstInput gives a newly exec'd Pi time to draw its editor before
// the wake's first paste. Later input keeps the ordinary delivery path. A
// missing or inconclusive probe preserves the legacy behavior after a bound.
func (cfg *wakeConfig) waitForPiFirstInput() bool {
	if cfg.piInputSettled || cfg.harness != harness.Pi || cfg.injectMode != wakeInjectModePaste ||
		cfg.wakeOwner == nil || cfg.terminalTTY == "" {
		return true
	}
	timeout := cfg.piInputWait
	if timeout <= 0 {
		timeout = piFirstInputTimeout
	}
	probe := cfg.piInputProbe
	if probe == nil {
		probe = cfg.piInputPromptReady
	}
	deadline := time.Now().Add(timeout)
	for {
		ready, _ := probe()
		if ready {
			cfg.piInputSettled = true
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			cfg.piInputSettled = true
			_ = writeWakeDiagnostic(cfg, "amq wake: pi input was not ready within %s; using terminal doorbell\n", timeout)
			return true
		}
		wait := min(remaining, piFirstInputPoll)
		timer := time.NewTimer(wait)
		if cfg.controlStop == nil {
			<-timer.C
			continue
		}
		select {
		case <-cfg.controlStop:
			if !timer.Stop() {
				<-timer.C
			}
			return false
		case <-timer.C:
		}
	}
}

func (cfg *wakeConfig) piInputPromptReady() (bool, error) {
	live := cfg.piBridgeInspectLiveness(time.Now())
	if live.State == piBridgeLivenessLive && live.Doorbell {
		status, detail := inspectPiBridgeProcessAlive(piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart})
		if status == piBridgeProcessAlive {
			return true, nil
		}
		return false, fmt.Errorf("pi ready bridge process is not confirmed: %s", detail)
	}
	return readPiTmuxInputPrompt(cfg.terminalTTY)
}

func readPiTmuxInputPrompt(expectedTTY string) (bool, error) {
	if strings.TrimSpace(os.Getenv("TMUX")) == "" {
		return false, fmt.Errorf("tmux is not active")
	}
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if pane == "" {
		return false, fmt.Errorf("tmux pane is not named")
	}
	if pane[0] != '%' || strings.Trim(pane[1:], "0123456789") != "" {
		return false, fmt.Errorf("tmux pane id is invalid")
	}
	if expectedTTY == "" {
		return false, fmt.Errorf("wake terminal is not named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), piTmuxProbeTimeout)
	defer cancel()
	tty, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", pane, "#{pane_tty}").Output()
	if err != nil {
		return false, fmt.Errorf("read tmux pane terminal: %w", err)
	}
	if strings.TrimSpace(string(tty)) != expectedTTY {
		return false, fmt.Errorf("tmux pane terminal does not match the wake")
	}
	text, err := exec.CommandContext(ctx, "tmux", "capture-pane", "-p", "-t", pane).Output()
	if err != nil {
		return false, fmt.Errorf("read tmux pane text: %w", err)
	}
	return piInputPromptVisible(string(text)), nil
}

func piInputPromptVisible(text string) bool {
	lines := strings.Split(text, "\n")
	for i := 0; i+3 < len(lines); i++ {
		if !piInputEditorRule(lines[i]) || !piInputEditorRule(lines[i+2]) {
			continue
		}
		for j := i + 3; j < min(i+6, len(lines)); j++ {
			if strings.Contains(lines[j], "%/") {
				return true
			}
		}
	}
	return false
}

func piInputEditorRule(line string) bool {
	line = strings.TrimSpace(line)
	if strings.Count(line, "─") < 8 {
		return false
	}
	for _, r := range line {
		if r != '─' {
			return false
		}
	}
	return true
}
