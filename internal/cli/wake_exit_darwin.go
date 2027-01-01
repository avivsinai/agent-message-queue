//go:build darwin

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"golang.org/x/sys/unix"
)

func validateClaudeSessionRecord(reg claudeNativeRegistry, request wakeControlExitRequest) (string, error) {
	if reg.Kind != "interactive" {
		return "stop_preconditions_unproven", errors.New("claude's session is not an interactive terminal seat")
	}
	if reg.SessionID != request.SessionID {
		return "stale_epoch", errors.New("the Claude conversation changed")
	}
	start, err := time.ParseInLocation(claudeProcStartLayout, reg.ProcStart, time.UTC)
	if err != nil {
		return "stop_preconditions_unproven", errors.New("claude's process start is unavailable")
	}
	seatStart, err := launch.ProcessStartUnix(request.Seat)
	if err != nil || start.Unix() != seatStart {
		return "stale_epoch", errors.New("the Claude process start changed")
	}
	switch reg.Status {
	case "idle":
		return "", nil
	case "busy":
		return "seat_busy_in_turn", errors.New("claude reports that the seat is busy")
	case "shell":
		return "seat_busy_in_turn", errors.New("a background command still runs in this seat; wait for it or stop it, then try again")
	case "waiting":
		return "seat_waits_on_dialog", errors.New("claude is waiting for an answer or permission in this seat; answer it, then try again")
	case "":
		return "stop_preconditions_unproven", errors.New("claude's session status is unavailable")
	default:
		return "stop_preconditions_unproven", fmt.Errorf("claude reports unsupported session status %q", reg.Status)
	}
}

func claudeExitDialogGuard(request wakeControlExitRequest) (dialogguard.Check, string, error) {
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		return dialogguard.Check{}, "stop_preconditions_unproven", errors.New("claude's settings directory is unavailable")
	}
	reg, err := readClaudeSessionRecord(home, request.Seat.PID)
	if err != nil {
		return dialogguard.Check{}, "stop_preconditions_unproven", errors.New("claude's session record is unavailable")
	}
	if reason, err := validateClaudeSessionRecord(reg, request); reason != "" {
		return dialogguard.Check{}, reason, err
	}
	var version dialogguard.ClaudeVersion
	n, err := fmt.Sscanf(reg.Version, "%d.%d.%d", &version[0], &version[1], &version[2])
	known := err == nil && n == 3
	return dialogguard.CheckClaudeAt(filepath.Join(home, "settings.json"), version, known), "", nil
}

// preflightClaudeExit reads Claude's record and settings for the handler's
// initial and ready-reply checks. serveWakeSeatExit calls it once more under
// the doorbell lock directly before a typed exit or one stop signal.
var preflightClaudeExit = func(request wakeControlExitRequest) (string, error) {
	check, reason, err := claudeExitDialogGuard(request)
	if reason != "" {
		return reason, err
	}
	if request.StopSignal && check.State == dialogguard.Missing {
		return "", nil
	}
	if request.StopSignal && check.State == dialogguard.OK {
		return "stale_epoch", errors.New("claude's dialog hooks appeared after preflight; retry close")
	}
	if check.State != dialogguard.OK {
		message := strings.ReplaceAll(check.Message, "amq wake install-dialog-hook", "`amq wake install-dialog-hook`")
		return "stop_preconditions_unproven", errors.New(message)
	}
	return "", nil
}

func claudeExitPrefersStopSignal(request wakeControlExitRequest) bool {
	check, reason, _ := claudeExitDialogGuard(request)
	return reason == "" && check.State == dialogguard.Missing
}

var terminateClaudeSeat = func(pid int) error {
	return unix.Kill(pid, unix.SIGTERM)
}

const (
	wakeExitServerMaxWindow = 30 * time.Second
	wakeExitReplyMargin     = 500 * time.Millisecond
)

func capWakeExitDeadline(notAfter time.Time, now time.Time) time.Time {
	cap := now.Add(wakeExitServerMaxWindow)
	if notAfter.IsZero() || notAfter.After(cap) {
		return cap
	}
	return notAfter
}

