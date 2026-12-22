package launch

import (
	"fmt"
	"regexp"
)

type valueRule func(string) bool

var safeEnvironmentValue = regexp.MustCompile(`^[A-Za-z0-9_.@+:-]{1,128}$`).MatchString
var validPOSIXEnvironmentKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString

func commonCommittedEnvRules() map[string]valueRule {
	return map[string]valueRule{
		"COLORTERM": safeEnvironmentValue,
		"LANG":      safeEnvironmentValue,
		"LC_ALL":    safeEnvironmentValue,
		"NO_COLOR": func(value string) bool {
			return value == "1" || value == "true"
		},
		"TERM": safeEnvironmentValue,
	}
}

// SeatStatusUnsupportedError refuses a switch whose provider has no
// turn-status reporter. Accepting it would silently launch without reporting.
type SeatStatusUnsupportedError struct {
	Provider string
}

func (err *SeatStatusUnsupportedError) Error() string {
	return fmt.Sprintf("seat_status_unsupported: AMQ_SEAT_STATUS is not supported for %s", err.Provider)
}

func validateSeatStatusProvider(env map[string]string, provider string) error {
	if _, present := env["AMQ_SEAT_STATUS"]; !present {
		return nil
	}
	switch provider {
	case ClaudeProvider, PiProvider, CodexProvider:
		return nil
	default:
		return &SeatStatusUnsupportedError{Provider: provider}
	}
}

// seatStatusEnvRules admits the switch only for providers with a reporter.
func seatStatusEnvRules() map[string]valueRule {
	rules := commonCommittedEnvRules()
	rules["AMQ_SEAT_STATUS"] = oneOf("0", "1")
	return rules
}

func validateCommittedEnv(overlay map[string]string, rules map[string]valueRule) error {
	for key, value := range overlay {
		rule, ok := rules[key]
		if !ok {
			return fmt.Errorf("committed environment key %q is not allowed by adapter", key)
		}
		if !rule(value) {
			return fmt.Errorf("committed environment key %q has invalid literal value", key)
		}
	}
	return nil
}
