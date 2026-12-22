package seatstatus

import "github.com/avivsinai/agent-message-queue/internal/hookfile"

const (
	CoopHookMarker          = "AMQ_COOP_HOOK=1 "
	CodexCoopStopHookMarker = "AMQ_COOP_STOP_HOOK=1 "
)

// CodexCoopStatusHooksInstalled reports whether the two plain co-op entries
// that can report Codex turn activity exist. Approval is Codex's separate
// user decision and is not inferred here.
func CodexCoopStatusHooksInstalled(path string) (bool, error) {
	for _, spec := range []hookfile.Spec{
		{Event: "UserPromptSubmit", Marker: CoopHookMarker},
		{Event: "Stop", Marker: CodexCoopStopHookMarker},
	} {
		commands, err := hookfile.MarkedHookCommandsAt(path, spec.Event, spec.Marker)
		if err != nil || len(commands) == 0 {
			return false, err
		}
	}
	return true, nil
}