func handleDarwinWakeExitControl(
	conn *net.UnixConn,
	root, me string,
	lock wakeLock,
	request wakeControlExitRequest,
	requests chan<- wakeHealthRequest,
	loopStopped chan struct{},
) {
	respond := func(response wakeControlExitResponse) {
		_ = json.NewEncoder(conn).Encode(response)
	}
	request.NotAfter = capWakeExitDeadline(request.NotAfter, time.Now())
	_ = conn.SetDeadline(request.NotAfter.Add(wakeExitReplyMargin))
	if reason, err := preflightClaudeExit(request); reason != "" {
		respond(newWakeExitRefusal(request, reason, fmt.Sprintf("seat %s: %v", me, err)))
		return
	}
	select {
	case <-loopStopped:
		respond(newWakeExitRefusal(request, "stale_epoch", fmt.Sprintf("seat %s: the wake ended before the exit request", me)))
		return
	default:
	}
	reply := make(chan wakeControlExitResponse, 1)
	timer := time.NewTimer(time.Until(request.NotAfter))
	defer timer.Stop()
	select {
	case requests <- wakeHealthRequest{exit: &request, exitReply: reply}:
	case <-loopStopped:
		respond(newWakeExitRefusal(request, "stale_epoch", fmt.Sprintf("seat %s: the wake ended before the exit request", me)))
		return
	case <-timer.C:
		respond(newWakeExitRefusal(request, "stop_timed_out", fmt.Sprintf("seat %s: the exit request deadline expired", me)))
		return
	}
	respondVerified := func(response wakeControlExitResponse) {
		if response.Outcome == wakeExitReady {
			if reason, err := preflightClaudeExit(request); reason != "" {
				response = newWakeExitRefusal(request, reason, fmt.Sprintf("seat %s: %v", me, err))
			}
		}
		respond(response)
	}
	select {
	case response := <-reply:
		respondVerified(response)
	case <-timer.C:
		respond(newWakeExitRefusal(request, "stop_timed_out", fmt.Sprintf("seat %s: the wake did not answer before the request deadline", me)))
	case <-loopStopped:
		select {
		case response := <-reply:
			respondVerified(response)
		default:
			respond(newWakeExitRefusal(request, "stale_epoch", fmt.Sprintf("seat %s: the wake ended before the exit reply", me)))
		}
	}
}

func wakeExitInputEmpty(cfg *wakeConfig) (bool, error) {
	switch cfg.inputReadFactForOSWithPending("darwin", cfg.activeSeatExit != nil) {
	case "clean_own":
		return true, nil
	case "unknown", "unavailable":
		return false, errors.New("the terminal read time is unusable")
	default:
		return false, nil
	}
}

func validateWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) (string, error) {
	if request.NotAfter.IsZero() || !cfg.wakeDoorbellNow().Before(request.NotAfter) {
		return "stop_timed_out", errors.New("the exit request deadline expired")
	}
	if cfg.wakeOwner == nil || request.Seat.PID != cfg.wakeOwner.PID ||
		request.Seat.ProcessStart != cfg.wakeOwner.ProcessStart || launch.CompareBootID(request.Seat.BootID, cfg.wakeOwner.BootID) != launch.BootIDMatch {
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
	if request.Provider != launch.ClaudeProvider || cfg.harness != harness.Claude || request.SessionID == "" {
		return "stop_preconditions_unproven", errors.New("this seat does not have a supported conditional exit path")
	}
	if cfg.settings.attended || cfg.injectVia != "" || cfg.injectViaHook != nil {
		return "stop_preconditions_unproven", errors.New("the seat's terminal input cannot be verified")
	}
	mode := effectiveInjectMode(cfg)
	if mode == wakeInjectModePaste {
		return "seat_dirty_editor", errors.New("paste delivery cannot prove that the input box is empty")
	}
	if mode != wakeInjectModeRaw {
		return "stop_preconditions_unproven", errors.New("conditional exit needs the built-in terminal path")
	}
	if state, err := cfg.dialogState(); err != nil || state != wakeDialogClosed {
		return "seat_waits_on_dialog", errors.New("a Claude question, permission dialog or unreadable dialog marker is open")
	}
	ownExitPending := cfg.activeSeatExit != nil && cfg.activeSeatExit.writeAttempted
	if cfg.ownTextPending && !ownExitPending || cfg.inputRecoveryRequired || cfg.doorbell.pendingInput() ||
		cfg.activeSeatExit == nil && cfg.inputDelivery.pending() ||
		(cfg.commands != nil && cfg.commands.typing.ID != "") {
		return "seat_dirty_editor", errors.New("an earlier terminal command is incomplete")
	}
	clean, err := wakeExitInputEmpty(cfg)
	if err != nil {
		return "stop_preconditions_unproven", err
	}
	if !clean {
		return "seat_dirty_editor", errors.New("the input box is not proven empty")
	}
	return "", nil
}

func serveWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) wakeControlExitResponse {
	refuse := func(reason string, err error) wakeControlExitResponse {
		if reason == "" {
			reason = "stop_preconditions_unproven"
		}
		if reason == "seat_dirty_editor" {
			if cfg.inputRecoveryRequired && cfg.ownSubmitPending {
				return newWakeExitRefusal(request, reason, fmt.Sprintf("seat %s: an earlier terminal command may be incomplete; exit or restart the seat yourself", cfg.me))
			}
			if effectiveInjectMode(cfg) == wakeInjectModePaste {
				return newWakeExitRefusal(request, reason, fmt.Sprintf("AMQ cannot prove that the input box of %s is empty. Exit it yourself.", cfg.me))
			}
			return newWakeExitRefusal(request, reason, fmt.Sprintf("AMQ cannot prove that the input box of %s is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell.", cfg.me))
		}
		return newWakeExitRefusal(request, reason, fmt.Sprintf("seat %s: %v", cfg.me, err))
	}
	reason, err := validateWakeSeatExit(cfg, request)
	if err == nil && request.Preflight {
		return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitReady}
	}
	if err != nil {
		return refuse(reason, err)
	}
	// The final Claude record and idle read shares the doorbell's lock with the
	// terminal read-fact check above and the single write or signal below.
	if reason, err = preflightClaudeExit(request); reason != "" {
		return refuse(reason, err)
	}
	if request.StopSignal {
		holder, holderErr := launch.HolderOf(request.Seat.PID)
		if holderErr != nil || holder != request.Seat || !cfg.wakeDoorbellNow().Before(request.NotAfter) {
			return refuse("stale_epoch", errors.New("the exact Claude process changed before the stop signal"))
		}
		if signalErr := terminateClaudeSeat(holder.PID); signalErr != nil {
			return newWakeExitRefusal(request, "stop_indeterminate", fmt.Sprintf("seat %s: the Claude stop signal failed: %v; inspect the seat yourself", cfg.me, signalErr))
		}
		return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitSignaled}
	}

	attempt := &wakeExitAttempt{request: request}
	cfg.activeSeatExit = attempt
	defer func() { cfg.activeSeatExit = nil }()
	cfg.beginInputAttempt()
	accepted, injectErr := injectTerminalNotification(cfg, effectiveInjectMode(cfg), "/exit", true, true)
	if accepted && injectErr == nil {
		return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitTyped}
	}
	if attempt.writeAttempted {
		if injectErr == nil {
			if attempt.reason != "" {
				injectErr = errors.New(attempt.reason)
			} else {
				injectErr = errors.New("terminal conditions changed after the exit payload")
			}
		}
		markWakeInputRecoveryRequired(cfg, injectErr)
		return wakeControlExitResponse{Generation: request.Generation, Outcome: wakeExitIndeterminate,
			Reason: "stop_indeterminate", Detail: fmt.Sprintf("seat %s: the exit command may be incomplete (%v); exit or restart the seat yourself", cfg.me, injectErr)}
	}
	if injectErr != nil {
		err = injectErr
	} else {
		err = errors.New("the terminal conditions changed before the exit command was written")
	}
	if attempt.reason != "" {
		reason = attempt.reason
	} else {
		reason = "stop_preconditions_unproven"
	}
	cfg.inputDelivery.reset()
	return refuse(reason, err)
}

