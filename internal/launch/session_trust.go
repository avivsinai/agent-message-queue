package launch

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// exact is also the subject of public Apply decisions and legacy grants.
type planTrust struct{ current, exact string }

// ReconcileDeclarationTrustDigest returns the session-scoped declaration
// subject used by ordinary launch trust. It covers fresh and resume carriers
// without treating their conversation-selector difference as a config change.
func ReconcileDeclarationTrustDigest(request ReconcileRequest, plan Plan) (string, error) {
	if request.TrustDeclaration && request.AuthorizedAMQ == nil {
		resolved, err := resolveLaunchAMQExecutable(request.AMQPath, request.ProjectRoot)
		if err != nil {
			return "", err
		}
		path, identity, err := canonicalFile(resolved)
		if err != nil {
			return "", err
		}
		request.AMQPath = resolved
		request.AuthorizedAMQ = &PreparedExecutable{Path: path, Identity: identity}
	}
	trust, err := request.planTrust(plan)
	return trust.current, err
}

func (r ReconcileRequest) planTrust(plan Plan) (planTrust, error) {
	exact, err := ExecutionTrustDigestWithAuthority(plan, r.Session, r.Root, r.TrustAuthorityDigest)
	if err != nil || !r.TrustDeclaration {
		return planTrust{exact, exact}, err
	}

	if r.AuthorizedAMQ == nil || !authorizedAMQUnchanged(r.AuthorizedAMQ, r.AMQPath) {
		return planTrust{}, fmt.Errorf("authorized AMQ executable changed")
	}
	amq := *r.AuthorizedAMQ
	amq.Identity = fsq.PersistedTreeKey(amq.Path, amq.Identity)
	declared := make(map[string]ProjectAgentConfig, len(r.Config.Agents))
	for _, seat := range r.Config.Agents {
		declared[seat.Handle] = seat
	}
	reviewers := make(map[string]string)
	for _, agent := range plan.Agents {
		if agent.ApprovalReviewer != "" {
			reviewers[agent.Handle] = agent.ApprovalReviewer
		}
		matches := func(input *InitialInputRequest) bool {
			return input != nil && agent.InitialInput != nil && input.Kind == agent.InitialInput.Kind && input.SHA256 == agent.InitialInput.SHA256
		}
		seat := declared[agent.Handle]
		if agent.InitialInput != nil && !matches(seat.InitialInput) && !matches(seat.ResumeInput) {
			return planTrust{}, fmt.Errorf("initial input differs from the declaration for %q", agent.Handle)
		}
	}
	agents := plan.staticAgents(true)
	for i := range agents {
		config, ok := declared[agents[i].Handle]
		if !ok {
			return planTrust{}, fmt.Errorf("undeclared seat %q in launch trust plan", agents[i].Handle)
		}
		agents[i].normalizeSessionCarrier(config, r.Session)
	}
	subject, err := digestCanonical(struct {
		Declaration        ProjectConfig
		AMQ                PreparedExecutable
		Version            int
		RecoverExitedSeats bool
		Agents             []staticAgentPlan
		ApprovalReviewers  map[string]string
	}{r.Config.executionDeclaration(), amq, plan.Version, plan.RecoverExitedSeats, agents, reviewers})
	if err != nil {
		return planTrust{}, err
	}
	current, err := pinnedTrustDigest(subject, r.Session, r.Root, r.TrustAuthorityDigest)
	return planTrust{current, exact}, err
}

// Only the adapter's conversation selectors vary across fresh and resume.
// Preserve the executable, wrapper, committed arguments and backend-specific
// options, in particular the Codex daemon target and embedded notify command.
func (a *staticAgentPlan) normalizeSessionCarrier(config ProjectAgentConfig, session string) {
	a.ResumePolicy = config.ResumePolicy
	if a.Execution != nil {
		a.Execution.Named = false
		a.Execution = canonicalPlanExecution(a.Execution)
	}
	argv := a.Argv
	if a.InitialInput != nil && (config.InitialInput != nil || config.ResumeInput != nil) && a.InitialInput.ArgvIndex == len(argv)-1 {
		// The declaration binds either carrier by exact digest. A fresh plan
		// omits resume input; a resume usually omits initial input.
		argv = argv[:len(argv)-1]
		a.InitialInput = nil
	}
	first := 1
	if a.Wrapper != nil {
		first += len(a.Wrapper.Args) + 1
	}
	if len(argv) > first && argv[len(argv)-1].Dynamic == DynamicArgConversationID {
		last := len(argv) - 1
		switch config.Adapter {
		case ClaudeProvider, GrokProvider:
			if last > first && (argv[last-1].Value == "--session-id" || argv[last-1].Value == "--resume") {
				argv[last-1].Value = "--session-id"
				if config.Adapter == ClaudeProvider && last >= first+3 &&
					argv[last-3].Value == "--name" && argv[last-2].Value == session+"/"+a.Handle {
					argv = append(argv[:last-3], argv[last-1:]...)
				}
			}
		case CodexProvider:
			if !a.PreSpawnAcquire && argv[first].Value == "resume" {
				argv = append(argv[:first], argv[first+1:last]...)
			}
		case harness.Agy, CursorProvider:
			// For these providers only, a fresh launch acquires the UUID
			// before executing the same argv used for a resume.
			a.PreSpawnAcquire = false
		}
	}
	a.Argv = argv
}
