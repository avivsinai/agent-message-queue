package instruction

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func prepareCaptureMessage(root *fsq.DeliveryRoot, cfg CaptureConfig, input TerminalInput) (Capture, []byte, string, error) {
	matches := input.Harness == cfg.Harness && input.NativeSession == cfg.NativeSession &&
		input.Seat == cfg.Seat && input.TargetID == cfg.TargetID && input.Instance == cfg.Instance &&
		input.Interactive && !input.ObservedAt.IsZero() && len(input.Words) <= MaxPromptBytes
	if !matches {
		return Capture{}, nil, "", fmt.Errorf("terminal input does not match the enabled owner-facing lead binding")
	}
	if input.ObservedAt.After(time.Now().Add(time.Second)) {
		return Capture{}, nil, "", fmt.Errorf("capture observation time is in the future")
	}
	if input.SourceBodySHA256 != Digest(input.Words) {
		return Capture{}, nil, "", fmt.Errorf("native input words do not match the source body digest")
	}
	if strings.TrimSpace(input.Words) == "" {
		return Capture{}, nil, "empty_prompt", nil
	}
	// Wake comparison never changes the stored source bytes or their digest.
	sourceText := nativeInputComparisonText(input.Words)
	injectedWake := HasInjectedWakeLine(input.Words)
	if (harness.WakeTurnClass(sourceText) == harness.Doorbell && !injectedWake) || sourceText == harness.UrgentSteerLine {
		return Capture{}, nil, "amq_wake_notice", nil
	}
	if injectedWake {
		return Capture{}, nil, "amq_injected_input", nil
	}
	if err := fsq.ValidateMessageFilename(input.EventID + ".md"); err != nil {
		return Capture{}, nil, "", fmt.Errorf("native source event ID: %w", err)
	}
	method, ok := captureSourceMethod(input.Harness)
	if !ok {
		return Capture{}, nil, "", fmt.Errorf("unsupported capture harness %q", input.Harness)
	}
	proof := Capture{Schema: CaptureSchema, Type: captureType,
		CapturedAt: input.ObservedAt.UTC().Format(time.RFC3339Nano), BodySHA256: Digest(input.Words),
		Source: Source{Channel: ChannelTerminal, Harness: input.Harness, NativeSession: cfg.NativeSession,
			Seat: input.Seat, RootNamespace: root.Base(), TargetID: cfg.TargetID,
			Instance: cfg.Instance, EventID: input.EventID, Method: method}}
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: input.EventID,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: proof.CapturedAt, Kind: format.KindEvent, Priority: format.PriorityLow,
		Context: map[string]any{CaptureContext: proof}}, Body: input.Words}
	data, err := msg.MarshalPreserveBody()
	if err != nil {
		return Capture{}, nil, "", err
	}
	parsed, err := format.ParseMessage(data)
	if err != nil {
		return Capture{}, nil, "", fmt.Errorf("capture round-trip: %w", err)
	}
	var decoded Capture
	if err := decodeCapture(parsed.Header.Context, &decoded); err != nil {
		return Capture{}, nil, "", fmt.Errorf("capture proof round-trip: %w", err)
	}
	if parsed.Body != input.Words || parsed.Header.ID != msg.Header.ID ||
		parsed.Header.From != thread.HumanHandle || parsed.Header.Thread != CaptureThread ||
		parsed.Header.Kind != format.KindEvent || parsed.Header.Created != msg.Header.Created ||
		!reflect.DeepEqual(decoded, proof) {
		return Capture{}, nil, "", errors.New("capture round-trip changed owner words or evidence")
	}
	return proof, data, "", nil
}
