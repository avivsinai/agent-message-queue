package launch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Timing shared by the terminal backends. A backend's timing fields override
// these only when positive.
const (
	backendCommandTimeout = 5 * time.Second
	backendTitleTimeout   = time.Second
	backendCreateTimeout  = 30 * time.Second
	backendHealthTimeout  = 15 * time.Second
	backendHealthPoll     = 100 * time.Millisecond
)

// titleContext bounds best-effort title work by its own deadline. It ignores
// the caller's expired deadline, which required work may have spent, but it
// still follows an explicit caller cancel.
func titleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	titleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backendTitleTimeout)
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel()
		}
	})
	return titleCtx, func() { stop(); cancel() }
}

// validateCreate checks the request every backend Create needs: a pinned root,
// a valid plan whose agents share one UUID launch nonce, and existing mailboxes.
func validateCreate(req CreateRequest) error {
	if strings.TrimSpace(req.ProjectRoot) == "" || strings.TrimSpace(req.Session) == "" || req.Root == nil {
		return fmt.Errorf("project root, session, and pinned root are required")
	}
	if err := req.Plan.Validate(); err != nil {
		return err
	}
	if _, err := canonicalIdentity(req.ProjectRoot); err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}
	handles := make([]string, len(req.Plan.Agents))
	nonce := req.Plan.Agents[0].LaunchNonce
	if !validUUID(nonce) {
		return fmt.Errorf("launch nonce must be a UUID")
	}
	for i, agent := range req.Plan.Agents {
		handles[i] = agent.Handle
		if agent.LaunchNonce != nonce {
			return fmt.Errorf("agent %q has a different launch nonce", agent.Handle)
		}
	}
	return fsq.ValidateExistingMailboxLayout(req.Root, handles...)
}

// agentCommand is the shell line a backend types into an agent's terminal:
// `amq coop exec` for the agent, carrying its launch nonce.
func agentCommand(req CreateRequest, agent AgentPlan) string {
	env, argv := agentExec(req, agent)
	return commandLine(agent.Cwd, env, argv)
}

// agentExec is the environment and argv of `amq coop exec` for an agent: its
// overlay plus the launch nonce. The returned map is a copy.
func agentExec(req CreateRequest, agent AgentPlan) (map[string]string, []string) {
	amq := req.AMQPath
	if strings.TrimSpace(amq) == "" {
		amq = "amq"
	}
	env := cloneEnv(agent.EnvOverlay)
	if env == nil {
		env = make(map[string]string, 1)
	}
	env[InternalLaunchNonceEnv] = agent.LaunchNonce
	return env, coopExecArgv(amq, req.Root.Base(), agent.Handle, agent.Argv, agent.Execution)
}

// sleepContext waits for delay or until ctx ends.
func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// backendTiming holds the sleep seam and timing overrides of a backend that
// polls its terminals for health. Zero values select the shared defaults.
type backendTiming struct {
	sleep          func(context.Context, time.Duration) error
	createTimeout  time.Duration
	commandTimeout time.Duration
	healthTimeout  time.Duration
	healthPoll     time.Duration
}

func (t *backendTiming) doSleep(ctx context.Context, delay time.Duration) error {
	if t.sleep != nil {
		return t.sleep(ctx, delay)
	}
	return sleepContext(ctx, delay)
}

