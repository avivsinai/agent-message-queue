package launch

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// committedConversationArgs projects user-declared arguments off an old
// target carrier. The old ticket never supplies input to a new execution plan.
func committedConversationArgs(ticket ExecutionTicket) ([]string, error) {
	if err := ticket.Validate(); err != nil {
		return nil, fmt.Errorf("previous execution ticket is invalid: %w", err)
	}
	prefix := terminalExecutionPrefix(ticket.TargetArgv, ticket.Wrapper)
	if prefix >= len(ticket.TargetArgv) || ticket.TargetArgv[prefix] == "" {
		return nil, fmt.Errorf("previous provider executable is not in its adapter carrier")
	}
	argv := slices.Clone(ticket.TargetArgv[prefix:])
	drop := map[int]bool{}
	for _, dynamic := range ticket.DynamicArgv {
		i := dynamic.Index - prefix
		if i <= 0 || i >= len(argv) {
			return nil, fmt.Errorf("previous generated argument index is invalid")
		}
		switch dynamic.Kind {
		case DynamicArgLaunchNonce:
			continue
		case DynamicArgCodexIdentity:
			if argv[i-1] != "-c" {
				return nil, fmt.Errorf("invalid generated Codex identity")
			}
			if _, ok := codexIdentitySlotKey(argv, i); !ok {
				return nil, fmt.Errorf("invalid generated Codex identity")
			}
			drop[i-1], drop[i] = true, true
			continue
		case DynamicArgCodexMailboxesPath:
			// This is a declared user override resolved to a root at
			// execution. Preserve the declaration for comparison.
			continue
		case DynamicArgClaudeStartupSettings, DynamicArgPiStartupExtension:
			if i < 2 || argv[i] != StartupSignalPlaceholder {
				return nil, fmt.Errorf("invalid previous startup signal slot")
			}
			drop[i-1], drop[i] = true, true
		case DynamicArgConversationID:
			if ticket.Provider == CodexProvider {
				if argv[i] != ticket.ConversationID && !ticket.PreSpawnAcquire && (ticket.Mode != AdapterModeCapture || argv[i] != "") {
					return nil, fmt.Errorf("codex resume identity differs from saved identity")
				}
				drop[i] = true
				continue
			}
			if i < 2 || (argv[i] != ticket.ConversationID && (!ticket.PreSpawnAcquire || argv[i] != preSpawnConversationPlaceholder)) {
				return nil, fmt.Errorf("invalid previous conversation identity")
			}
			switch ticket.Provider {
			case AgyProvider:
				if argv[i-1] != "--conversation" {
					return nil, fmt.Errorf("invalid previous conversation selector")
				}
			default:
				if argv[i-1] != "--session-id" && argv[i-1] != "--resume" {
					return nil, fmt.Errorf("invalid previous conversation selector")
				}
			}
			drop[i-1], drop[i] = true, true
		}
	}
	if ticket.Provider == CodexProvider {
		if ticket.PreSpawnAcquire {
			if len(argv) < codexDaemonTemplateStart || argv[1] != "--remote" || argv[3] != "-c" ||
				argv[4] != CodexNoUpdatePromptOverride || argv[5] != "resume" || argv[6] != "-C" || argv[7] != ticket.Cwd {
				return nil, fmt.Errorf("invalid Codex daemon carrier")
			}
			for i := 1; i < codexDaemonTemplateStart; i++ {
				drop[i] = true
			}
		} else if ticket.Mode == AdapterModeCapture && ticket.ConversationID != "" {
			if len(argv) < 2 || argv[1] != "resume" {
				return nil, fmt.Errorf("invalid Codex resume selector")
			}
			drop[1] = true
		}
	}
	for i := 1; i < len(argv); i++ {
		switch ticket.Provider {
		case ClaudeProvider:
			if argv[i] == "--name" && i+1 < len(argv) && ticket.Execution != nil && ticket.Execution.Named &&
				validSessionLabel(argv[i+1]) && strings.HasSuffix(argv[i+1], "/"+ticket.Handle) {
				drop[i], drop[i+1] = true, true
			}
		case CodexProvider:
			if ticket.PreSpawnAcquire {
				continue
			}
			if i+1 < len(argv) && argv[i] == "-c" &&
				(argv[i+1] == CodexNoUpdatePromptOverride || validGeneratedCodexNotify(argv[i+1], ticket)) {
				drop[i], drop[i+1] = true, true
			}
		}
	}
	if ticket.InitialInput != nil {
		inputIdx := ticket.InitialInput.ArgvIndex - prefix
		if inputIdx != len(argv)-1 {
			return nil, fmt.Errorf("invalid prior initial-input index")
		}
		drop[inputIdx] = true
	}
	filtered := argv[:1]
	for i := 1; i < len(argv); i++ {
		if !drop[i] {
			filtered = append(filtered, argv[i])
		}
	}
	previous, err := withoutGeneratedClaudeSettings(ticket.Provider, filtered[1:])
	if err != nil {
		return nil, fmt.Errorf("classify previous declaration: %w", err)
	}
	args, bypass, err := PartitionStaticProviderArgs(ticket.Provider, previous)
	if err != nil {
		return nil, fmt.Errorf("classify previous declaration: %w", err)
	}
	return append(args, bypass...), nil
}

