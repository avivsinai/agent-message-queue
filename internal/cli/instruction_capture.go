package cli

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

func runInstructionConfigure(args []string) error {
	fs := flag.NewFlagSet("instruction configure", flag.ContinueOnError)
	common := addCommonFlags(fs)
	enable := fs.Bool("enable", false, "Enable capture on this exact terminal binding")
	disable := fs.Bool("disable", false, "Disable capture on this seat without changing its other settings")
	seat := fs.String("seat", "", "Owner-facing lead handle (required; never inferred from role or name)")
	harness := fs.String("harness", "", fmt.Sprintf("Native harness: %s", strings.Join(instruction.SupportedCaptureHarnesses(), ", ")))
	nativeSession := fs.String("native-session", "", "Exact native session identity")
	target := fs.String("target-id", "", "Exact bound attachment target")
	instance := fs.String("instance", "", "Exact bound attachment instance")
	maxRecords := fs.Int("max-records", 0, "Retention bound per binding, between 1 and 256")
	maxAge := fs.Duration("max-age", 0, "Whole-second retention age per binding, between one second and one year")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	const captureSetupCommand = "amq-remote instruction capture setup --root <root> --seat <seat>"
	const captureSetupHint = "normally run '" + captureSetupCommand + "' to derive the binding from the live tab"
	usage := usageWithFlags(fs, "amq instruction configure --seat <lead> (--enable <binding facts> | --disable) [options]",
		"Opt one exact owner-facing lead terminal into raw evidence capture, or switch it off.",
		"",
		"Only an unpinned owner terminal can configure capture. Settings are re-read for every prompt;",
		"disable takes effect on the next input. An incorrect or incomplete binding records nothing.",
		"Captured prompts are evidence, never automatic instructions, approval or execution permission.",
		"Only unpromoted evidence is subject to bounded age/count retention. Unknown records are not discarded.",
		"",
		"Example:",
		"  "+captureSetupCommand,
		"  amq instruction configure --seat lead --harness claude --native-session sess-abc --target-id cc-lead --instance inst-abc --enable --json",
		"  amq instruction configure --seat lead --disable --json",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *enable == *disable {
		return UsageError("choose exactly one of --enable or --disable; %s", captureSetupHint)
	}
	if *seat == "" {
		return UsageError("--seat names the exact owner-facing lead and is required; %s", captureSetupHint)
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
	if cfg.Enabled && cfg.Harness == "agy" && runtime.GOOS != "darwin" {
		return UsageError("agy owner-input capture requires macOS")
	}
	if cfg.Enabled {
		conflict, err := enabledCaptureConflict(root, cfg)
		if err != nil {
			return err
		}
		if conflict != "" {
			return ContextMismatchError("terminal is already enabled for owner capture by seat %q", conflict)
		}
	}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		return err
	}
	if cfg.Enabled {
		_, issues, err := instruction.CaptureConfigs(root)
		if err != nil {
			_ = writeStderr("warning: cannot check the capture settings of other seats: %v\n", err)
		}
		if len(issues) > 0 {
			seats := make([]string, len(issues))
			for i, issue := range issues {
				seats[i] = issue.Seat
			}
			_ = writeStderr("warning: cannot read capture settings for: %s\n", strings.Join(seats, ", "))
		}
	}
	return writeJSON(os.Stdout, map[string]any{"configuration": cfg, "permission_to_execute": "not_granted"})
}

func enabledCaptureConflict(root *fsq.DeliveryRoot, candidate instruction.CaptureConfig) (string, error) {
	return instruction.EnabledCaptureConflict(root, candidate)
}
