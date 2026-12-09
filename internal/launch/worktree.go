package launch

import (
	"context"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

type WorktreeDeclaration = workspace.WorktreeDeclaration
type WorktreeAction = workspace.WorktreeAction
type WorktreeFacts = workspace.WorktreeFacts
type WorktreePlan = workspace.WorktreePlan
type WorktreeError = workspace.WorktreeError

const (
	WorktreeCreate = workspace.WorktreeCreate
	WorktreeReuse  = workspace.WorktreeReuse
)

func worktreeError(code, format string, args ...any) error {
	return &WorktreeError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// applyPlanWorktrees applies only planned worktrees, before any execution
// tickets, launch journal or seat process. Calls after an earlier partial
// attempt reuse the same registered path instead of cleaning or recreating it.
func applyPlanWorktrees(ctx context.Context, projectRoot string, cfg ProjectConfig, plan *Plan) error {
	declarations := make(map[string]*WorktreeDeclaration, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		declarations[agent.Handle] = agent.Worktree
	}
	for i := range plan.Agents {
		agent := &plan.Agents[i]
		if agent.Worktree == nil {
			continue
		}
		declaration := declarations[agent.Handle]
		if declaration == nil {
			return worktreeError("worktree_state_changed", "agent %q has an unapproved worktree plan", agent.Handle)
		}
		applied, err := workspace.Verify(ctx, projectRoot, declaration, *agent.Worktree)
		if err != nil {
			return fmt.Errorf("agent %q: %w", agent.Handle, err)
		}
		agent.Worktree = cloneWorktreePlan(&applied)
	}
	return nil
}
