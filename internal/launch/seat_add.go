package launch

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// SeatAddRequest carries only evidence needed to select one positional coder.
type SeatAddRequest struct {
	ProjectRoot, Session, Program, Model string
	Config                               ProjectConfig
	Binding                              BindingRecord
	HasTeamRecord                        bool
	RecordedCoders                       int
	Mailboxes, Worktrees, TicketHandles  []string
	ExpectN                              int
}

// SeatAddPlan is the stable declaration for one new or incomplete coder.
type SeatAddPlan struct {
	Agent               ProjectAgentConfig
	Model               string
	ProjectRoot         string
	Config              ProjectConfig
	DeclarationPath     string
	DeclarationOriginal []byte
	DeclarationUpdated  []byte
	DeclarationMode     fs.FileMode
	DeclarationWritten  bool
	WakeOnly            bool
	PositionalN         int
}

type seatAddCandidate struct {
	agent  ProjectAgentConfig
	index  int
	n      int
	intact bool
}

// PlanSeatAdd selects a new coder or continues the one incomplete declaration.
func PlanSeatAdd(request SeatAddRequest) (SeatAddPlan, error) {
	if request.Session == "" || request.Config.DefaultSession != request.Session {
		return SeatAddPlan{}, errors.New("seat add requires DefaultSession to equal the selected session")
	}
	if request.Binding.Backend != LauncherGhostty && request.Binding.Backend != LauncherTMux {
		return SeatAddPlan{}, fmt.Errorf("seat add supports tmux and Ghostty; %q is not supported: nothing was written", request.Binding.Backend)
	}
	if request.Model == "" || strings.TrimSpace(request.Model) != request.Model || strings.ContainsRune(request.Model, 0) {
		return SeatAddPlan{}, errors.New("--model is one non-empty value without surrounding whitespace")
	}
	if request.ExpectN < 0 || request.RecordedCoders < 0 {
		return SeatAddPlan{}, errors.New("seat numbers must be positive")
	}
	occupied := map[string]bool{}
	worktreeOwners := map[string]string{}
	for _, handle := range request.Mailboxes {
		occupied[handle] = true
	}
	for _, path := range request.Worktrees {
		base := filepath.Base(filepath.Clean(path))
		occupied[base] = true
		prefix := request.Session + "-coder-"
		text := strings.TrimPrefix(base, prefix)
		n, err := strconv.Atoi(text)
		if strings.HasPrefix(base, prefix) && err == nil && n >= 1 && strconv.Itoa(n) == text {
			handle := sessionCoderHandle(request.Session, n)
			occupied[handle] = true
			worktreeOwners[handle] = base
		}
	}
	for _, handle := range request.TicketHandles {
		occupied[handle] = true
	}
	for _, resource := range request.Binding.Resources.Resources {
		if resource.Agent != "" {
			occupied[resource.Agent] = true
		}
	}
	bound := map[string]bool{}
	for _, resource := range request.Binding.Resources.Resources {
		bound[resource.Agent] = true
	}
	tickets := map[string]bool{}
	for _, handle := range request.TicketHandles {
		tickets[handle] = true
	}
	maxN := 0
	for handle := range occupied {
		if n, ok := positionalCoderNumber(request.Session, handle); ok && n > maxN {
			maxN = n
		}
	}
	var nextN int
	candidates := []seatAddCandidate{}
	incomplete := []seatAddCandidate{}
	for i, agent := range request.Config.Agents {
		n, ok := positionalCoderNumber(request.Session, agent.Handle)
		if !ok {
			continue
		}
		occupied[agent.Handle] = true
		if n > maxN {
			maxN = n
		}
		recorded := !request.HasTeamRecord || n <= request.RecordedCoders
		candidate := seatAddCandidate{agent: agent, index: i, n: n, intact: bound[agent.Handle] && tickets[agent.Handle] && recorded}
		candidates = append(candidates, candidate)
		if !candidate.intact {
			incomplete = append(incomplete, candidate)
		}
	}
	if request.HasTeamRecord {
		nextN = request.RecordedCoders + 1
	} else {
		nextN = maxN + 1
	}
	if nextN < 1 {
		return SeatAddPlan{}, errors.New("no usable coder number remains")
	}
	if len(incomplete) > 1 {
		handles := make([]string, 0, len(incomplete))
		for _, candidate := range incomplete {
			handles = append(handles, candidate.agent.Handle)
		}
		slices.Sort(handles)
		return SeatAddPlan{}, fmt.Errorf("multiple incomplete coders require inspection before add: %s", strings.Join(handles, ", "))
	}
	selectedN := nextN
	var wakeRetry *seatAddCandidate
	if len(incomplete) == 0 && request.HasTeamRecord && request.RecordedCoders > 0 &&
		request.ExpectN == request.RecordedCoders {
		for i := range candidates {
			candidate := &candidates[i]
			if candidate.n == request.RecordedCoders && candidate.intact {
				wakeRetry = candidate
				selectedN = candidate.n
				break
			}
		}
	}
	if len(incomplete) == 1 {
		selectedN = incomplete[0].n
		if request.HasTeamRecord && selectedN != request.RecordedCoders && selectedN != request.RecordedCoders+1 {
			return SeatAddPlan{}, fmt.Errorf("incomplete coder %s is not the current or next positional coder", incomplete[0].agent.Handle)
		}
	} else if request.HasTeamRecord && occupied[sessionCoderHandle(request.Session, nextN)] {
		handle := sessionCoderHandle(request.Session, nextN)
		if worktree := worktreeOwners[handle]; worktree != "" {
			return SeatAddPlan{}, fmt.Errorf("worktree %s already exists for next positional coder %s", worktree, handle)
		}
		return SeatAddPlan{}, fmt.Errorf("next positional coder %s already has state; inspect it instead of skipping its number", handle)
	}
	if request.ExpectN != 0 && request.ExpectN != selectedN {
		return SeatAddPlan{}, fmt.Errorf("--expect-n %d does not match selected coder number %d", request.ExpectN, selectedN)
	}
	if len(incomplete) == 1 || wakeRetry != nil {
		var agent ProjectAgentConfig
		label := "recorded coder"
		if wakeRetry != nil {
			agent = wakeRetry.agent
		}
		if len(incomplete) == 1 {
			agent = incomplete[0].agent
			label = "incomplete coder"
		}
		if err := validateSeatAddModel(agent, request.Program, request.Model); err != nil {
			if wakeRetry != nil {
				declaredModel := ""
				for i, argument := range agent.Command {
					if argument == "--model" && i+1 < len(agent.Command) {
						declaredModel = agent.Command[i+1]
						break
					}
				}
				return SeatAddPlan{}, fmt.Errorf("recorded coder %s declares model %s; retry with --model %s --expect-n %d, or use --expect-n %d to add a different coder: %w", agent.Handle, declaredModel, declaredModel, request.RecordedCoders, request.RecordedCoders+1, err)
			}
			return SeatAddPlan{}, fmt.Errorf("%s %s: %w", label, agent.Handle, err)
		}
		return SeatAddPlan{Agent: agent, Model: request.Model, ProjectRoot: request.ProjectRoot, Config: request.Config, WakeOnly: wakeRetry != nil, PositionalN: selectedN}, nil
	}
	agent, err := newSeatAddAgent(request, candidates, selectedN)
	if err != nil {
		return SeatAddPlan{}, err
	}
	updated := request.Config
	updated.Agents = append(slices.Clone(updated.Agents), agent)
	if err := updated.Validate(); err != nil {
		return SeatAddPlan{}, fmt.Errorf("new coder declaration is invalid: %w", err)
	}
	return SeatAddPlan{Agent: agent, Model: request.Model, ProjectRoot: request.ProjectRoot, Config: updated, PositionalN: selectedN}, nil
}

