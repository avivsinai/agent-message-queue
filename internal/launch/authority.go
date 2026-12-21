package launch

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// AuthorityLines describes provider permissions and instruction authority that
// a seat's declaration grants. A final plan supplies the executed argv; setup
// supplies only the declared command.
func AuthorityLines(config ProjectAgentConfig, planned *AgentPlan) []string {
	provider := config.Adapter
	if resolved, err := ManagedProvider(provider); err == nil && resolved != "" {
		provider = resolved
	}
	args := config.Command
	if len(args) > 0 {
		args = args[1:]
	}
	wrapper := config.Wrapper
	reviewer := ""
	if planned != nil && ValidateInputSource(plannedInputSource(planned)) != nil {
		return []string{fmt.Sprintf("%s: input source is unknown; review the launch plan", config.Handle)}
	}
	var initial, resume *InitialInputRequest
	if planned != nil {
		args = planned.Argv
		wrapper = planned.Wrapper
		reviewer = planned.ApprovalReviewer
		initial, resume = plannedInputByKind(planned.InitialInput)
		if wrapper != nil {
			offset := len(wrapper.Args) + 1
			if len(args) >= offset {
				args = args[offset:]
			}
		}
	} else {
		initial, resume = config.InitialInput, config.ResumeInput
	}
	lines := authorityWrapperLines(config.Handle, wrapper, provider == ACPProvider)
	lines = append(lines, authorityProviderLines(config.Handle, provider, args, reviewer)...)
	lines = append(lines, authorityInputLines(config.Handle, provider, initial, resume)...)
	return lines
}

func plannedInputSource(plan *AgentPlan) InputSource {
	if plan.InitialInput != nil {
		return plan.InitialInput.Source
	}
	return InputSourceInitial
}

// plannedInputByKind converts a planned input to the initial or resume slot
// based on the Source the adapter recorded.
func plannedInputByKind(input *PlannedInitialInput) (initial, resume *InitialInputRequest) {
	if input == nil {
		return nil, nil
	}
	converted := &InitialInputRequest{Kind: input.Kind, SHA256: input.SHA256}
	if input.Source == InputSourceResume {
		return nil, converted
	}
	return converted, nil
}

// PlanAuthorityLines derives display-only authority from final plan identity.
// The renderer is fail-closed: an unidentified provider must not disappear
// from a confirmation prompt.
func PlanAuthorityLines(plan Plan) ([]string, error) {
	var lines []string
	for _, agent := range plan.Agents {
		if agent.Provider == "" {
			return nil, fmt.Errorf("authority for %s: provider identity is missing", agent.Handle)
		}
		resolved, err := ManagedProvider(agent.Provider)
		if err != nil {
			return nil, fmt.Errorf("authority for %s: %w", agent.Handle, err)
		}
		if agent.Provider != ACPProvider && resolved == "" {
			return nil, fmt.Errorf("authority for %s: unknown provider %q", agent.Handle, agent.Provider)
		}
		lines = append(lines, authorityWrapperLines(agent.Handle, agent.Wrapper, agent.Provider == ACPProvider)...)
		lines = append(lines, authorityProviderLines(agent.Handle, agent.Provider, authorityFinalArgs(agent), agent.ApprovalReviewer)...)
		if err := ValidateInputSource(plannedInputSource(&agent)); err != nil {
			lines = append(lines, fmt.Sprintf("%s: input source is unknown; review the launch plan", agent.Handle))
			continue
		}
		initial, resume := plannedInputByKind(agent.InitialInput)
		lines = append(lines, authorityInputLines(agent.Handle, agent.Provider, initial, resume)...)
	}
	return lines, nil
}

func authorityFinalArgs(agent AgentPlan) []string {
	args := agent.Argv
	if agent.Wrapper != nil {
		offset := len(agent.Wrapper.Args) + 1
		if len(args) >= offset {
			args = args[offset:]
		}
	}
	return args
}

func authorityWrapperLines(handle string, wrapper *Wrapper, acpHost bool) []string {
	if wrapper == nil || acpHost {
		return nil
	}
	if len(wrapper.Args) == 0 {
		return []string{fmt.Sprintf("%s: runs through wrapper %s", handle, authorityToken(wrapper.Executable))}
	}
	args := make([]string, len(wrapper.Args))
	for i, arg := range wrapper.Args {
		args[i] = strconv.Quote(arg)
	}
	return []string{fmt.Sprintf("%s: runs through wrapper %s with args [%s]", handle, authorityToken(wrapper.Executable), strings.Join(args, ","))}
}

