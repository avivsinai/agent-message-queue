//go:build darwin

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteClaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

type claudeAgentStatus struct {
	PID       *int   `json:"pid"`
	SessionID string `json:"sessionId"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
}

func parseClaudeSeatIdle(output []byte, request wakeControlExitRequest) (string, error) {
	var sessions []claudeAgentStatus
	if json.Unmarshal(output, &sessions) != nil {
		return "stop_preconditions_unproven", errors.New("claude's idle status is unreadable")
	}
	found := false
	for _, session := range sessions {
		if session.PID == nil || *session.PID != request.Seat.PID || session.SessionID != request.SessionID {
			continue
		}
		if found {
			return "stop_preconditions_unproven", errors.New("claude lists the seat more than once")
		}
		found = true
		if session.Kind != "interactive" {
			return "stop_preconditions_unproven", errors.New("claude's session is not an interactive terminal seat")
		}
		if session.Status != "idle" {
			return "seat_busy_in_turn", errors.New("claude reports that the seat is busy")
		}
	}
	if !found {
		return "stop_preconditions_unproven", errors.New("claude does not list the exact process and session")
	}
	return "", nil
}

var probeClaudeSeatIdle = func(ctx context.Context, request wakeControlExitRequest) (string, error) {
	output, err := exec.CommandContext(ctx, request.ProviderExecutable, "agents", "--json").Output()
	if err != nil {
		return "stop_preconditions_unproven", errors.New("claude's idle status is unavailable")
	}
	if len(output) > 1<<20 {
		return "stop_preconditions_unproven", errors.New("claude's session list is too large to verify")
	}
	return parseClaudeSeatIdle(output, request)
}

var validateClaudeExitExecutable = func(request wakeControlExitRequest) error {
	return launch.ValidateProviderExecutable(launch.ExecutionTicket{
		TargetArgv: []string{request.ProviderArgv0}, ProviderExecutable: request.ProviderExecutable,
		ProviderExecutableIdentity: request.ProviderExecutableIdentity,
	})
}

var checkClaudeExitHooks = func(cfg *wakeConfig, request wakeControlExitRequest) (string, error) {
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		return "stop_preconditions_unproven", errors.New("claude's settings directory is unavailable")
	}
	version, known := dialogguard.InstalledClaudeVersion()
	if check := dialogguard.CheckClaudeAt(remoteClaude.SettingsPath(home), version, known); check.State != dialogguard.OK {
		return "stop_preconditions_unproven", errors.New("claude's complete dialog hooks are not installed")
	}
	if state, err := cfg.dialogState(); err != nil || state != wakeDialogClosed {
		return "seat_waits_on_dialog", errors.New("a Claude question, permission dialog or unreadable dialog marker is open")
	}
	return "", nil
}

func handleDarwinWakeExitControl(
	conn *net.UnixConn,
	root, me string,
	lock wakeLock,
	request wakeControlExitRequest,
	requests chan<- wakeHealthRequest,
) {
	respond := func(response wakeControlExitResponse) {
		response.Generation = request.Generation
		_ = json.NewEncoder(conn).Encode(response)
	}
	owner := lock.ResumeOwner
	if requests == nil || owner == nil || request.Seat.PID != owner.PID ||
		request.Seat.ProcessStart != owner.ProcessStart || request.Seat.BootID != owner.BootID ||
		request.Generation == "" || request.Generation != lock.Generation {
		respond(newWakeExitRefusal(request, "stale_epoch", fmt.Sprintf("seat %s: the seat or wake generation changed before the exit request", me)))
		return
	}
	reply := make(chan wakeControlExitResponse, 1)
	timer := time.NewTimer(time.Until(request.NotAfter))
	defer timer.Stop()
	select {
	case requests <- wakeHealthRequest{exit: &request, exitReply: reply}:
	case <-timer.C:
		respond(newWakeExitRefusal(request, "stop_timed_out", fmt.Sprintf("seat %s: the exit request deadline expired", me)))
		return
	}
	// Once the loop accepts, only its reply decides the outcome. A handler
	// timer must not report a timeout while the loop is acting on the request.
	respond(<-reply)
}

func validateWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) (string, error) {
	if request.NotAfter.IsZero() || !cfg.wakeDoorbellNow().Before(request.NotAfter) {
		return "stop_timed_out", errors.New("the exit request deadline expired")
	}
	if cfg.wakeOwner == nil || request.Seat.PID != cfg.wakeOwner.PID ||
		request.Seat.ProcessStart != cfg.wakeOwner.ProcessStart || request.Seat.BootID != cfg.wakeOwner.BootID {
		return "stale_epoch", errors.New("the seat process changed before the exit request")
	}
	if state, _ := launch.InspectHolder(request.Seat); state != launch.LeaseValid {
		return "stale_epoch", errors.New("the exact seat process is no longer live")
	}
	if cfg.inspectTerminalGeneration == nil {
		return "stop_preconditions_unproven", errors.New("the wake generation cannot be inspected")
	}
	current := cfg.inspectTerminalGeneration()
	if !current.Exists || !current.IdentityConfirmed || current.Status != wakeLockValid || current.Lock.Generation != request.Generation ||
		request.Generation != cfg.terminalGeneration {
		return "stale_epoch", errors.New("the wake generation changed before the exit request")
	}
	if request.Provider != launch.ClaudeProvider || cfg.harness != harness.Claude ||
		request.ProviderExecutable == "" || !filepath.IsAbs(request.ProviderExecutable) || request.SessionID == "" {
		return "stop_preconditions_unproven", errors.New("this seat does not have a supported conditional exit path")
	}
	if cfg.settings.attended || cfg.injectVia != "" || cfg.injectViaHook != nil {
		return "stop_preconditions_unproven", errors.New("the seat's terminal input cannot be verified")
	}
	if mode := effectiveInjectMode(cfg); mode != wakeInjectModeRaw && mode != wakeInjectModePaste {
		return "stop_preconditions_unproven", errors.New("conditional exit needs the built-in terminal path")
	}
	if err := validateClaudeExitExecutable(request); err != nil {
		return "stop_preconditions_unproven", errors.New("claude's executable identity changed")
	}
	probeCtx, cancel := context.WithDeadline(context.Background(), request.NotAfter)
	defer cancel()
	if reason, err := probeClaudeSeatIdle(probeCtx, request); reason != "" || err != nil {
		if reason == "" {
			reason = "stop_preconditions_unproven"
		}
		return reason, err
	}
	if reason, err := checkClaudeExitHooks(cfg, request); reason != "" || err != nil {
		if reason == "" {
			reason = "stop_preconditions_unproven"
		}
		return reason, err
	}
	if cfg.inputRecoveryRequired || cfg.inputDelivery.pending() || cfg.doorbell.pendingInput() ||
		(cfg.commands != nil && cfg.commands.typing.ID != "") {
		return "seat_dirty_editor", errors.New("an earlier terminal command is incomplete")
	}
	switch cfg.inputReadFact() {
	case "clean_own":
		return "", nil
	case "unknown", "unavailable":
		return "stop_preconditions_unproven", errors.New("the terminal read time is unusable")
	default:
		return "seat_dirty_editor", errors.New("the input box is not proven empty")
	}
}

func wakeExitEmptyEditorMessage(seat string) string {
	return fmt.Sprintf("AMQ cannot prove that the input box of %s is empty. Press Ctrl-C in it or exit it yourself.", seat)
}

func serveWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) wakeControlExitResponse {
	reason, err := validateWakeSeatExit(cfg, request)
	if err == nil {
		return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitReady}
	}
	if reason == "" {
		reason = "stop_preconditions_unproven"
	}
	if reason == "seat_dirty_editor" {
		return newWakeExitRefusal(request, reason, wakeExitEmptyEditorMessage(cfg.me))
	}
	return newWakeExitRefusal(request, reason, fmt.Sprintf("seat %s: %v", cfg.me, err))
}

var requestClaudeSeatExit = func(ctx context.Context, root, handle string, request wakeControlExitRequest) (string, error) {
	response, err := requestWakeSeatExit(ctx, root, handle, request)
	if err != nil {
		return "stop_indeterminate", fmt.Errorf("seat %s: %v", handle, err)
	}
	if response.Outcome == wakeExitReady {
		return "", nil
	}
	if response.Reason != "" {
		return response.Reason, errors.New(response.Detail)
	}
	return "stop_indeterminate", errors.New("claude's exit preflight returned an invalid outcome")
}

func requestWakeSeatExit(ctx context.Context, root, handle string, request wakeControlExitRequest) (wakeControlExitResponse, error) {
	deadline := request.NotAfter
	if deadline.IsZero() {
		return wakeControlExitResponse{}, errors.New("exit request has no deadline")
	}
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	agentDir, err := openWakeAgentDir(root, handle)
	if err != nil {
		return wakeControlExitResponse{}, err
	}
	defer func() { _ = agentDir.Close() }()
	name, err := darwinControlSocketName(agentDir, wakeControlSocketPath(root, handle, request.Generation))
	if err != nil {
		return wakeControlExitResponse{}, err
	}
	connect := time.Second
	if remaining := time.Until(deadline); remaining < connect {
		connect = remaining
	}
	conn, err := dialDarwinUnixAt(agentDir, name, connect)
	if err != nil {
		return newWakeExitRefusal(request, "stale_epoch", fmt.Sprintf("seat %s: the wake control socket is unavailable before the request", handle)), nil
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(deadline)
	if json.NewEncoder(conn).Encode(request) != nil {
		return wakeControlExitResponse{}, errors.New("could not send the exit request")
	}
	// The loop enforces NotAfter after acceptance. Do not give the client a
	// second deadline race while it waits for that authoritative reply.
	_ = conn.SetDeadline(time.Time{})
	var response wakeControlExitResponse
	if json.NewDecoder(conn).Decode(&response) != nil || response.Generation != request.Generation {
		return wakeControlExitResponse{}, errors.New("the wake returned an invalid exit response")
	}
	return response, nil
}