func positionalCoderNumber(session, handle string) (int, bool) {
	prefix := session + "-"
	if !strings.HasPrefix(handle, prefix) {
		return 0, false
	}
	text := strings.TrimPrefix(handle, prefix)
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || strconv.Itoa(n) != text {
		return 0, false
	}
	return n, true
}

func sessionCoderHandle(session string, n int) string {
	return session + "-" + strconv.Itoa(n)
}

func validateSeatAddModel(agent ProjectAgentConfig, program, model string) error {
	if agent.Wrapper != nil || len(agent.Env) != 0 || len(agent.Command) == 0 {
		return errors.New("only direct managed provider commands without seat-specific environment are supported")
	}
	provider, err := ManagedProvider(agent.Command[0])
	if err != nil || provider == "" || provider == ACPProvider {
		return errors.New("only direct managed provider commands are supported")
	}
	if program != "" && provider != program {
		return fmt.Errorf("provider %s does not match --program %s", provider, program)
	}
	command, err := modelDeclarationCommand(agent.Command, model)
	if err != nil {
		return err
	}
	if !slices.Equal(command, agent.Command) {
		return fmt.Errorf("declared model differs from --model %s; retry with the original model", model)
	}
	if _, err := ValidateStaticProviderInput(command[0], command[1:], agent.Env); err != nil {
		return err
	}
	return nil
}