var authoritySafeToken = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`).MatchString

func authorityToken(value string) string {
	if authoritySafeToken(value) {
		return value
	}
	return strconv.Quote(value)
}

func authorityProviderLines(handle, provider string, args []string, reviewer string) []string {
	var lines []string
	add := func(format string, values ...any) {
		lines = append(lines, fmt.Sprintf(handle+": "+format, values...))
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func() (string, bool) {
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch provider {
		case ClaudeProvider:
			switch arg {
			case "--dangerously-skip-permissions":
				add("disables Claude Code permission prompts (%s)", arg)
			case "--allowedTools":
				if tools, ok := value(); ok {
					add("pre-approves Claude Code tools: %s", strconv.Quote(tools))
				}
			case "--permission-mode":
				if mode, ok := value(); ok {
					switch mode {
					case "bypassPermissions":
						add("disables Claude Code permission prompts (--permission-mode bypassPermissions)")
					case "acceptEdits":
						add("auto-accepts Claude Code file edits (--permission-mode acceptEdits)")
					case "auto":
						add("lets Claude Code auto mode approve aligned actions (--permission-mode auto)")
					}
				}
			}
		case CodexProvider:
			switch arg {
			case "--dangerously-bypass-approvals-and-sandbox", "--yolo":
				add("disables Codex approval prompts and sandbox enforcement (%s)", arg)
			case "--search":
				add("enables Codex web search (--search)")
			case "--sandbox":
				if sandbox, ok := value(); ok && sandbox == "workspace-write" {
					add("grants Codex workspace write access (--sandbox workspace-write)")
				}
			case "-c":
				override, ok := value()
				if !ok {
					continue
				}
				key, configured, _ := strings.Cut(override, "=")
				switch key {
				case "approvals_reviewer":
					configured = stripOneSurroundingQuotePair(configured)
					if reviewer == "" && (configured == "auto_review" || configured == "guardian_subagent") {
						add("lets an automatic reviewer decide Codex approval requests (approvals_reviewer=%s)", configured)
					}
				case "sandbox_workspace_write.network_access":
					if configured == "true" {
						add("gives the Codex sandbox network access")
					}
				case "sandbox_workspace_write.writable_roots":
					if configured == codexMailboxesToken {
						add("adds writable folders: the seat's AMQ mailboxes")
					}
				}
			}
		case AgyProvider:
			switch arg {
			case "--dangerously-skip-permissions":
				add("disables agy permission prompts (%s)", arg)
			case "--mode":
				if mode, ok := value(); ok {
					switch mode {
					case "accept-edits":
						add("auto-accepts agy file edits (--mode accept-edits)")
					case "auto":
						add("lets agy auto mode approve actions (--mode auto)")
					}
				}
			}
		case CursorProvider:
			if arg == "--force" || arg == "--yolo" {
				add("bypasses Cursor approval checks (%s)", arg)
			}
		case GrokProvider:
			switch arg {
			case "--sandbox":
				if sandbox, ok := value(); ok && sandbox != "read-only" {
					add("sets the Grok sandbox to %s", sandbox)
				}
			case "--tools":
				if tools, ok := value(); ok {
					add("enables Grok tools: %s", strconv.Quote(tools))
				}
			}
		case PiProvider:
			if arg == "--approve" {
				add("grants Pi project-code approval (--approve)")
			}
		}
	}
	if reviewer != "" {
		add("lets an automatic reviewer decide Codex approval requests (approvals_reviewer=%s)", authorityToken(reviewer))
	}
	return lines
}

func authorityInputLines(handle, provider string, initial, resume *InitialInputRequest) []string {
	names := map[string]string{
		ClaudeProvider: "Claude Code", CodexProvider: "Codex", AgyProvider: "agy",
		CursorProvider: "Cursor", GrokProvider: "Grok", PiProvider: "Pi", ACPProvider: "ACP",
	}
	name := names[provider]
	if name == "" {
		name = provider
	}
	var lines []string
	if initial != nil {
		lines = append(lines, fmt.Sprintf("%s: supplies committed initial instructions to %s (initial_input, %s)", handle, name, initial.SHA256))
	}
	if resume != nil {
		lines = append(lines, fmt.Sprintf("%s: supplies committed resume instructions to %s (resume_input, %s)", handle, name, resume.SHA256))
	}
	return lines
}
