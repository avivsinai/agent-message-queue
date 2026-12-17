package launch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
)

func ghosttyAddRevision(planDigest, baselineGeneration string, createdAt time.Time) string {
	sum := sha256.Sum256([]byte("amq/ghostty-add-revision\x00" + planDigest + "\x00" + baselineGeneration + "\x00" + createdAt.UTC().Format(time.RFC3339Nano)))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func isGhosttyAddJournal(journal LaunchJournal, binding BindingRecord, config ProjectConfig, request ReconcileRequest) bool {
	if journal.Backend != LauncherGhostty || journal.JoinBinding != nil || journal.seatIntent() != nil ||
		binding.Backend != LauncherGhostty ||
		(journal.LaunchNonce != binding.LaunchNonce &&
			(request.HeldLease == nil || request.HeldLease.LaunchNonce() != journal.LaunchNonce)) ||
		len(journal.Plan.Agents) != 1 || len(journal.Agents) != 1 || len(journal.Conversations) != 1 || len(config.Agents) < 2 {
		return false
	}
	handle := journal.Plan.Agents[0].Handle
	if journal.Agents[0].Handle != handle || journal.Conversations[0].Handle != handle {
		return false
	}
	declared := false
	for _, agent := range config.Agents {
		declared = declared || agent.Handle == handle
	}
	if !declared {
		return false
	}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == handle && journal.LaunchNonce != binding.LaunchNonce {
			return false
		}
	}
	return true
}

func ghosttyAddPublished(journal LaunchJournal, binding BindingRecord) bool {
	if journal.Phase != JournalCreated || journal.Binding == nil || !reflect.DeepEqual(*journal.Binding, binding) ||
		journal.LaunchNonce != binding.LaunchNonce || len(journal.Plan.Agents) != 1 {
		return false
	}
	handle := journal.Plan.Agents[0].Handle
	return slices.ContainsFunc(binding.Resources.Resources, func(resource ResourceIdentity) bool {
		return resource.Agent == handle
	})
}

func (b *GhosttyBackend) addDeclaredSeat(req CreateRequest, baseline BindingRecord) (CreateResult, error) {
	if len(req.Plan.Agents) != 1 || req.PersistCandidate == nil {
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
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New("ghostty is unavailable")}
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
	if len(extras) > 1 || len(extras) == 0 && req.JoinCandidate != nil || len(extras) == 1 && req.JoinCandidate == nil {
		detail := fmt.Errorf("unclassified ghostty add split in window %s terminals %v; close only those extra splits, run amq cleanup --launch-journal --root %s, and retry", windowID, extras, req.Root.Base())
		if req.JoinCandidate == nil {
			return CreateResult{}, &DefinitePreCreateError{Err: detail}
		}
		return CreateResult{}, detail
	}
	candidate := baseline
	candidate.Revision = req.JoinRevision
	candidate.Resources.Resources = slices.Clone(baseline.Resources.Resources)
	terminalID := ""
	if len(extras) == 1 {
		terminalID = extras[0]
		candidate.Resources.Resources = append(candidate.Resources.Resources, ResourceIdentity{OpaqueID: ghosttyTerminalPrefix + terminalID, Agent: agent.Handle})
		candidate.BootID = req.JoinCandidate.BootID
		candidate.CallerContext = cloneCallerContext(req.JoinCandidate.CallerContext)
		if !reflect.DeepEqual(candidate, *req.JoinCandidate) {
			return CreateResult{}, errors.New("recorded Ghostty add terminal differs from the live split")
		}
		ticket, err := LoadExecutionTicket(req.Root, agent.Handle)
		if err != nil {
			return CreateResult{}, err
		}
		if ticket.State != ExecutionAcknowledged || ticket.LaunchNonce != agent.LaunchNonce {
			return CreateResult{}, errors.New("ghostty add split is awaiting dispatch acknowledgement; keep the split, wait for the child acknowledgement, and rerun the same coder add")
		}
	} else {
		if len(bound) == 0 {
			return CreateResult{}, &DefinitePreCreateError{Err: errors.New("ghostty add has no parent terminal")}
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