func newSeatAddAgent(request SeatAddRequest, candidates []seatAddCandidate, n int) (ProjectAgentConfig, error) {
	var sources []ProjectAgentConfig
	providers := map[string]bool{}
	for _, candidate := range candidates {
		agent := candidate.agent
		if agent.Wrapper != nil || len(agent.Env) != 0 || len(agent.Command) == 0 {
			continue
		}
		current, err := ManagedProvider(agent.Command[0])
		if err == nil && current != "" && current != ACPProvider {
			providers[current] = true
		}
	}
	provider := request.Program
	if provider == "" && len(providers) > 1 {
		return ProjectAgentConfig{}, errors.New("sibling coders use different providers; pass --program")
	}
	if provider == "" {
		for current := range providers {
			provider = current
		}
	}
	for _, candidate := range candidates {
		agent := candidate.agent
		if agent.Wrapper != nil || len(agent.Env) != 0 || len(agent.Command) == 0 {
			continue
		}
		current, err := ManagedProvider(agent.Command[0])
		if err == nil && current == provider {
			sources = append(sources, agent)
		}
	}
	if provider == "" {
		return ProjectAgentConfig{}, errors.New("--program is required when no direct managed coder exists")
	}
	if len(sources) == 0 {
		if len(candidates) != 0 {
			return ProjectAgentConfig{}, errors.New("no direct managed coder declaration is available to clone")
		}
		command := []string{provider, "--model", request.Model}
		if _, err := ValidateStaticProviderInput(command[0], command[1:], nil); err != nil {
			return ProjectAgentConfig{}, err
		}
		return ProjectAgentConfig{Handle: sessionCoderHandle(request.Session, n), Adapter: provider, Command: command,
			ResumePolicy: ResumeEnabled,
			Worktree:     &WorktreeDeclaration{Path: filepath.ToSlash(filepath.Join(".worktrees", request.Session+"-coder-"+strconv.Itoa(n)))}}, nil
	}
	source := sources[len(sources)-1]
	command, err := modelDeclarationCommand(source.Command, request.Model)
	if err != nil {
		return ProjectAgentConfig{}, err
	}
	if _, err := ValidateStaticProviderInput(command[0], command[1:], source.Env); err != nil {
		return ProjectAgentConfig{}, err
	}
	policy := source.ResumePolicy
	if policy == "" {
		policy = ResumeEnabled
	}
	agent := ProjectAgentConfig{Handle: sessionCoderHandle(request.Session, n), Adapter: source.Adapter,
		Command: command, Named: cloneBoolPointer(source.Named), ResumePolicy: policy,
		Worktree: &WorktreeDeclaration{Path: filepath.ToSlash(filepath.Join(".worktrees", request.Session+"-coder-"+strconv.Itoa(n)))}}
	if agent.Adapter == "" {
		agent.Adapter = provider
	}
	if source.Worktree != nil {
		agent.Worktree.Base = source.Worktree.Base
	}
	return agent, nil
}

func cloneBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
