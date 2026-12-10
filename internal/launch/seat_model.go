package launch

import "fmt"

// ValidSeatModel checks one model with the same committed-configuration rule
// its provider uses during launch. It does not probe or start the provider.
func ValidSeatModel(program, model string) error {
	adapter, err := seatAdapter(program)
	if err != nil {
		return err
	}
	if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{Args: []string{"--model", model}}); err != nil {
		return fmt.Errorf("invalid model for %s: %w", program, err)
	}
	return nil
}

func validateSeatEffort(program, model, effort string) error {
	args, err := seatEffortArgs(program, effort)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return nil
	}
	adapter, err := seatAdapter(program)
	if err != nil {
		return err
	}
	args = append([]string{"--model", model}, args...)
	if err := ValidateCommittedConfig(adapter, CommittedConfigRequest{Args: args}); err != nil {
		return fmt.Errorf("invalid effort for %s: %w", program, err)
	}
	return nil
}

func seatEffortArgs(program, effort string) ([]string, error) {
	if effort == "" {
		return nil, nil
	}
	switch program {
	case ClaudeProvider, AgyProvider, GrokProvider:
		return []string{"--effort", effort}, nil
	case CodexProvider:
		return []string{"-c", "model_reasoning_effort=" + effort}, nil
	default:
		return nil, fmt.Errorf("seat program %q does not support consultant effort", program)
	}
}

func seatAdapter(program string) (HarnessAdapter, error) {
	switch program {
	case ClaudeProvider:
		return NewClaudeAdapter(program), nil
	case CodexProvider:
		return NewCodexAdapter(program), nil
	case AgyProvider:
		return NewAgyAdapter(program), nil
	case PiProvider:
		return NewPiAdapter(program), nil
	case CursorProvider:
		return NewCursorAdapter(program), nil
	case GrokProvider:
		return NewGrokAdapter(program), nil
	default:
		return nil, fmt.Errorf("unsupported seat program %q", program)
	}
}
