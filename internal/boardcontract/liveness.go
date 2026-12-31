package boardcontract

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// LivenessWindowFromConfig reads one board file's liveness_window key.
// Missing, unreadable, invalid, and non-positive values use the same default
// as the board's configuration loader.
func LivenessWindowFromConfig(data []byte) time.Duration {
	return livenessWindowFromConfig(data, DefaultLivenessWindow)
}

// LivenessWindowFromConfigs applies the user board file and then the project
// board file. A missing or refused project value retains the user value.
func LivenessWindowFromConfigs(userData, projectData []byte) time.Duration {
	return livenessWindowFromConfig(projectData, LivenessWindowFromConfig(userData))
}

func livenessWindowFromConfig(data []byte, fallback time.Duration) time.Duration {
	var raw struct {
		LivenessWindow *string `json:"liveness_window"`
	}
	if len(data) == 0 || json.Unmarshal(data, &raw) != nil || raw.LivenessWindow == nil {
		return fallback
	}
	window, err := ParseDuration(*raw.LivenessWindow)
	if err != nil || window <= 0 {
		return fallback
	}
	return window
}

// ParseDuration accepts a Go duration or a whole number of days ("14d").
// "0" is zero.
func ParseDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q", raw)
		}
		// Check before converting days to nanoseconds so accepted values do not wrap.
		if time.Duration(n) > time.Duration(1<<63-1)/(24*time.Hour) {
			return 0, fmt.Errorf("invalid duration %q", raw)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	if raw == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	return d, nil
}