func (t *backendTiming) createCallContext() (context.Context, context.CancelFunc) {
	timeout := t.createTimeout
	if timeout <= 0 {
		timeout = backendCreateTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (t *backendTiming) commandCallContext() (context.Context, context.CancelFunc) {
	timeout := t.commandTimeout
	if timeout <= 0 {
		timeout = backendCommandTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

// inspectCallContext bounds one inspect or input call. It ignores the
// commandTimeout override.
func (t *backendTiming) inspectCallContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), backendCommandTimeout)
}

// healthBudget returns how long to wait for health and how often to poll.
func (t *backendTiming) healthBudget() (timeout, poll time.Duration) {
	timeout, poll = t.healthTimeout, t.healthPoll
	if timeout <= 0 {
		timeout = backendHealthTimeout
	}
	if poll <= 0 {
		poll = backendHealthPoll
	}
	return timeout, poll
}

// staggerPlacement waits the placement stagger before the agent at index; the
// first agent starts at once.
func (t *backendTiming) staggerPlacement(preview PlacementPreview, index int) error {
	delay := placementStaggerDuration(&preview.Effective)
	if delay <= 0 || index == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), delay+time.Second)
	defer cancel()
	return t.doSleep(ctx, delay)
}

// inspectBinding runs one bounded inspect. An inspect error is unknown state
// that needs action, never absence.
func inspectBinding(binding BindingRecord, inspect func(context.Context, BindingRecord) (InspectResult, error)) (InspectResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	state, err := inspect(ctx, binding)
	if err != nil {
		return InspectResult{Status: InspectUnknown, Evidence: err.Error(), ActionRequired: true}, nil
	}
	return state, nil
}

// checkBindingContext refuses a binding made by another backend, profile,
// host, or backend instance. instance returns the live instance identity, or
// "" when the backend is unreachable.
func checkBindingContext(binding BindingRecord, backend string, profile Profile, hostname func() (string, error), instance func() string, unreachable string) error {
	host, err := hostname()
	if err != nil {
		return fmt.Errorf("resolve %s host identity: %w", backend, err)
	}
	if binding.Backend != backend || binding.Profile != profile.Identity() || compareHostIdentity(binding.HostIdentity, currentHostIdentity(host)) != identityMatch {
		return fmt.Errorf("%s binding belongs to a different backend context", backend)
	}
	live := instance()
	if live == "" {
		return errors.New(unreachable)
	}
	if binding.InstanceIdentity != live {
		return fmt.Errorf("%s binding belongs to a different backend context", backend)
	}
	return nil
}

var (
	errCloseRefused     = errors.New("terminal close refused")
	errTerminalOccupied = errors.New("terminal still has a process")
)

type terminalOccupiedError struct{ terminal string }

func (e terminalOccupiedError) Error() string { return e.terminal + " still has a process" }
func (e terminalOccupiedError) Unwrap() error { return errTerminalOccupied }

// ownedTerminalClose accepts only a positively identified layout. An absent
// parent needs a backend-wide leaf check because terminals can move.
type ownedTerminalClose struct {
	vacant            *vacantClose
	checkVacant       func(context.Context, string) error
	backend, terminal string
	inspect           func(context.Context) (InspectResult, error)
	owned             []string
	closeTerminal     func(context.Context, string) error
	targetMissing     func(error) bool
	verifyAbsent      func(context.Context, []string) error
}

