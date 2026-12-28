package launch

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
)

func launchFactsForDeclaration(decl ProjectAgentConfig) *agentidentity.LaunchFacts {
	role := decl.LaunchRole
	if role == "" {
		role = decl.Role
	}
	facts := &agentidentity.LaunchFacts{Role: role}
	if decl.Wrapper == nil && decl.Adapter != ACPProvider {
		facts.Model = DeclaredModel(decl.Command)
	}
	// Omitting empty facts keeps an ordinary ticket readable by older AMQ.
	if facts.Role == "" && facts.Model == "" {
		return nil
	}
	return facts
}

// DeclaredModel returns the model that a provider command declares with
// --model, or "". It reads only the provider command from the declaration.
// Provider-added flags, wrappers, and initial input cannot supply this fact.
func DeclaredModel(command []string) string {
	model := ""
	for i := 1; i < len(command); i++ {
		if command[i] == "--" {
			break
		}
		if command[i] == "--model" {
			model = ""
			if i+1 < len(command) {
				model = command[i+1]
				i++
			}
			continue
		}
		if value, ok := strings.CutPrefix(command[i], "--model="); ok {
			model = value
		}
	}
	return model
}
