package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

func ghosttyJoinDelta(handle, nonce, windowID, terminalID string) JoinDelta {
	return JoinDelta{Handle: handle, SessionNonce: nonce, WindowID: windowID, PaneID: terminalID}
}

// addDeclaredSeat opens one declared seat in the bound Ghostty window. The
// join delta is durable before dispatch, so a retry never sends a second
// command to a terminal whose child acknowledgement is unknown.
func (b *GhosttyBackend) addDeclaredSeat(req CreateRequest, baseline BindingRecord) (CreateResult, error) {
	opened := req.JoinRetry
	fail := func(err error) (CreateResult, error) {
		if opened {
			return CreateResult{}, err
		}
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	if len(req.Plan.Agents) != 1 {
		return fail(errors.New("ghostty live join requires exactly one declared seat"))
	}
	if err := validateCreate(req); err != nil {
		return fail(err)
	}
	if baseline.Backend != LauncherGhostty || baseline.Resources.Version != ResourceSetVersion {
		return fail(errors.New("invalid Ghostty join baseline"))
	}
	if err := b.validateBindingContext(baseline); err != nil {
		return fail(err)
	}
	detect := b.Detect()
	if !detect.Available {
		return fail(errors.New("ghostty is unavailable"))
	}
	windowID, nonce, err := parseGhosttyWindowResource(baseline)
	if err != nil || nonce != baseline.LaunchNonce {
		return fail(errors.New("invalid Ghostty join window"))
	}
	generation := closeGeneration(baseline)
	liveGeneration, err := b.run(context.Background(), "app-generation")
	if err := verifyCloseGeneration(generation, liveGeneration, err); err != nil {
		return fail(fmt.Errorf("%w; inspect amq cleanup --launch-journal --root %s --dry-run, then launch again", err, shellQuote(req.Root.Base())))
	}
	agent := req.Plan.Agents[0]
	terminals, err := b.windowTerminals(context.Background(), windowID)
	if err != nil {
		return fail(err)
	}
	bound := ghosttyBoundTerminals(baseline)
	if len(bound) == 0 {
		return fail(errors.New("ghostty join has no parent terminal"))
	}
	for _, id := range bound {
		if !slices.Contains(terminals, id) {
			return fail(fmt.Errorf("bound Ghostty terminal %s is absent; inspect amq cleanup --launch-journal --root %s --dry-run, then launch again", id, shellQuote(req.Root.Base())))
		}
	}
	journaled := ""
	for _, delta := range req.JoinDeltas {
		if delta.Handle == agent.Handle {
			journaled = delta.PaneID
		}
	}
	joined := ""
	var unknown []string
	for _, id := range terminals {
		if slices.Contains(bound, id) {
			continue
		}
		if id == journaled {
			joined = id
		} else {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) != 0 {
		return fail(fmt.Errorf("an interrupted launch may have opened Ghostty terminal %s; close the unclassified split, or move it to another window if it is yours, then run amq launch again", unknown[0]))
	}
	terminalID := joined
	if terminalID != "" {
		ticket, err := LoadExecutionTicket(req.Root, agent.Handle)
		if err != nil {
			return fail(err)
		}
		if ticket.State != ExecutionAcknowledged || ticket.LaunchNonce != agent.LaunchNonce {
			return fail(fmt.Errorf("the agent for %s did not start because an earlier launch was interrupted; close Ghostty terminal %s, then run amq launch again", agent.Handle, terminalID))
		}
	} else {
		if journaled != "" {
			// A missing terminal is not proof that its process exited.
			prior, err := LoadExecutionTicket(req.Root, agent.Handle)
			if err != nil {
				return fail(err)
			}
			if holder := prior.SeatExecHolder(); holder != nil {
				if state, detail := InspectHolder(*holder); state != LeaseStale {
					return fail(fmt.Errorf("seat %s lost Ghostty terminal %s but process %d is not proven gone (%s); after it exits, run amq launch again", agent.Handle, journaled, holder.PID, detail))
				}
			} else if prior.State != ExecutionPending {
				return fail(fmt.Errorf("seat %s lost Ghostty terminal %s with no holder proof for ticket state %s; %s", agent.Handle, journaled, prior.State, ghosttyRecreateWindowRemedy(req.ProjectRoot, req.Session)))
			}
			if req.JoinRearm == nil {
				return fail(fmt.Errorf("ghostty join re-arm is unavailable; %s", ghosttyRecreateWindowRemedy(req.ProjectRoot, req.Session)))
			}
			if err := req.JoinRearm(agent.Handle); err != nil {
				return fail(fmt.Errorf("%w; %s", err, ghosttyRecreateWindowRemedy(req.ProjectRoot, req.Session)))
			}
		}
		opened = true
		parent := bound[len(bound)-1]
		direction := paneSplitDirection(baseline.Placement.Effective.Layout)
		if baseline.Placement.Effective.Layout == PlacementLayoutMain && len(bound) == 1 {
			direction = "down"
		}
		raw, err := b.run(context.Background(), "split", parent, req.ProjectRoot, direction)
		if err != nil {
			return CreateResult{}, fmt.Errorf("create Ghostty split for %s: %w (the split may exist); close only an unclassified split, then run amq launch again", agent.Handle, err)
		}
		terminalID, err = parseGhosttyTerminalID(raw)
		if err != nil {
			return CreateResult{}, err
		}
		delta := ghosttyJoinDelta(agent.Handle, nonce, windowID, terminalID)
		if req.JoinProgress != nil {
			if err := req.JoinProgress(delta); err != nil {
				return CreateResult{}, err
			}
		}
		pending, err := LoadExecutionTicket(req.Root, agent.Handle)
		if err != nil {
			return CreateResult{}, err
		}
		if pending.State != ExecutionPending || pending.LaunchNonce != agent.LaunchNonce {
			return CreateResult{}, errors.New("ghostty join ticket is not pending for the journaled seat")
		}
		if _, err := b.run(context.Background(), "input-text", terminalID, agentCommand(req, agent)); err != nil {
			return CreateResult{}, fmt.Errorf("send Ghostty command for %s: %w; close Ghostty terminal %s, then run amq launch again", agent.Handle, err, terminalID)
		}
		if _, err := b.run(context.Background(), "send-key-enter", terminalID); err != nil {
			return CreateResult{}, fmt.Errorf("submit Ghostty command for %s: %w; close Ghostty terminal %s, then run amq launch again", agent.Handle, err, terminalID)
		}
	}
	candidate := baseline
	candidate.Resources.Resources = slices.Clone(baseline.Resources.Resources)
	at := 0
	for i, resource := range candidate.Resources.Resources {
		if resource.Agent != "" {
			at = i + 1
		}
	}
	candidate.Resources.Resources = slices.Insert(candidate.Resources.Resources, at,
		ResourceIdentity{OpaqueID: ghosttyTerminalPrefix + terminalID, Agent: agent.Handle})
	if err := candidate.Validate(); err != nil {
		return CreateResult{}, err
	}
	liveGeneration, err = b.run(context.Background(), "app-generation")
	if err := verifyCloseGeneration(generation, liveGeneration, err); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: detect.Profile.Identity(), Binding: candidate}, nil
}