var wakeExitReplyBackstop = 15 * time.Second

var requestWakeSeatExit = func(root, handle string, request wakeControlExitRequest, preflight bool) (string, error) {
	request.Preflight = preflight
	deadline := request.NotAfter
	if deadline.IsZero() {
		return "stop_indeterminate", fmt.Errorf("seat %s: exit request has no deadline", handle)
	}
	if !time.Now().Before(deadline) {
		return "stop_timed_out", fmt.Errorf("seat %s: the exit request deadline expired before the wake request", handle)
	}
	agentDir, err := openWakeAgentDir(root, handle)
	if err != nil {
		return "stop_indeterminate", fmt.Errorf("seat %s: %v", handle, err)
	}
	defer func() { _ = agentDir.Close() }()
	name, err := darwinControlSocketName(agentDir, wakeControlSocketPath(root, handle, request.Generation))
	if err != nil {
		return "stop_indeterminate", fmt.Errorf("seat %s: %v", handle, err)
	}
	connect := time.Second
	if remaining := time.Until(deadline); remaining < connect {
		connect = remaining
	}
	conn, err := dialDarwinUnixAt(agentDir, name, connect)
	if err != nil {
		return "stale_epoch", fmt.Errorf("seat %s: the wake control socket is unavailable before the request", handle)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(deadline)
	if json.NewEncoder(conn).Encode(request) != nil {
		return "stop_indeterminate", fmt.Errorf("seat %s: could not send the exit request", handle)
	}
	// The loop's reply remains authoritative. The backstop only bounds a lost
	// reply after the loop accepted the request.
	_ = conn.SetDeadline(deadline.Add(wakeExitReplyBackstop))
	var response wakeControlExitResponse
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		if !time.Now().Before(deadline) {
			return "stop_timed_out", fmt.Errorf("seat %s: the wake did not answer before the request deadline", handle)
		}
		if !preflight {
			if request.StopSignal {
				return "stop_indeterminate", &wakeExitReplyLostError{error: fmt.Errorf("seat %s: the stop signal may have been sent; exit or restart the seat yourself", handle)}
			}
			return "stop_indeterminate", &wakeExitReplyLostError{error: fmt.Errorf("seat %s: the exit command may have been typed; exit or restart the seat yourself", handle)}
		}
		return "stale_epoch", fmt.Errorf("seat %s: the wake is older and does not support Claude exit; in seat %s, run `%s`", handle, handle, wakeRestartRemedy(root, handle).String())
	}
	if response.Generation != request.Generation {
		return "stop_indeterminate", fmt.Errorf("seat %s: the wake returned an invalid exit response", handle)
	}
	if (response.Outcome == wakeExitReady && preflight) ||
		(response.Outcome == wakeExitTyped && !preflight && !request.StopSignal) ||
		(response.Outcome == wakeExitSignaled && !preflight && request.StopSignal) {
		return "", nil
	}
	if response.Reason != "" {
		return response.Reason, errors.New(response.Detail)
	}
	return "stop_indeterminate", errors.New("the wake returned an invalid exit outcome")
}
