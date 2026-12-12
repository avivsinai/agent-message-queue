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
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

const gateSelfTestCommandTimeout = 5 * time.Second

type doctorGateCall struct {
	name      string
	tool      string
	toolInput json.RawMessage
}

var doctorGateCalls = []doctorGateCall{
	{name: "ordinary command", tool: "Bash", toolInput: json.RawMessage(`{"command":"make test"}`)},
	{name: "pull request merge", tool: "Bash", toolInput: json.RawMessage(`{"command":"gh pr merge 42"}`)},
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
	if policy.Enabled && strings.TrimSpace(os.Getenv("AM_ROOT")) != "" && strings.TrimSpace(os.Getenv("AM_ME")) == "" {
		for i := range expected {
			expected[i] = gate.Deny
		}
		return expected, false, nil
	}
	var repository gate.Repository
	if policy.Enabled {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		repository, err = gatefacts.Discover(ctx, cwd)
		if err != nil {
			return nil, false, err
		}
	}
	for i, call := range doctorGateCalls {
		result, decideErr := gate.Decide(policy, gate.Facts{
			Session: "amq-doctor-self-test", Harness: "claude", Cwd: cwd,
			OwnerChannel: "terminal", ToolName: call.tool, ToolInput: call.toolInput,
			Repository: repository,
		})
		if decideErr != nil && result.Decision != gate.Deny {
			return nil, false, fmt.Errorf("%s: %w", call.name, decideErr)
		}
		expected[i] = result.Decision
	}
	return expected, !policy.Enabled, nil
}

func runInstalledGateSelfTest(bin, cwd string, index int, call doctorGateCall) (string, error) {
	payload, err := json.Marshal(struct {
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
	if err != nil {
		return "", err
	}
	stdout, err := runInstalledGateHook(bin, cwd, []string{"claude", "gate-hook", "--self-test"}, payload)
	if err != nil {
		return "", err
	}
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
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("installed hook timed out")
		}
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return nil, fmt.Errorf("installed hook: %s", message)
		}
		return nil, fmt.Errorf("installed hook: %w", err)
	}
	return stdout.Bytes(), nil
}
