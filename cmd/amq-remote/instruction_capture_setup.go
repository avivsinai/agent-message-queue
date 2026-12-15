package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

var (
	captureOwnerCandidateForSetup = captureOwnerCandidate
	captureEndpointFeatures       = ipc.EndpointFeatures
	capturePromptEndpoints        = claude.PromptEndpoints
	captureSetupGOOS              = runtime.GOOS
)

type captureBindingOutput struct {
	Harness       string `json:"harness"`
	NativeSession string `json:"native_session"`
	TargetID      string `json:"target_id"`
	Instance      string `json:"instance"`
}

func instructionCommand(args []string, probe *jsonProbe) (any, int, error) {
	if len(args) != 0 && args[0] == "capture" {
		args = args[1:]
		if len(args) != 0 && args[0] == "setup" {
			return runInstructionCaptureSetup(args[1:], probe)
		}
	}
	return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "usage: amq-remote instruction capture setup --root ROOT --seat SEAT")
}

func runInstructionCaptureSetup(args []string, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("instruction capture setup", flag.ContinueOnError)
	c := addCommon(fs, probe)
	seat := fs.String("seat", "", "owner-facing seat with a live AMQ wake owner")
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	if fs.NArg() != 0 {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "instruction capture setup takes no positional arguments")
	}
	if err := fsq.ValidateHandle(*seat); err != nil || *seat == thread.HumanHandle {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "invalid owner-facing capture seat %q", *seat)
	}
	stateDir, err := c.stateDir()
	if err != nil {
		return nil, protocol.ExitUsage, err
	}
	if captureSetupGOOS != "darwin" {
		return nil, protocol.ExitActionRequired, protocol.Refuse(protocol.CodeUnsupported, "owner capture setup is unsupported on %s; no files changed", captureSetupGOOS)
	}
	if err := ownerproof.GuardWrite(c.root, thread.HumanHandle); err != nil {
		return nil, exitcode.GetExitCode(err), err
	}
	identity, err := fsq.SnapshotDeliveryRoot(c.root)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	root, err := fsq.OpenDeliveryRoot(c.root, identity)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	defer func() { _ = root.Close() }()
	admission, err := zapgate.Admit(root.Base())
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	defer admission.Release()
	walker := route.Walker{}
	declarations := roster.For(root.Base(), walker.ClassifyRoot(root.Base()))
	if declarations.AnyPresent() {
		registration := roster.ClassifyAt(declarations, root.Base(), *seat)
		if registration.Status == roster.Unregistered {
			return nil, protocol.ExitActionRequired, protocol.Refuse(protocol.CodeUnshared, "instruction capture seat %q is not registered", *seat)
		}
	}
	cfg, err := instruction.ReadCaptureConfig(root, *seat)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	candidate, native, err := captureOwnerCandidateForSetup(root.Base(), *seat)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	settings, err := claude.TargetSettingsPath(candidate.Config)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	hookState, err := claude.PromptHookStateAt(settings)
	if err != nil {
		return nil, protocol.ExitActionRequired, fmt.Errorf("read prompt hook state: %w", err)
	}
	hookForm := ""
	if hookState != claude.HookMissing {
		hookForm, err = claude.PromptHookForm(os.Getenv("HOME"), settings)
		if err != nil {
			return nil, protocol.ExitActionRequired, fmt.Errorf("read prompt hook form: %w", err)
		}
	}
	optIn, err := claude.ReadHookOptIn(settings)
	if err != nil {
		return nil, protocol.ExitActionRequired, fmt.Errorf("read prompt hook opt-in: %w", err)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	installCommand := "CLAUDE_CONFIG_DIR=" + shQuote(filepath.Dir(settings)) + " " + shQuote(self) + " claude install-prompt-hook"

	features, endpointRunning, err := captureEndpointFeatures(stateDir)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	if endpointRunning {
		if err := requireCaptureSeat(root.Base(), features, *seat); err != nil {
			return nil, protocol.ExitActionRequired, fmt.Errorf("no files changed: %w", err)
		}
	}

	reg := ipc.RegisterRequest{Kind: candidate.Kind, Target: candidate.Target, Config: candidate.Config}
	session, err := registerTarget(stateDir, reg)
	started := false
	if isEndpointUnreachable(err) {
		if _, err = persistAdapter(stateDir, manifest.Adapter{Kind: reg.Kind, Target: reg.Target, Config: reg.Config}); err == nil {
			if err = startCaptureEndpoint(root.Base(), stateDir, *seat); err == nil {
				started = true
				session, err = awaitRegister(stateDir, reg)
			}
		}
	}
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	attachedNative, err := nativeSessionOf(stateDir, session.TargetID)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	if attachedNative != native.ID {
		return nil, protocol.ExitActionRequired, protocol.Refuse(protocol.CodeUnshared,
			"endpoint attached %s to native session %q, expected %q; capture configuration was not written", session.TargetID, attachedNative, native.ID)
	}
	// The endpoint may have restarted with a different allowlist during attach.
	// Never write capture configuration against the pre-attach answer.
	features, endpointRunning, err = captureEndpointFeatures(stateDir)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	if !endpointRunning {
		return nil, protocol.ExitActionRequired, protocol.Refuse(protocol.CodeEndpointUnreachable, "endpoint stopped after attachment; capture configuration was not written")
	}
	if err := requireCaptureSeat(root.Base(), features, *seat); err != nil {
		return nil, protocol.ExitActionRequired, fmt.Errorf("capture allowlist changed during setup; capture configuration was not written: %w", err)
	}
	instance, err := captureAttachmentInstance(stateDir, session.TargetID, native.ID)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}

	newBinding := captureBindingOutput{Harness: candidate.Kind, NativeSession: native.ID, TargetID: session.TargetID, Instance: instance}
	changed := !cfg.Enabled || cfg.Harness != newBinding.Harness || cfg.NativeSession != newBinding.NativeSession ||
		cfg.TargetID != newBinding.TargetID || cfg.Instance != newBinding.Instance
	var previous *captureBindingOutput
	if cfg.Enabled && changed {
		previous = &captureBindingOutput{Harness: cfg.Harness, NativeSession: cfg.NativeSession, TargetID: cfg.TargetID, Instance: cfg.Instance}
	}
	if changed {
		cfg.Harness, cfg.NativeSession, cfg.TargetID, cfg.Instance = newBinding.Harness, newBinding.NativeSession, newBinding.TargetID, newBinding.Instance
		cfg.Enabled = true
		if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
			return nil, protocol.ExitActionRequired, err
		}
	}
	promptRemoved := optIn.Removed(claude.HookPrompt)
	hookNote := "if this tab was started with --settings FILE, add custom_settings_group under hooks.UserPromptSubmit in FILE instead"
	if promptRemoved {
		hookNote = "the owner removed the AMQ prompt hook; automatic repair will not restore it. Use only the explicit install command. " + hookNote
	}
	return map[string]any{
		"configuration":         cfg,
		"configuration_changed": changed,
		"previous_binding":      previous,
		"attachment": map[string]any{"target_id": session.TargetID, "native_session": native.ID, "instance": instance,
			"endpoint_handle": features.EndpointHandle, "capture_seats": features.CaptureSeats},
		"endpoint": map[string]any{"started": started, "manifest": manifest.DefaultPath(stateDir), "log": filepath.Join(stateDir, "up.log")},
		"hook": map[string]any{"settings": settings, "state": hookState, "form": hookForm,
			"prompt_removed": promptRemoved, "install_command": installCommand,
			"custom_settings_group": claude.PromptHookGroup(os.Getenv("HOME"), self), "note": hookNote},
		"side_effects":          "AMQ inspect, submit, IPC, and the prompt-capture sentinel are enabled for this tab",
		"phone_binding":         false,
		"disable_command":       "amq instruction configure --root " + shQuote(root.Base()) + " --me user --seat " + shQuote(*seat) + " --disable --json",
		"permission_to_execute": "not_granted",
	}, protocol.ExitSuccess, nil
}

