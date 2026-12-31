package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

var lookAmqBridge = findAmqBridge

var errBridgePutIndeterminate = errors.New("bridge put outcome is indeterminate")

var execBridgePut = func(binary, root, destination, sender string, message []byte) error {
	command := exec.Command(binary, "put", "--root", root, "--dest-alias", destination)
	command.Env = append(os.Environ(), envMe+"="+sender)
	command.Stdin = bytes.NewReader(message)
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == ExitUsage {
			return WithExitCode(ExitUsage, fmt.Errorf("amq-bridge put: %w", err))
		}
		return fmt.Errorf("amq-bridge put: %w", err)
	}
	return nil
}

func parseBridgeRecipient(raw string) (string, bool, error) {
	if !strings.Contains(raw, "/") {
		return "", false, nil
	}
	if strings.Count(raw, "/") != 1 {
		return "", true, fmt.Errorf("host recipient must be host/agent")
	}
	if _, err := xferv3.ParseDest(raw); err != nil {
		return "", true, fmt.Errorf("invalid host recipient %q: %w", raw, err)
	}
	return raw, true, nil
}

func validateBridgeSendOptions(destination string, recipients int, project, session, waitFor string) error {
	if recipients != 1 {
		return UsageError("a host recipient cannot be mixed with other recipients")
	}
	for _, rejected := range []struct {
		name string
		set  bool
	}{
		{"--project", project != ""},
		{"--session", session != ""},
		{"--wait-for", waitFor != ""},
	} {
		if rejected.set {
			return UsageError("%s is not supported for host recipient %s; delivery receipts and cross-root routing are local to one host", rejected.name, destination)
		}
	}
	return nil
}

func bridgeProcessStartError(err error) bool {
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return true
	}
	var pathErr *os.PathError
	return errors.As(err, &pathErr) && (pathErr.Op == "fork/exec" || pathErr.Op == "exec")
}

func queueBridgeMessage(sourceRoot, destination, sender string, message []byte) error {
	binary, err := lookAmqBridge()
	if err != nil {
		return err
	}
	if err := execBridgePut(binary, sourceRoot, destination, sender, message); err != nil {
		if GetExitCode(err) == ExitUsage || bridgeProcessStartError(err) {
			return err
		}
		return fmt.Errorf("%w: %w", errBridgePutIndeterminate, err)
	}
	return nil
}

func findAmqBridge() (string, error) {
	if path, err := exec.LookPath("amq-bridge"); err == nil {
		return path, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("amq-bridge is not on PATH")
	}
	sibling := filepath.Join(filepath.Dir(exe), "amq-bridge")
	info, err := os.Stat(sibling)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("amq-bridge is not on PATH")
	}
	return sibling, nil
}
