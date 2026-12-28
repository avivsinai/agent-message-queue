package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

type captureWarningSet struct {
	mu   sync.Mutex
	last map[string]string
}

func captureWarnings(optional []*captureWarningSet) *captureWarningSet {
	if len(optional) != 0 && optional[0] != nil {
		return optional[0]
	}
	return &captureWarningSet{last: map[string]string{}}
}

func (s *captureWarningSet) emit(stderr io.Writer, key, message, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last[key] == message {
		return
	}
	s.last[key] = message
	_, _ = fmt.Fprintf(stderr, format, args...)
}

func (s *captureWarningSet) clear(key string) {
	s.mu.Lock()
	delete(s.last, key)
	s.mu.Unlock()
}

func (s *captureWarningSet) retainSettings(active map[string]bool) {
	s.mu.Lock()
	for key := range s.last {
		if len(key) > len("settings:") && key[:len("settings:")] == "settings:" && !active[key[len("settings:"):]] {
			delete(s.last, key)
		}
	}
	s.mu.Unlock()
}

func captureMatchWarningKey(req ipc.PromptRequest) string {
	return "match:" + req.TargetID + "\x00" + req.Instance + "\x00" + req.NativeSession
}

// matchCaptureConfig selects one enabled candidate by the exact native binding.
// A malformed candidate is local to that seat; other candidates remain usable.
func matchCaptureConfig(root *fsq.DeliveryRoot, req ipc.PromptRequest, warn func(string, error), optionalRetain ...func(map[string]bool)) (instruction.CaptureConfig, bool, error) {
	configs, issues, err := instruction.CaptureConfigs(root)
	if err != nil {
		return instruction.CaptureConfig{}, false, err
	}
	active := map[string]bool{}
	for _, cfg := range configs {
		active[cfg.Seat] = true
	}
	for _, issue := range issues {
		active[issue.Seat] = true
	}
	if len(optionalRetain) != 0 && optionalRetain[0] != nil {
		optionalRetain[0](active)
	}
	for _, cfg := range configs {
		if warn != nil {
			warn(cfg.Seat, nil)
		}
	}
	for _, issue := range issues {
		if warn != nil {
			warn(issue.Seat, issue.Err)
		}
	}
	var selected instruction.CaptureConfig
	matched := false
	for _, cfg := range configs {
		if !cfg.Enabled || cfg.Harness != requestHarness(req) || cfg.NativeSession != req.NativeSession ||
			cfg.TargetID != req.TargetID || cfg.Instance != req.Instance {
			continue
		}
		if matched {
			return instruction.CaptureConfig{}, false, fmt.Errorf("ambiguous owner capture binding for seats %s and %s", selected.Seat, cfg.Seat)
		}
		selected, matched = cfg, true
	}
	return selected, matched, nil
}

// openConfiguredSeatRoot opens root for one seat and reads the seat's capture
// settings. The settings and every saved record name the root in the spelling
// the owner configured, so a root reached through a symlink opens in that
// spelling once it proves to be the same directory. An error keeps the settings
// that ReadCaptureConfig could decode.
func openConfiguredSeatRoot(root, seat string) (*fsq.DeliveryRoot, instruction.CaptureConfig, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return nil, instruction.CaptureConfig{}, err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return nil, instruction.CaptureConfig{}, err
	}
	cfg, err := instruction.ReadCaptureConfig(deliveryRoot, seat)
	if recorded := cfg.RootNamespace; err != nil && filepath.IsAbs(recorded) && filepath.Clean(recorded) != deliveryRoot.Base() {
		if configured, openErr := fsq.OpenDeliveryRoot(recorded, identity); openErr == nil {
			_ = deliveryRoot.Close()
			deliveryRoot = configured
			cfg, err = instruction.ReadCaptureConfig(deliveryRoot, seat)
		}
	}
	if err != nil {
		_ = deliveryRoot.Close()
		return nil, cfg, err
	}
	return deliveryRoot, cfg, nil
}

func readSeatCaptureConfig(root, seat string) (instruction.CaptureConfig, error) {
	deliveryRoot, cfg, err := openConfiguredSeatRoot(root, seat)
	if err == nil {
		_ = deliveryRoot.Close()
	}
	return cfg, err
}

// captureBindingMismatch names the first setting of cfg that does not match
// the terminal of req.
func captureBindingMismatch(cfg instruction.CaptureConfig, req ipc.PromptRequest) error {
	switch {
	case !cfg.Enabled || cfg.Harness != requestHarness(req):
		return fmt.Errorf("%s capture is not enabled for this seat", requestHarness(req))
	case cfg.NativeSession != req.NativeSession:
		return errors.New("configured conversation differs from submitted conversation")
	case cfg.TargetID != req.TargetID:
		return fmt.Errorf("configured target %q differs from %q", cfg.TargetID, req.TargetID)
	case cfg.Instance != req.Instance:
		return fmt.Errorf("configured instance %q differs from %q", cfg.Instance, req.Instance)
	}
	return nil
}

