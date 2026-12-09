//go:build !darwin && !linux

package cli

import (
	"errors"
	"flag"
	"os"
	"runtime"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func decorateOpsWakeLockWithWakeCheck(
	root, agent string,
	lock *opsWakeLock,
	_ wakeLockInspection,
	_ bool,
	includeV2 bool,
) {
	if !includeV2 {
		return
	}
	decision := unsupportedWakeCheckDecision(root, agent)
	lock.WakeCheckDecision = &decision
}

func runWakeCheckUnsupported(args []string) error {
	fs := flag.NewFlagSet("wake check", flag.ContinueOnError)
	common := addCommonFlags(fs)
	jsonSchema := addJSONSchemaFlag(fs)
	locateSeat := fs.Bool("locate-seat", false, "Verify the managed terminal pane for this seat using live inventory")
	sessionFlag := fs.String("session", "", "Target session under the resolved base root")
	usage := usageWithFlags(
		fs,
		"amq wake check --me <agent> [--session <name>] [options]",
		"Inspect wake start and restart capability without mutation.",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := validateJSONSchemaFlag(fs, common.JSON, *jsonSchema); err != nil {
		return err
	}
	if !common.JSON || *jsonSchema == wakeCheckSchemaV1 {
		return errors.New("amq wake is not supported on this platform (requires macOS or Linux)")
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	root, _, err := resolveMailboxRoot(common, *sessionFlag)
	if err != nil {
		return err
	}
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}
	result := renderWakeCheckV2(unsupportedWakeCheckDecision(root, me))
	if *locateSeat {
		result.SeatLocation = &wakeSeatLocation{Agent: me, Session: resolveSessionNameForDisplay(root), SeatLocation: launch.SeatLocation{Status: "unknown", Reason: "wake inspection is unsupported on this platform"}}
	}
	return writeJSON(os.Stdout, result)
}

func unsupportedWakeCheckDecision(root, agent string) wakeCheckDecision {
	reason := wakeReasonPlatformUnsupported
	detail := "amq wake is not supported on this platform"
	return wakeCheckDecision{
		Agent: agent,
		Root:  canonicalWakeRoot(root),
		Platform: wakeCheckPlatformDecision{
			OS:            runtime.GOOS,
			WakeSupported: false,
			ReasonCode:    &reason,
		},
		Start: wakeCheckStartDecision{
			Available:  false,
			Mode:       wakeInjectModeNone,
			ReasonCode: &reason,
			Detail:     &detail,
		},
		Wake: wakeCheckWakeDecision{
			Status: string(wakeLockMissing),
		},
		Image: wakeCheckImageDecision{
			Current: wakeCheckImageEvidenceDecision{
				Path:    wakeCheckOptionalString(wakeCheckActionProgram()),
				Version: wakeCheckOptionalString(cliVersion),
			},
			Status: wakeImageUnknown,
		},
		Repair: wakeCheckRepairDecision{
			ReasonCode:   &reason,
			Detail:       &detail,
			legacyReason: detail,
		},
		Reload: wakeCheckReloadDecision{
			Status:     wakeReloadUnavailable,
			ReasonCode: wakeReloadReasonPlatformUnsupported,
		},
		RestartCapability: wakeRestartUnavailable,
		Action: wakeCheckActionDecision{
			Kind:       wakeActionUnsupported,
			Actor:      wakeActionActorNone,
			ReasonCode: reason,
			Message:    detail,
		},
	}
}
