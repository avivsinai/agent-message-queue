package launch

import "fmt"

// ValidSeatModel checks one model with the same committed-configuration rule
// its provider uses during launch. It does not probe or start the provider.
func ValidSeatModel(program, model string) error {
	var adapter HarnessAdapter
	switch program {
	case ClaudeProvider:
		adapter = NewClaudeAdapter(program)
	case CodexProvider:
		adapter = NewCodexAdapter(program)
	case AgyProvider:
		adapter = NewAgyAdapter(program)
	case PiProvider:
		adapter = NewPiAdapter(program)
	case CursorProvider:
		adapter = NewCursorAdapter(program)
	case GrokProvider:
		adapter = NewGrokAdapter(program)
	default:
		return fmt.Errorf("unsupported seat program %q", program)
	}
	if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{Args: []string{"--model", model}}); err != nil {
		return fmt.Errorf("invalid model for %s: %w", program, err)
	}
	return nil
}