// captureOwnerPrompt observes the same prompt report as grant handoff. It
// never changes its reply, and it requires the live bound terminal as well as
// the operator's enabled capture configuration before writing owner evidence.
func captureOwnerPrompt(verify func(core.PromptReport) bool, root string, stderr io.Writer, optionalWarnings ...*captureWarningSet) func(ipc.PromptRequest) ipc.PromptReply {
	return captureOwnerPromptForSeat(verify, "", root, stderr, optionalWarnings...)
}

// captureOwnerPromptForSeat reads only expectedSeat's settings when it is set,
// and then gives a reason when they do not match the terminal.
func captureOwnerPromptForSeat(verify func(core.PromptReport) bool, expectedSeat, root string, stderr io.Writer, optionalWarnings ...*captureWarningSet) func(ipc.PromptRequest) ipc.PromptReply {
	if stderr == nil {
		stderr = io.Discard
	}
	warnings := captureWarnings(optionalWarnings)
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
		var deliveryRoot *fsq.DeliveryRoot
		var cfg instruction.CaptureConfig
		if expectedSeat != "" {
			deliveryRoot, cfg, err = openConfiguredSeatRoot(root, expectedSeat)
			if err != nil {
				warn(err)
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
			defer func() { _ = deliveryRoot.Close() }()
			if err := captureBindingMismatch(cfg, req); err != nil {
				warn(err)
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
		} else {
			identity, err := fsq.SnapshotDeliveryRoot(root)
			if err != nil {
				warn(err)
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
			deliveryRoot, err = fsq.OpenDeliveryRoot(root, identity)
			if err != nil {
				warn(err)
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
			defer func() { _ = deliveryRoot.Close() }()
			var matched bool
			cfg, matched, err = matchCaptureConfig(deliveryRoot, req, func(seat string, err error) {
				if err == nil {
					warnings.clear("settings:" + seat)
					return
				}
				warnings.emit(stderr, "settings:"+seat, err.Error(), "owner-input capture settings for %s: %v\n", seat, err)
			}, warnings.retainSettings)
			if err != nil {
				warnings.emit(stderr, captureMatchWarningKey(req), err.Error(), "owner-input capture %s: %v\n", req.EventID, err)
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
			warnings.clear(captureMatchWarningKey(req))
			if !matched {
				return ipc.PromptReply{CaptureStatus: "refused"}
			}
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
		admission, gateErr := zapgate.Admit(deliveryRoot.Base())
		if gateErr != nil {
			var refusal *zapgate.Refusal
			if errors.As(gateErr, &refusal) {
				_, _ = fmt.Fprintf(stderr, "owner-input capture %s: not recorded, project is moving\n", req.EventID)
			} else {
				_, _ = fmt.Fprintf(stderr, "owner-input capture %s: not recorded: %v\n", req.EventID, gateErr)
			}
			return ipc.PromptReply{CaptureStatus: "refused"}
		}
		defer admission.Release()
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
						if _, aliasErr := displayid.AllocateRecord(deliveryRoot, displayid.KindOwnerRecord, input.EventID); aliasErr != nil && !displayid.Deferred(aliasErr) {
							warn(fmt.Errorf("display alias deferred: %w", aliasErr))
						}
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
		} else if result.Reason == "capture_disabled" || result.Reason == "capture_harness_unsupported" || result.Reason == "amq_injected_input" || result.Reason == "amq_wake_notice" || result.Reason == "empty_prompt" {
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
func ownerCaptureBinding(verify func(core.PromptReport) bool, root string, stderr io.Writer, optionalWarnings ...*captureWarningSet) func(ipc.PromptRequest) bool {
	if stderr == nil {
		stderr = io.Discard
	}
	warnings := captureWarnings(optionalWarnings)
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
		_, matched, err := matchCaptureConfig(deliveryRoot, req, func(seat string, err error) {
			if err == nil {
				warnings.clear("settings:" + seat)
				return
			}
			warnings.emit(stderr, "settings:"+seat, err.Error(), "owner-input capture settings for %s: %v\n", seat, err)
		}, warnings.retainSettings)
		if err != nil {
			warnings.emit(stderr, captureMatchWarningKey(req), err.Error(), "owner-input capture probe: %v\n", err)
			return false
		}
		warnings.clear(captureMatchWarningKey(req))
		return matched && verify(promptReport(req))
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
