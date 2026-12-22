//go:build darwin || linux

package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/procgroup"
)

// ProbeVersion runs binaryPath --version and returns its trimmed output,
// bounded to 4 KiB. An error means the probe failed or outlived ctx.
func ProbeVersion(ctx context.Context, binaryPath string) (string, error) {
	cmd := exec.CommandContext(ctx, binaryPath, "--version")
	output := BoundedOutput{Limit: 4 << 10}
	cmd.Stdout, cmd.Stderr = &output, io.Discard
	if err := RunProbe(ctx, cmd); err != nil {
		return "", fmt.Errorf("probe %s --version: %w", binaryPath, err)
	}
	return strings.TrimSpace(output.String()), nil
}

// RunProbe kills and reaps the probe at the caller's deadline.
// The process group also covers children that inherit its output pipe.
func RunProbe(ctx context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stopGroup := func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.Cancel = stopGroup
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	waitErr := cmd.Wait()
	cleanupErr := procgroup.CleanupAfterWait(ctx, cmd.Process.Pid)
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), cleanupErr)
	}
	if waitErr != nil {
		return errors.Join(waitErr, cleanupErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("process-group cleanup: %w", cleanupErr)
	}
	return nil
}

// BoundedOutput is a command output buffer that refuses to grow past
// Limit bytes; a write past it keeps what fits and fails.
type BoundedOutput struct {
	bytes.Buffer
	Limit int
}

func (output *BoundedOutput) Write(data []byte) (int, error) {
	if output.Len()+len(data) > output.Limit {
		remaining := output.Limit - output.Len()
		if remaining > 0 {
			_, _ = output.Buffer.Write(data[:remaining])
		}
		return remaining, errors.New("command output exceeds the safety limit")
	}
	return output.Buffer.Write(data)
}
