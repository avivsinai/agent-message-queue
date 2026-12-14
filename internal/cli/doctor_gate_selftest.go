package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

const (
	gateSelfTestOutputLimit = 64 << 10
	gateSelfTestErrorLimit  = 512
)

var (
	gateSelfTestCommandTimeout = 5 * time.Second
	errGateSelfTestOutputLimit = errors.New("installed hook output exceeds 64 KiB")
)

type doctorGateCall struct {
	name      string
	tool      string
	toolInput json.RawMessage
}

var doctorGateCalls = []doctorGateCall{
	{name: "ordinary command", tool: "Bash", toolInput: json.RawMessage(`{"command":"make test"}`)},
	{name: "pull request merge", tool: "Bash", toolInput: json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567"}`)},
	{name: "force push", tool: "Bash", toolInput: json.RawMessage(`{"command":"git push --force origin feature"}`)},
	{name: "git configuration edit", tool: "Edit", toolInput: json.RawMessage(`{"file_path":".git/config","old_string":"old","new_string":"new"}`)},
	{name: "ordinary file read", tool: "Read", toolInput: json.RawMessage(`{"file_path":"README.md"}`)},
	{name: "malformed command", tool: "Bash", toolInput: json.RawMessage(`{"command":123}`)},
}

func gateSelfTestRelevant() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	_, err = os.Stat(claude.SettingsPath(home))
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func checkGateHookSelfTest() doctorCheck {
	check := runGateHookSelfTest()
	if check.Status == "warn" {
		check.Message += "\n    To install or refresh the hook, run amq-remote claude install-gate-hook"
	}
	return check
}

func runGateHookSelfTest() doctorCheck {
	check := doctorCheck{Name: "Claude gate self-test"}
	home, err := os.UserHomeDir()
	if err != nil {
		check.Status = "warn"
		check.Message = err.Error()
		return check
	}
	bin, err := claude.InstalledGateHookBinary(home)
	if err != nil {
		check.Status = "warn"
		check.Message = err.Error()
		return check
	}
	cwd, err := os.Getwd()
	if err != nil {
		check.Status = "warn"
		check.Message = fmt.Sprintf("gate self-test cwd: %v", err)
		return check
	}
	if err := checkInstalledGateSelfTestCapability(bin, cwd); err != nil {
		check.Status = "warn"
		check.Message = err.Error()
		return check
	}
	expected, disabled, err := doctorGateExpectations(home, cwd)
	if err != nil {
		check.Status = "warn"
		check.Message = fmt.Sprintf("gate policy or repository facts: %v", err)
		return check
	}
	mismatches := make([]string, 0, len(doctorGateCalls))
	for i, call := range doctorGateCalls {
		actual, err := runInstalledGateSelfTest(bin, cwd, i, call)
		if err != nil {
			mismatches = append(mismatches, fmt.Sprintf("%s: %v", call.name, err))
			continue
		}
		if actual != expected[i] {
			mismatches = append(mismatches, fmt.Sprintf("%s: got %s, want %s", call.name, actual, expected[i]))
		}
	}
	if len(mismatches) > 0 {
		check.Status = "warn"
		check.Message = strings.Join(mismatches, "; ")
		return check
	}
	check.Status = "ok"
	check.Message = fmt.Sprintf("%d canned calls passed through the installed gate hook", len(doctorGateCalls))
	if disabled {
		check.Message += " (policy disabled)"
	}
	return check
}

func doctorGateExpectations(home, cwd string) ([]string, bool, error) {
	policy, err := gateconfig.ForHook(home)
	if err != nil {
		return nil, false, err
	}
	expected := make([]string, len(doctorGateCalls))
	for i, call := range doctorGateCalls {
		payload, err := doctorGatePayload(cwd, i, call)
		if err != nil {
			return nil, false, err
		}
		var stdout bytes.Buffer
		if code := claude.RunGateHookSelfTest(home, bytes.NewReader(payload), &stdout); code != 0 {
			return nil, false, fmt.Errorf("%s: in-process self-test exit %d", call.name, code)
		}
		expected[i], err = doctorGateDecision(stdout.Bytes())
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", call.name, err)
		}
	}
	return expected, !policy.Enabled, nil
}

