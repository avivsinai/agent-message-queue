package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

func (b *GhosttyBackend) addDeclaredSeat(req CreateRequest, baseline BindingRecord) (CreateResult, error) {
	if len(req.Plan.Agents) != 1 || req.PersistCandidate == nil || req.JoinProgress == nil {
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New("ghostty coder add requires one journaled seat")}
	}
	if baseline.Backend != LauncherGhostty || baseline.Resources.Version != ResourceSetVersion {
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New("invalid Ghostty add baseline")}
	}
	if err := b.validateBindingContext(baseline); err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	detect := b.Detect()
	if !detect.Available {
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New("Ghostty is unavailable")}
	}
	windowID, nonce, err := parseGhosttyWindowResource(baseline)
	if err != nil || nonce != baseline.LaunchNonce {
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New("invalid Ghostty add window")}
	}
	generation := closeGeneration(baseline)
	liveGeneration, err := b.run(context.Background(), "app-generation")
	if err := verifyCloseGeneration(generation, liveGeneration, err); err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	agent := req.Plan.Agents[0]
	terminals, err := b.windowTerminals(context.Background(), windowID)
	if err != nil {
		return CreateResult{}, err
	}
	bound := ghosttyBoundTerminals(baseline)
	for _, id := range bound {
		if !slices.Contains(terminals, id) {
			return CreateResult{}, fmt.Errorf("bound Ghostty terminal %s is absent", id)
		}
	}
	var extras []string
	for _, id := range terminals {
		if !slices.Contains(bound, id) {
			extras = append(extras, id)
		}
	}
	var delta *JoinDelta
	for i := range req.JoinDeltas {
		if req.JoinDeltas[i].Handle == agent.Handle {
			delta = &req.JoinDeltas[i]
			break
		}
	}
	if len(extras) > 1 || len(extras) == 0 && delta != nil || len(extras) == 1 && delta == nil {
		return CreateResult{}, errors.New("unclassified Ghostty add split; close only the recorded extra split, clean up the launch journal, and retry")
	}
	candidate := baseline
	candidate.Revision = agent.LaunchNonce
	candidate.Resources.Resources = slices.Clone(baseline.Resources.Resources)
	terminalID := ""
	if len(extras) == 1 {
		terminalID = extras[0]
		if delta.PaneID != terminalID || delta.WindowID != windowID {
			return CreateResult{}, errors.New("recorded Ghostty add terminal differs from the live split")
		}
		ticket, err := LoadExecutionTicket(req.Root, agent.Handle)
		if err != nil {
			return CreateResult{}, err
		}
		if ticket.State != ExecutionAcknowledged || ticket.LaunchNonce != agent.LaunchNonce {
			return CreateResult{}, errors.New("Ghostty add split has no matching dispatch acknowledgement; close the recorded split, clean up the launch journal, and retry")
		}
	} else {
		if len(bound) == 0 {
			return CreateResult{}, &DefinitePreCreateError{Err: errors.New("Ghostty add has no parent terminal")}
		}
		parent := bound[len(bound)-1]
		raw, err := b.run(context.Background(), "split", parent, req.ProjectRoot, paneSplitDirection(baseline.Placement.Effective.Layout))
		if err != nil {
			return CreateResult{}, fmt.Errorf("create Ghostty coder split: %w", err)
		}
		terminalID, err = parseGhosttyTerminalID(raw)
		if err != nil {
			return CreateResult{}, err
		}
		candidate.Resources.Resources = append(candidate.Resources.Resources, ResourceIdentity{OpaqueID: ghosttyTerminalPrefix + terminalID, Agent: agent.Handle})
		if err := candidate.Validate(); err != nil {
			return CreateResult{}, err
		}
		if err := req.JoinProgress(JoinDelta{Handle: agent.Handle, WindowID: windowID, PaneID: terminalID, SessionNonce: baseline.LaunchNonce}); err != nil {
			return CreateResult{}, err
		}
		if err := req.PersistCandidate(candidate); err != nil {
			return CreateResult{}, err
		}
		verify := b.verifyAdd
		if verify == nil {
			verify = verifyGhosttyDispatch
		}
		if err := verify(req.Root, ExecutionTicket{Handle: agent.Handle, LaunchNonce: agent.LaunchNonce, State: ExecutionPending}); err != nil {
			return CreateResult{}, err
		}
		line := agentCommand(req, agent)
		if _, err := b.run(context.Background(), "input-text", terminalID, line); err != nil {
			return CreateResult{}, fmt.Errorf("send Ghostty coder command: %w", err)
		}
		if _, err := b.run(context.Background(), "send-key-enter", terminalID); err != nil {
			return CreateResult{}, fmt.Errorf("submit Ghostty coder command: %w", err)
		}
	}
	if len(candidate.Resources.Resources) == len(baseline.Resources.Resources) {
		candidate.Resources.Resources = append(candidate.Resources.Resources, ResourceIdentity{OpaqueID: ghosttyTerminalPrefix + terminalID, Agent: agent.Handle})
	}
	if err := candidate.Validate(); err != nil {
		return CreateResult{}, err
	}
	if err := req.PersistCandidate(candidate); err != nil {
		return CreateResult{}, err
	}
	liveGeneration, err = b.run(context.Background(), "app-generation")
	if err := verifyCloseGeneration(generation, liveGeneration, err); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: detect.Profile.Identity(), Binding: candidate}, nil
}
