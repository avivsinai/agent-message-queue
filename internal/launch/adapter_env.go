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

// seatStatusEnvRules admits the common off switch for every harness whose
// automatic turn reporting is part of the seat-status rollout.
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