func validGeneratedCodexNotify(value string, ticket ExecutionTicket) bool {
	encoded, ok := strings.CutPrefix(value, "notify=")
	if !ok {
		return false
	}
	var argv []string
	return json.Unmarshal([]byte(encoded), &argv) == nil && len(argv) == 6 &&
		argv[0] != "" && argv[1] == "__codex-notify" && argv[2] == "--root" && argv[3] == ticket.SessionRoot &&
		argv[4] == "--handle" && argv[5] == ticket.Handle
}

func terminalExecutionPrefix(argv []string, wrapper *Wrapper) int {
	if wrapper == nil {
		return 0
	}
	// DynamicArgv indexes provider argv, excluding the wrapper prefix.
	return len(wrapper.Args) + 1
}

func modelOnlyConversationDiff(previous, current []string, provider string, allowDeclaredModel bool) error {
	var err error
	previous, err = withoutGeneratedClaudeSettings(provider, previous)
	if err != nil {
		return fmt.Errorf("previous declaration has invalid generated settings: %w", err)
	}
	current, err = withoutGeneratedClaudeSettings(provider, current)
	if err != nil {
		return fmt.Errorf("current declaration has invalid generated settings: %w", err)
	}
	before, beforeBypass, berr := PartitionStaticProviderArgs(provider, previous)
	after, afterBypass, aerr := PartitionStaticProviderArgs(provider, current)
	before = append(before, beforeBypass...)
	after = append(after, afterBypass...)
	if berr != nil || aerr != nil {
		return fmt.Errorf("previous or current declaration does not fit the adapter grammar")
	}
	beforeModel, beforeStatic, beforeOK := splitModelArgs(provider, before)
	afterModel, afterStatic, afterOK := splitModelArgs(provider, after)
	if !beforeOK || !afterOK || !reflect.DeepEqual(beforeStatic, afterStatic) {
		return fmt.Errorf("only --model, Codex -c model_reasoning_effort=..., or agy --effort may differ")
	}
	if !allowDeclaredModel && reflect.DeepEqual(beforeModel, afterModel) {
		return fmt.Errorf("--keep-conversation requires a model or reasoning-effort change")
	}
	return nil
}

// Execution tickets carry launch-generated Claude hooks in argv. They are not
// user declarations and must not make an otherwise unchanged plan look edited.
func withoutGeneratedClaudeSettings(provider string, args []string) ([]string, error) {
	if provider != ClaudeProvider {
		return args, nil
	}
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] != "--settings" {
			filtered = append(filtered, args[i])
			continue
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("--settings requires a value")
		}
		if err := validateClaudeSettingsArg(args[i+1]); err != nil {
			return nil, err
		}
		i++
	}
	return filtered, nil
}

func splitModelArgs(provider string, args []string) (model []string, static []string, ok bool) {
	lastModel, lastEffort, lastReasoning := "", "", ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case (arg == "--model" || arg == "--effort" && provider == AgyProvider) && i+1 < len(args):
			value := args[i+1]
			if arg == "--model" {
				lastModel = value
			} else {
				lastEffort = value
			}
			i++
		case arg == "-c" && provider == CodexProvider && i+1 < len(args) && strings.HasPrefix(args[i+1], "model_reasoning_effort="):
			lastReasoning = args[i+1]
			i++
		case arg == "--model" || arg == "--effort" && provider == AgyProvider:
			return nil, nil, false
		default:
			static = append(static, arg)
		}
	}
	if lastModel != "" {
		model = append(model, "--model", lastModel)
	}
	if lastEffort != "" {
		model = append(model, "--effort", lastEffort)
	}
	if lastReasoning != "" {
		model = append(model, "-c", lastReasoning)
	}
	return model, static, true
}
