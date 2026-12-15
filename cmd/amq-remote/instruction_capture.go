package main

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// resolveCaptureSeats limits capture to seats selected when the endpoint starts.
// The endpoint handle is the default, preserving the original single-seat behavior.
func resolveCaptureSeats(raw []string, endpointSeat string) ([]string, error) {
	if len(raw) == 0 {
		return []string{endpointSeat}, nil
	}
	seats := expandCSV(raw)
	if len(seats) == 0 {
		return nil, fmt.Errorf("capture seat must not be empty")
	}
	for _, seat := range seats {
		if err := fsq.ValidateHandle(seat); err != nil || seat == thread.HumanHandle {
			return nil, fmt.Errorf("invalid capture seat %q", seat)
		}
	}
	return seats, nil
}

// matchCaptureConfig selects one enabled candidate by the exact native binding.
// A malformed candidate is local to that seat; other candidates remain usable.
func matchCaptureConfig(root *fsq.DeliveryRoot, req ipc.PromptRequest, seats []string, warn func(string, error)) (instruction.CaptureConfig, bool, error) {
	var selected instruction.CaptureConfig
	matched := false
	for _, seat := range seats {
		cfg, err := instruction.ReadCaptureConfig(root, seat)
		if err != nil {
			if warn != nil {
				warn(seat, err)
			}
			continue
		}
		if !cfg.Enabled || cfg.Harness != requestHarness(req) || cfg.NativeSession != req.NativeSession ||
			cfg.TargetID != req.TargetID || cfg.Instance != req.Instance {
			continue
		}
		if matched {
			return instruction.CaptureConfig{}, false, fmt.Errorf("ambiguous owner capture binding for seats %s and %s", selected.Seat, seat)
		}
		selected, matched = cfg, true
	}
	return selected, matched, nil
}

// captureOwnerPrompt observes the same prompt report as grant handoff. It
// never changes its reply, and it requires the live bound terminal as well as
// the operator's enabled capture configuration before writing owner evidence.
func captureOwnerPrompt(verify func(core.PromptReport) bool, root string, seats []string, stderr io.Writer) func(ipc.PromptRequest) ipc.PromptReply {
	if stderr == nil {
		stderr = io.Discard
	}
	return func(req ipc.PromptRequest) ipc.PromptReply {
		if req.Words == "" || req.StubID != "" {
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		warn := func(err error) { _, _ = fmt.Fprintf(stderr, "owner-input capture %s: %v\n", req.EventID, err) }
		if req.EventID == "" || req.SourceBodySHA256 == "" {
			warn(errors.New("refusing incomplete native evidence"))
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		if req.SourceBodySHA256 != instruction.Digest(req.Words) {
			warn(errors.New("refusing words that differ from the source digest"))
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		at, err := time.Parse(time.RFC3339Nano, req.ObservedAt)
		if err != nil || at.IsZero() {
			warn(errors.New("refusing an invalid observation time"))
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			warn(err)
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			warn(err)
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		defer func() { _ = deliveryRoot.Close() }()
		cfg, matched, err := matchCaptureConfig(deliveryRoot, req, seats, func(seat string, err error) {
			warn(fmt.Errorf("capture settings for %s: %w", seat, err))
		})
		if err != nil {
			warn(err)
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		if !matched {
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		report := promptReport(req)
		if !verify(report) {
			warn(errors.New("refusing an unverified terminal binding"))
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		input := instruction.TerminalInput{
			Harness: requestHarness(req), NativeSession: req.NativeSession, Seat: cfg.Seat,
			TargetID: req.TargetID, Instance: req.Instance, EventID: req.EventID,
			Interactive: true, Words: req.Words, ObservedAt: at,
			SourceBodySHA256: req.SourceBodySHA256,
		}
		result, err := instruction.CaptureTerminal(deliveryRoot, input)
		if err == nil && result.Captured && result.Reason == "capture_staged" {
			// The lifecycle lock ingests staged evidence before it releases.
			// Wait once within its bounded acquisition, then verify committed
			// readback. Staging alone is never a saved outcome.
			err = instruction.WithOwnerEvidenceLock(deliveryRoot, func() error { return nil })
			if err == nil {
				var record instruction.Record
				record, err = instruction.Lookup(deliveryRoot, "", input.EventID)
				if err == nil {
					if record.Words != input.Words || !record.Verify().OwnerVerified {
						err = errors.New("committed capture readback differs from the submitted evidence")
					} else {
						result = instruction.CaptureResult{Captured: true, ID: record.ID}
					}
				}
			}
		}
		if err != nil {
			warn(err)
			if result.Captured && result.Reason == "capture_staged" {
				_, _ = fmt.Fprintf(stderr, "owner-input capture %s: staged evidence %s\n", req.EventID, result.ID)
			}
			return ipc.PromptReply{CaptureStatus: "unknown"}
		}
		if result.Captured {
			_, _ = fmt.Fprintf(stderr, "owner-input capture %s: saved evidence %s\n", req.EventID, result.ID)
		}
		status := "unknown"
		if result.Captured {
			status = "saved"
			if result.Reason == "capture_staged" {
				status = "unknown"
			}
		} else if result.Reason == "capture_disabled" || result.Reason == "amq_injected_input" || result.Reason == "amq_wake_notice" || result.Reason == "empty_prompt" {
			status = "refused"
		}
		if result.Reason == "amq_injected_input" && instruction.HasInjectedWakeLine(req.Words) {
			warn(errors.New("skipped amq_injected_input: wake line present"))
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		if !result.Captured && result.Reason != "capture_disabled" && result.Reason != "amq_injected_input" && result.Reason != "amq_wake_notice" && result.Reason != "empty_prompt" {
			warn(fmt.Errorf("capture was not recorded: %s", result.Reason))
		}
		return ipc.PromptReply{CaptureStatus: status}
	}
}

// ownerCaptureBinding answers a metadata-only probe. No prompt bytes or
// digest are present when it checks the enabled configuration and live endpoint.
func ownerCaptureBinding(verify func(core.PromptReport) bool, root string, seats []string, stderr io.Writer) func(ipc.PromptRequest) bool {
	if stderr == nil {
		stderr = io.Discard
	}
	return func(req ipc.PromptRequest) bool {
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			return false
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			return false
		}
		defer func() { _ = deliveryRoot.Close() }()
		_, matched, err := matchCaptureConfig(deliveryRoot, req, seats, func(seat string, err error) {
			_, _ = fmt.Fprintf(stderr, "owner-input capture settings for %s: %v\n", seat, err)
		})
		return err == nil && matched && verify(promptReport(req))
	}
}

func promptReport(req ipc.PromptRequest) core.PromptReport {
	return core.PromptReport{TargetID: req.TargetID, Instance: req.Instance,
		Prompt: core.Prompt{NativeSession: req.NativeSession, Mode: req.Mode}, StubID: req.StubID}
}

func requestHarness(req ipc.PromptRequest) string {
	if req.Harness == "" {
		return "claude"
	}
	return req.Harness
}