func captureOwnerCandidate(root, seat string) (registry.Candidate, claude.Session, error) {
	holder, ok := wakelock.ReadOwner(root, seat)
	if !ok {
		return registry.Candidate{}, claude.Session{}, fmt.Errorf("seat %s has no verified live AMQ wake owner; start it through its managed AMQ launch or coop exec so its wake lock has a live owner, then rerun setup", seat)
	}
	if state, why := launch.InspectHolder(holder); state != launch.LeaseValid {
		return registry.Candidate{}, claude.Session{}, fmt.Errorf("seat %s wake owner is not live: %s (%s)", seat, state, why)
	}
	started, err := launch.ProcessStartTime(holder)
	if err != nil {
		return registry.Candidate{}, claude.Session{}, fmt.Errorf("seat %s wake owner start time is unverified: %w", seat, err)
	}
	candidate, session, err := claude.CandidateForProcess(holder.PID, started)
	if err != nil {
		return registry.Candidate{}, claude.Session{}, fmt.Errorf("seat %s wake owner is not its live Claude tab: %w", seat, err)
	}
	return candidate, session, nil
}

func captureAttachmentInstance(stateDir, target, nativeSession string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	canonical := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	var matches []string
	for _, endpoint := range capturePromptEndpoints(home, nativeSession) {
		if canonical(endpoint.StateDir) == canonical(stateDir) && endpoint.Target == target {
			matches = append(matches, endpoint.Instance)
		}
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("want one live attachment sentinel for %s in %s; found %d; capture configuration was not written", target, stateDir, len(matches))
	}
	return matches[0], nil
}

func requireCaptureSeat(root string, features ipc.Features, seat string) error {
	if features.EndpointHandle == "" || len(features.CaptureSeats) == 0 {
		return protocol.Refuse(protocol.CodeUnsupported, "running endpoint cannot prove its capture seats; restart it with the current AMQ release and explicit --capture-seat values")
	}
	if slices.Contains(features.CaptureSeats, seat) {
		return nil
	}
	seats := append([]string(nil), features.CaptureSeats...)
	seats = append(seats, seat)
	slices.Sort(seats)
	parts := []string{"amq-remote", "up", "--root", shQuote(root), "--me", shQuote(features.EndpointHandle)}
	for _, candidate := range seats {
		parts = append(parts, "--capture-seat", shQuote(candidate))
	}
	return protocol.Refuse(protocol.CodeUnshared, "running endpoint does not allow capture seat %s. Stop its supervisor, then run: %s", seat, strings.Join(parts, " "))
}