func (c ownedTerminalClose) run() (result CloseResult) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	result = CloseResult{Outcome: OutcomeActionRequired, NotAttempted: c.owned}
	defer func() {
		if result.Outcome == OutcomeActionRequired && len(result.Closed) > 0 {
			result.Reason += "; " + c.terminal + "s closed before it: " + strings.Join(result.Closed, ", ")
		}
	}()
	inspected, err := c.inspect(ctx)
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	if inspected.ActionRequired || (inspected.Status != InspectPresent && inspected.Status != InspectAbsent) {
		result.Reason = inspected.Evidence
		if result.Reason == "" {
			result.Reason = fmt.Sprintf("%s layout ownership is unknown (%s)", c.backend, inspected.Status)
		}
		return result
	}
	if len(c.owned) == 0 {
		result.Reason = c.backend + " binding has no terminal identities"
		return result
	}
	if inspected.Status == InspectPresent {
		pending := c.owned
		if c.vacant != nil {
			result.Absent = c.vacant.absent
			pending = slices.DeleteFunc(slices.Clone(pending), func(id string) bool { return slices.Contains(result.Absent, id) })
			result.NotAttempted = pending
			for _, id := range pending {
				if c.checkVacant == nil {
					result.Reason = c.backend + " cannot verify process vacancy through a native close; exit the terminal and retry"
					result.Refused = []string{id}
					return result
				}
				if err := c.checkVacant(ctx, id); err != nil {
					if errors.Is(err, errTerminalOccupied) && c.vacant.endsBeforeClose(id) {
						continue
					}
					result.Reason = err.Error()
					result.Refused = []string{id}
					if errors.Is(err, errTerminalOccupied) {
						result.Occupied = []string{id}
					}
					return result
				}
			}
			if c.vacant.preview {
				result.Outcome, result.Planned, result.NotAttempted = OutcomeWouldClose, pending, nil
				return result
			}
		}
		for i, id := range pending {
			if c.vacant != nil {
				if err := c.vacant.recheck(); err != nil {
					result.Reason = err.Error()
					return result
				}
			}
			result.NotAttempted = pending[i+1:]
			err := c.closeTerminal(ctx, id)
			switch {
			case err == nil:
				result.Closed = append(result.Closed, id)
			case errors.Is(err, errCloseRefused):
				result.Refused = []string{id}
				result.Reason = err.Error()
				return result
			case c.targetMissing != nil && c.targetMissing(err):
				result.Absent = append(result.Absent, id)
			default:
				result.Uncertain = []string{id}
				result.Reason = fmt.Sprintf("close %s %s %s: %v", c.backend, c.terminal, id, err)
				return result
			}
		}
	}
	if err := c.verifyAbsent(ctx, c.owned); err != nil {
		result.Reason = err.Error()
		return result
	}
	if inspected.Status == InspectAbsent {
		result.Absent = c.owned
		result.NotAttempted = nil
	}
	result.Outcome = OutcomeClosed
	if c.vacant != nil && c.vacant.preview {
		result.Outcome = OutcomeWouldClose
	}
	result.Reason = c.backend + " bound " + c.terminal + "s are absent"
	return result
}

// Keep generation evidence separate from the stable endpoint used for routing.
// Legacy layouts remain inspectable but cannot authorize a destructive close.
const closeGenerationPrefix = "launch:v1:close-generation:"

func closeGeneration(binding BindingRecord) string {
	var generation string
	for _, resource := range binding.Resources.Resources {
		if token, ok := strings.CutPrefix(resource.OpaqueID, closeGenerationPrefix); ok && resource.Agent == "" {
			if generation != "" || token == "" {
				return ""
			}
			generation = token
		}
	}
	return generation
}

// Preserve close authority through reclaim only when the original binding
// attributes these exact leaves and containers to the same handles.
func withJournalGeneration(resources []ResourceIdentity, j LaunchJournal) []ResourceIdentity {
	binding := j.Binding
	if binding == nil {
		binding = j.CandidateBinding
	}
	if binding == nil {
		return resources
	}
	var evidence []ResourceIdentity
	matched := 0
	for _, r := range binding.Resources.Resources {
		if r.Agent == "" && (strings.HasPrefix(r.OpaqueID, closeGenerationPrefix) || strings.HasPrefix(r.OpaqueID, tmuxEpochPrefix) || strings.HasPrefix(r.OpaqueID, tmuxStartPrefix)) {
			evidence = append(evidence, r)
			continue
		}
		if !slices.Contains(resources, r) {
			return resources
		}
		matched++
	}
	if matched != len(resources) {
		return resources
	}
	return append(resources, evidence...)
}

func verifyCloseGeneration(want, live string, err error) error {
	if err != nil {
		return err
	}
	if want == "" || live == "" || live != want {
		return errors.New("terminal backend process generation is missing or changed")
	}
	return nil
}

func boundAgentCount(resources []ResourceIdentity) int {
	count := 0
	for _, resource := range resources {
		if resource.Agent != "" {
			count++
		}
	}
	return count
}