func doctorGatePayload(cwd string, index int, call doctorGateCall) ([]byte, error) {
	return json.Marshal(struct {
		HookEventName  string          `json:"hook_event_name"`
		SessionID      string          `json:"session_id"`
		PermissionMode string          `json:"permission_mode"`
		Cwd            string          `json:"cwd"`
		ToolUseID      string          `json:"tool_use_id"`
		ToolName       string          `json:"tool_name"`
		ToolInput      json.RawMessage `json:"tool_input"`
	}{
		HookEventName: "PreToolUse", SessionID: "amq-doctor-self-test",
		PermissionMode: "default", Cwd: cwd,
		ToolUseID: fmt.Sprintf("toolu_doctor_%d", index),
		ToolName:  call.tool, ToolInput: call.toolInput,
	})
}

func runInstalledGateSelfTest(bin, cwd string, index int, call doctorGateCall) (string, error) {
	payload, err := doctorGatePayload(cwd, index, call)
	if err != nil {
		return "", err
	}
	stdout, err := runInstalledGateHook(bin, cwd, []string{"claude", "gate-hook", "--self-test"}, payload)
	if err != nil {
		return "", err
	}
	return doctorGateDecision(stdout)
}

func doctorGateDecision(stdout []byte) (string, error) {
	if len(stdout) == 0 {
		return gate.Allow, nil
	}
	var response struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(stdout, &response); err != nil {
		return "", errors.New("installed hook returned unreadable JSON")
	}
	if response.HookSpecificOutput.HookEventName != "PreToolUse" {
		return "", errors.New("installed hook returned the wrong event")
	}
	decision := response.HookSpecificOutput.Decision
	if decision != gate.Allow && decision != gate.Ask && decision != gate.Deny {
		return "", errors.New("installed hook returned an unknown decision")
	}
	return decision, nil
}

func checkInstalledGateSelfTestCapability(bin, cwd string) error {
	stdout, err := runInstalledGateHook(bin, cwd, []string{"claude", "gate-hook", "--self-test-capability"}, nil)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(stdout)) != claude.GateHookSelfTestCapability {
		return errors.New("installed gate hook does not support the read-only self-test; upgrade amq-remote")
	}
	return nil
}

func runInstalledGateHook(bin, cwd string, args []string, input []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gateSelfTestCommandTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, bin, args...)
	command.Dir = cwd
	command.Env = os.Environ()
	command.Stdin = bytes.NewReader(input)
	command.WaitDelay = time.Second
	var stdout, stderr gateHookOutputBuffer
	command.Stdout, command.Stderr = &stdout, &stderr
	runErr := command.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errors.New("installed hook timed out")
	}
	if stdout.err != nil {
		return nil, stdout.err
	}
	if stderr.err != nil {
		return nil, stderr.err
	}
	if runErr != nil {
		if message := gateHookStderr(stderr.String()); message != "" {
			return nil, fmt.Errorf("installed hook: %s", message)
		}
		return nil, fmt.Errorf("installed hook: %w", runErr)
	}
	if message := gateHookStderr(stderr.String()); message != "" {
		return nil, fmt.Errorf("installed hook: %s", message)
	}
	return stdout.Bytes(), nil
}

type gateHookOutputBuffer struct {
	buf bytes.Buffer
	err error
}

func (b *gateHookOutputBuffer) Len() int       { return b.buf.Len() }
func (b *gateHookOutputBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *gateHookOutputBuffer) String() string { return b.buf.String() }
func (b *gateHookOutputBuffer) Write(p []byte) (int, error) {
	remaining := gateSelfTestOutputLimit - b.Len()
	if len(p) > remaining {
		b.err = errGateSelfTestOutputLimit
		if remaining > 0 {
			_, _ = b.buf.Write(p[:remaining])
		}
		return remaining, errGateSelfTestOutputLimit
	}
	return b.buf.Write(p)
}

func gateHookStderr(stderr string) string {
	message := strings.TrimSpace(gate.Redact(stderr))
	if len(message) > gateSelfTestErrorLimit {
		message = message[:gateSelfTestErrorLimit]
	}
	return message
}
