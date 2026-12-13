package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func runInstructionConfigure(args []string) error {
	fs := flag.NewFlagSet("instruction configure", flag.ContinueOnError)
	common := addCommonFlags(fs)
	enable := fs.Bool("enable", false, "Enable capture on this exact terminal binding")
	disable := fs.Bool("disable", false, "Disable capture on this seat without changing its other settings")
	seat := fs.String("seat", "", "Owner-facing lead handle (required; never inferred from role or name)")
	harness := fs.String("harness", "", "Native harness: claude or pi")
	nativeSession := fs.String("native-session", "", "Exact native session identity")
	target := fs.String("target-id", "", "Exact bound attachment target")
	instance := fs.String("instance", "", "Exact bound attachment instance")
	maxRecords := fs.Int("max-records", 0, "Retention bound per binding, between 1 and 256")
	maxAge := fs.Duration("max-age", 0, "Whole-second retention age per binding, between one second and one year")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction configure --seat <lead> (--enable <binding facts> | --disable) [options]",
		"Opt one exact owner-facing lead terminal into raw evidence capture, or switch it off.",
		"",
		"Only an unpinned owner terminal can configure capture. Settings are re-read for every prompt;",
		"disable takes effect on the next input. An incorrect or incomplete binding records nothing.",
		"Captured prompts are evidence, never automatic instructions, approval or execution permission.",
		"Only unpromoted evidence is subject to bounded age/count retention. Unknown records are not discarded.",
		"",
		"Example:",
		"  amq instruction configure --seat lead --harness pi --native-session sess-abc --target-id pi:lead --instance inst-abc --enable --json",
		"  amq instruction configure --seat lead --disable --json",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *enable == *disable {
		return UsageError("choose exactly one of --enable or --disable")
	}
	if *seat == "" {
		return UsageError("--seat names the exact owner-facing lead and is required")
	}
	if *maxRecords < 0 || *maxAge < 0 {
		return UsageError("retention values must be positive")
	}
	if flagWasVisited(fs, "max-records") && (*maxRecords < 1 || *maxRecords > instruction.DefaultMaxRecords) {
		return UsageError("--max-records must be between 1 and %d", instruction.DefaultMaxRecords)
	}
	if flagWasVisited(fs, "max-age") && (*maxAge < time.Second || *maxAge > 365*24*time.Hour || *maxAge%time.Second != 0) {
		return UsageError("--max-age must be a whole number of seconds between one second and one year")
	}
	if *disable {
		for _, name := range []string{"harness", "native-session", "target-id", "instance", "max-records", "max-age"} {
			if flagWasVisited(fs, name) {
				return UsageError("--disable cannot change the terminal binding or retention (%s)", name)
			}
		}
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if err := guardOwnerProofWrite(resolveRoot(common.Root), common.Me); err != nil {
		return err
	}
	if !common.JSON {
		return UsageError("instruction configure requires --json")
	}
	rootPath, root, err := openInstructionRoot(common, "instruction configure", *sessionFlag, *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := guardOwnerProofWrite(rootPath, common.Me); err != nil {
		return err
	}
	admission, err := admitZapGate(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	declarations := roster.For(rootPath, classifyRoot(rootPath))
	if declarations.AnyPresent() {
		registration := roster.ClassifyAt(declarations, rootPath, *seat)
		if registration.Status == registrationUnregistered {
			return ContextMismatchError("instruction capture seat %q is not registered", *seat)
		}
	}
	cfg, err := instruction.ReadCaptureConfig(root, *seat)
	if err != nil {
		return err
	}
	if *enable {
		if *harness != "" {
			cfg.Harness = *harness
		}
		if *nativeSession != "" {
			cfg.NativeSession = *nativeSession
		}
		if *target != "" {
			cfg.TargetID = *target
		}
		if *instance != "" {
			cfg.Instance = *instance
		}
		if *maxRecords > 0 {
			cfg.MaxRecords = *maxRecords
		}
		if *maxAge > 0 {
			cfg.MaxAgeSeconds = int64(*maxAge / time.Second)
		}
	}
	cfg.Enabled = *enable
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		return err
	}
	return writeJSON(os.Stdout, map[string]any{"configuration": cfg, "permission_to_execute": "not_granted"})
}

// runNativeInstructionCapture is the private, structured native-callback
// receiver. It always leaves prompt routing untouched; any result is a notice
// to the native adapter, never permission for an agent to act as the owner.
func runNativeInstructionCapture(args []string, stdin io.Reader) error {
	// Claude Code capture is local to its live amq-remote endpoint. The generic
	// receiver accepts only the Pi extension protocol. A managed lead's own
	// tool shell can present the same pins; they prove seat and root, not human authorship.
	fs := flag.NewFlagSet("__instruction-capture", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq __instruction-capture < native-input.json")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	// JSON can spend six bytes on one control character. Bound framing
	// separately from the 1 MiB of decoded UTF-8 words enforced by CaptureTerminal.
	const maxNativeFrameBytes = 6*instruction.MaxPromptBytes + 64<<10
	r := io.LimitReader(stdin, maxNativeFrameBytes+1)
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(data) > maxNativeFrameBytes {
		return fmt.Errorf("native capture request exceeds its framing bound")
	}
	var wire struct {
		instruction.TerminalInput
		StubID string `json:"stub_id,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return fmt.Errorf("native input: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("native input has trailing data")
	}
	if wire.Harness != harness.Pi {
		return fmt.Errorf("unsupported native capture harness %q: Claude Code uses the in-process amq-remote prompt handler", wire.Harness)
	}
	if wire.StubID != "" {
		return writeJSON(os.Stdout, instruction.CaptureResult{Reason: "amq_granted_stub"})
	}
	if pinned := strings.TrimSpace(os.Getenv(sessionguard.PiSessionEnv)); pinned != "" && pinned != wire.NativeSession {
		return ContextMismatchError("capture native session does not match AMQ_PI_SESSION_ID")
	}
	if err := guardOwnerProofWrite(resolveRoot(common.Root), wire.Seat); err != nil {
		return err
	}
	if common.Me != "" {
		me, err := normalizeHandle(common.Me)
		if err != nil {
			return ContextMismatchError("capture harness identity is invalid: %v", err)
		}
		if me != wire.Seat {
			return ContextMismatchError("capture seat %q does not match harness identity %q", wire.Seat, me)
		}
	}
	rootPath, root, err := openInstructionRoot(common, "instruction capture", "", false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := guardOwnerProofWrite(rootPath, wire.Seat); err != nil {
		return err
	}
	admission, err := admitZapGate(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	result, err := instruction.CaptureTerminal(root, wire.TerminalInput)
	if err != nil {
		return err
	}
	return writeJSON(os.Stdout, result)
}
