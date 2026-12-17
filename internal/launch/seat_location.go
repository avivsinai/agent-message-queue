package launch

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// SeatLocation describes the pane verified for an agent in a managed session.
type SeatLocation struct {
	Status          string `json:"status"`
	Backend         string `json:"backend,omitempty"`
	TerminalSession string `json:"terminal_session,omitempty"`
	Tab             string `json:"tab,omitempty"`
	Pane            string `json:"pane,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// AgentTerminal names the pane that holds a seat after a launch.
type AgentTerminal struct {
	Backend string `json:"backend"`
	Tab     string `json:"tab"`
	Pane    string `json:"pane"`
}

// addAgentTerminals reads the pane of each seat from the binding that this
// launch published or attached to. A seat without one bound pane gets none.
func addAgentTerminals(root *fsq.DeliveryRoot, result *ReconcileResult) {
	switch result.Outcome {
	case OutcomeCreated, OutcomeAttached, OutcomeRecovered:
	default:
		return
	}
	binding, present, err := loadOptionalBinding(root)
	if err != nil || !present || binding.Backend != LauncherRex {
		return
	}
	window, _, err := parseRexWindowResource(binding)
	if err != nil {
		return
	}
	for i := range result.Agents {
		resource, count := findBoundResource(binding, result.Agents[i].Handle)
		block, ok := parseRexBlockResource(resource.OpaqueID)
		if count != 1 || !ok {
			continue
		}
		result.Agents[i].Terminal = &AgentTerminal{Backend: LauncherRex, Tab: "window:" + window, Pane: "block:" + block}
	}
}

// LocateSeat checks one live Rex inventory against the same binding publication
// before and after the read. A handle alone does not identify a terminal.
func LocateSeat(root *fsq.DeliveryRoot, handle string, backends map[string]Backend) SeatLocation {
	location := SeatLocation{Status: "unknown"}
	name := filepath.Join(bindingDirectory, bindingFilename)
	before, err := readBindingAt(root, name)
	if errors.Is(err, os.ErrNotExist) {
		location.Reason = "no managed launch binding"
		return location
	}
	if err != nil {
		location.Reason = err.Error()
		return location
	}
	binding := before.record
	location.Backend = binding.Backend
	if binding.Backend != LauncherRex {
		location.Reason = "seat location is unavailable for this backend"
		return location
	}
	resource, count := findBoundResource(binding, handle)
	block, ok := parseRexBlockResource(resource.OpaqueID)
	if !ok || count != 1 {
		location.Reason = "the launch binding does not identify a unique pane for this seat"
		return location
	}
	rex, err := resolveRexSeatBackend(backends)
	if err != nil {
		location.Reason = err.Error()
		return location
	}
	ctx, cancel := rex.inspectCallContext()
	defer cancel()
	inspection, inventory, err := rex.inspectInventory(ctx, binding)
	if err != nil {
		location.Reason = err.Error()
		return location
	}
	if inspection.Status != InspectPresent {
		location.Reason = inspection.Evidence
		return location
	}
	// InspectPresent verifies that every bound block is in this exact window.
	windowID, _, _ := parseRexWindowResource(binding)
	window, _ := inventory.window(windowID)
	after, err := readBindingAt(root, name)
	if err != nil || !before.same(after) || root.VerifyBase() != nil {
		location.Reason = "session or launch binding changed during inspection"
		return location
	}
	location.Status = "known"
	location.TerminalSession = "session:" + window.Session
	location.Tab = "window:" + window.ID
	location.Pane = "block:" + block
	return location
}
