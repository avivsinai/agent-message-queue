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
	argv := slices.Clone(ticket.TargetArgv)
	if len(argv) == 0 {
		return nil, fmt.Errorf("previous target command is absent")
	}
	if err := ticket.Validate(); err != nil {
		return nil, fmt.Errorf("previous execution ticket is invalid: %w", err)
	}
	prefix := terminalExecutionPrefix(argv, ticket.Wrapper)
	if prefix >= len(argv) || argv[prefix] == "" {
		return nil, fmt.Errorf("previous provider executable is not in its adapter carrier")
	}
	argv = argv[prefix:]
	conversationSelectors := map[int]string{}
	codexDynamic := map[int]DynamicArgKind{}
	for _, dynamic := range ticket.DynamicArgv {
		// DynamicArgv describes the provider's argv after terminal wrappers.
		// Its origin is ProviderExecutable within the terminal command.
		i := dynamic.Index - prefix
		if i < 0 || i >= len(argv) {
			return nil, fmt.Errorf("previous generated argument index is invalid")
		}
		if dynamic.Kind == DynamicArgCodexIdentity || dynamic.Kind == DynamicArgCodexMailboxesPath {
			codexDynamic[i] = dynamic.Kind
			continue
		}
		if dynamic.Kind != DynamicArgConversationID && dynamic.Kind != DynamicArgLaunchNonce {
			continue
		}
		if dynamic.Kind == DynamicArgLaunchNonce {
			continue
		}
		if i < 1 {
			return nil, fmt.Errorf("previous dynamic identity selector is invalid")
		}
		selectorAt := i - 1
		if ticket.Provider == CodexProvider && i == len(argv)-1 {
			// The saved ID is the positional operand of resume. Discard the
			// subcommand only after locating its identity operand.
			selectorAt = 1
		}
		conversationSelectors[selectorAt] = argv[selectorAt]
	}
	generated := func(i int) (int, bool) {
		if selector, ok := conversationSelectors[i]; ok {
			id := ticket.ConversationID
			if ticket.PreSpawnAcquire && argv[i+1] == preSpawnConversationPlaceholder {
				id = argv[i+1]
			}
			if argv[i+1] != id {
				return 0, false
			}
			if argv[i] != selector {
				return 0, false
			}
			switch ticket.Provider {
			case CodexProvider:
				if selector == "resume" && id == ticket.ConversationID {
					return 1, true
				}
			case AgyProvider:
				if selector == "--conversation" && id == ticket.ConversationID {
					return 2, true
				}
			case CursorProvider:
				if selector == "--resume" && id == ticket.ConversationID {
					return 2, true
				}
			default:
				if selector == "--session-id" || selector == "--resume" && id == ticket.ConversationID {
					return 2, true
				}
			}
			return 0, false
		}
		switch ticket.Provider {
		case ClaudeProvider:
			if argv[i] == "--name" && i+1 < len(argv) && validSessionLabel(argv[i+1]) && strings.HasSuffix(argv[i+1], "/"+ticket.Handle) {
				return 2, true
			}
			if i+1 < len(argv) && argv[i] == "-c" {
				if argv[i+1] == CodexNoUpdatePromptOverride || validGeneratedCodexNotify(argv[i+1], ticket) {
					return 2, true
				}
				switch codexDynamic[i+1] {
				case DynamicArgCodexIdentity:
					if _, ok := codexIdentitySlotKey(argv, i+1); ok {
						return 2, true
					}
				case DynamicArgCodexMailboxesPath:
					if strings.HasPrefix(argv[i+1], codexMailboxesArgPrefix) {
						return 2, true
					}
				}
			}
		}
		return 0, false
	}
	filtered := argv[:1]
	for i := 1; i < len(argv); i++ {
		if ticket.InitialInput != nil && ticket.InitialInput.ArgvIndex-prefix == i {
			continue
		}
		n, ok := generated(i)
		if !ok || n < 1 || n > 2 || i+n > len(argv) {
			filtered = append(filtered, argv[i])
			continue
		}
		i += n - 1
	}
	args, bypass, err := PartitionStaticProviderArgs(ticket.Provider, filtered[1:])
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

func modelOnlyConversationDiff(previous, current []string, provider string) error {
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
	if reflect.DeepEqual(beforeModel, afterModel) {
		return fmt.Errorf("--keep-conversation requires a model or reasoning-effort change")
	}
	return nil
}

func splitModelArgs(provider string, args []string) (model []string, static []string, ok bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--model" || arg == "--effort" && provider == AgyProvider:
			if i+1 >= len(args) || arg == "--effort" && provider != AgyProvider {
				return nil, nil, false
			}
			model = append(model, arg, args[i+1])
			i++
		case arg == "-c" && provider == CodexProvider && i+1 < len(args) && strings.HasPrefix(args[i+1], "model_reasoning_effort="):
			model = append(model, arg, args[i+1])
			i++
		default:
			static = append(static, arg)
		}
	}
	return model, static, true
}
