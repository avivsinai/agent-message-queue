package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// exitedSeatRerunReason marks a kept seat whose agent exited: a join opens the
// new seats only, and the next launch recovers the exited ones.
const exitedSeatRerunReason = "exited_rerun_launch"

func markExitedRexSeats(request ReconcileRequest, binding BindingRecord, result *ReconcileResult) error {
	rex, ok := request.Backends[binding.Backend].(*RexBackend)
	if !ok || !request.Config.RecoverExitedSeats {
		return nil
	}
	exited, err := rex.presentSeatCandidates(request, binding)
	if err != nil {
		return err
	}
	for i := range result.Agents {
		if slices.Contains(exited, result.Agents[i].Handle) {
			result.Agents[i].Reason = exitedSeatRerunReason
		}
	}
	return nil
}

func rexJoinDelta(handle, nonce, windowID, block string) JoinDelta {
	return JoinDelta{Handle: handle, SessionNonce: nonce, WindowID: windowID, PaneID: block}
}

// rexJoinDirection keeps the shape of the layout: rows grow down, and the lead
// of a main layout keeps its row to itself.
func rexJoinDirection(binding BindingRecord, panes int) string {
	switch binding.Placement.Effective.Layout {
	case PlacementLayoutRows:
		return "vertical"
	case PlacementLayoutMain:
		if panes == 1 {
			return "vertical"
		}
	}
	return "horizontal"
}

// joinNeighbors lists the panes beside the running layout in a tab it shares.
func (b *RexBackend) joinNeighbors(ctx context.Context, binding BindingRecord) ([]string, error) {
	if !rexSharesTab(binding) {
		return nil, nil
	}
	inv, windowID, err := verifyRexSeatContext(ctx, b, binding)
	if err != nil {
		return nil, err
	}
	return rexTabNeighbors(inv, windowID, binding), nil
}

// joinBoundTab opens one pane per joining seat after the last pane of the bound
// tab. Each split runs only while the tab holds exactly the bound panes and the
// panes this join recorded, so a pane that a lost reply left behind stops the
// retry instead of being opened twice. In a tab that the layout shares, a retry
// stops at any pane that was not there before the join. A bound pane that
// closed since stays in the binding, as it would after the launch. A recorded
// pane starts its agent only once the binding names it: one that exited refuses
// the retry until it is closed, and one that closed is opened again.
func (b *RexBackend) joinBoundTab(req CreateRequest, binding BindingRecord) (CreateResult, error) {
	opened := req.JoinRetry
	// Before the first pane a failure proves that nothing changed.
	fail := func(err error) (CreateResult, error) {
		if opened {
			return CreateResult{}, err
		}
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	if err := validateCreate(req); err != nil {
		return fail(err)
	}
	amqPath, err := rexAMQPath(req.AMQPath)
	if err != nil {
		return fail(err)
	}
	req.AMQPath = amqPath
	bound, err := rexBoundBlocks(binding)
	if err != nil || len(bound) == 0 {
		return fail(errors.New("the binding names no valid rex panes"))
	}
	ctx, cancel := b.createCallContext()
	defer cancel()
	inv, windowID, err := verifyRexSeatContext(ctx, b, binding)
	if err != nil {
		return fail(err)
	}
	joined := make(map[string]string, len(req.Plan.Agents))
	for _, delta := range req.JoinDeltas {
		if inv.live([]string{delta.PaneID}) > 0 {
			joined[delta.Handle] = delta.PaneID
			bound = append(bound, delta.PaneID)
		}
	}
	var blocks []string
	for _, pane := range bound {
		if inv.live([]string{pane}) > 0 {
			blocks = append(blocks, pane)
		}
	}
	window, found := inv.layoutWindow(windowID, binding, bound...)
	if !found || len(blocks) == 0 {
		return fail(fmt.Errorf("rex tab %s of the running layout is gone; inspect amq cleanup --launch-journal --root %s --dry-run, then launch again", windowID, shellQuote(req.Root.Base())))
	}
	if !window.holdsExactly(blocks) {
		return fail(fmt.Errorf("rex tab %s does not match this layout: %s; then run amq launch again", windowID, rexTabDifference(window, blocks)))
	}
	if req.JoinRetry && rexSharesTab(binding) {
		unknown := slices.DeleteFunc(rexTabNeighbors(inv, windowID, binding), func(pane string) bool {
			return slices.Contains(bound, pane) || slices.Contains(req.JoinNeighbors, pane)
		})
		if len(unknown) > 0 {
			return fail(fmt.Errorf("an interrupted launch may have opened pane block:%s in rex tab %s; close it, or move it to another tab if it is yours, then run amq launch again", strings.Join(unknown, ", block:"), windowID))
		}
	}
	if len(joined) > 0 {
		panes, err := b.paneProcesses(ctx, inv.Instance, window.Session, blocks)
		if err != nil {
			return fail(err)
		}
		for _, agent := range req.Plan.Agents {
			if pane := joined[agent.Handle]; pane != "" && panes[pane].exited {
				return fail(fmt.Errorf("the agent for %s did not start because an earlier launch was interrupted; close pane block:%s, then run amq launch again", agent.Handle, pane))
			}
		}
	}
	for _, agent := range req.Plan.Agents {
		if joined[agent.Handle] != "" {
			continue
		}
		block, err := rexAgentBlock(req, agent)
		if err != nil {
			return fail(err)
		}
		pane, err := b.splitBoundTab(ctx, inv.Instance, window.Session, windowID, rexSharesTab(binding), blocks, "", blocks[len(blocks)-1], rexJoinDirection(binding, len(blocks)), block)
		if err != nil {
			if _, unchanged := errors.AsType[*rexNoChangeError](err); unchanged {
				return fail(err)
			}
			return CreateResult{}, fmt.Errorf("open a rex pane for %s: %w (the pane may exist); run amq launch again", agent.Handle, err)
		}
		opened = true
		if req.JoinProgress != nil {
			if err := req.JoinProgress(rexJoinDelta(agent.Handle, binding.LaunchNonce, windowID, pane)); err != nil {
				return CreateResult{}, err
			}
		}
		joined[agent.Handle] = pane
		blocks = append(blocks, pane)
	}
	candidate := binding
	candidate.Resources.Resources = slices.Clone(binding.Resources.Resources)
	at := 0
	for i, resource := range candidate.Resources.Resources {
		if resource.Agent != "" {
			at = i + 1
		}
	}
	for _, agent := range req.Plan.Agents {
		candidate.Resources.Resources = slices.Insert(candidate.Resources.Resources, at,
			ResourceIdentity{OpaqueID: rexBlockPrefix + joined[agent.Handle], Agent: agent.Handle})
		at++
	}
	if err := candidate.Validate(); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: candidate.Profile, Binding: candidate}, nil
}

// rexTabDifference says which panes to move so that window holds exactly want.
func rexTabDifference(window rexListedWindow, want []string) string {
	var steps []string
	for _, pane := range window.Blocks {
		if !slices.Contains(want, pane) {
			steps = append(steps, "close pane block:"+pane)
		}
	}
	for _, pane := range want {
		if !slices.Contains(window.Blocks, pane) {
			steps = append(steps, "move pane block:"+pane+" back")
		}
	}
	return strings.Join(steps, ", ")
}
