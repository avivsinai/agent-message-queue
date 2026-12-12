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
	piTmuxWaitDelay     = 100 * time.Millisecond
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
	var probeErr error
	for {
		ready, err := probe()
		if err != nil {
			probeErr = err
		}
		if ready {
			cfg.piInputSettled = true
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			cfg.piInputSettled = true
			reason := ""
			if probeErr != nil {
				reason = fmt.Sprintf(": %v", probeErr)
			}
			_ = writeWakeDiagnostic(cfg, "amq wake: pi input was not ready within %s%s; using terminal doorbell\n", timeout, reason)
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
		proc := piBridgeProcessID{PID: live.PID, ProcessStart: live.ProcessStart}
		if status, _ := inspectPiBridgeProcessAlive(proc); status == piBridgeProcessAlive {
			var proofErr error
			if cfg.wakeOwner != nil {
				if cfg.piBridgeOwnerProof != nil {
					proofErr = cfg.piBridgeOwnerProof(live.PID)
				} else {
					proofErr = piBridgeOwnerProofCheck(proc, cfg.wakeOwner)
				}
			}
			if proofErr == nil {
				return true, nil
			}
		}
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
	if len(pane) < 2 || pane[0] != '%' || strings.Trim(pane[1:], "0123456789") != "" {
		return false, fmt.Errorf("tmux pane id is invalid")
	}
	if expectedTTY == "" {
		return false, fmt.Errorf("wake terminal is not named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), piTmuxProbeTimeout)
	defer cancel()
	tty, err := runPiTmuxCommand(ctx, "display-message", "-p", "-t", pane, "#{pane_tty}")
	if err != nil {
		return false, fmt.Errorf("read tmux pane terminal: %w", err)
	}
	if strings.TrimSpace(string(tty)) != expectedTTY {
		return false, fmt.Errorf("tmux pane terminal does not match the wake")
	}
	text, err := runPiTmuxCommand(ctx, "capture-pane", "-p", "-t", pane)
	if err != nil {
		return false, fmt.Errorf("read tmux pane text: %w", err)
	}
	return piInputPromptVisible(string(text)), nil
}

func runPiTmuxCommand(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "tmux", args...)
	cmd.WaitDelay = piTmuxWaitDelay
	return cmd.Output()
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
