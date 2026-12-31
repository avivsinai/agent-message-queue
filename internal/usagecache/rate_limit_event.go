package usagecache

import (
	"encoding/json"
	"math"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
)

const (
	claudeStreamSource   = "claude-stream"
	claudeStreamContract = "claude-code/rate-limit-event/v1"
)

type claudeRateLimitEventInput struct {
	Type          string `json:"type"`
	RateLimitInfo *struct {
		RateLimitType  string   `json:"rateLimitType"`
		Utilization    *float64 `json:"utilization"`
		ResetsAt       *int64   `json:"resetsAt"`
		UnifiedWindows *struct {
			FiveHour *claudeRateLimitWindowInput `json:"five_hour"`
			SevenDay *claudeRateLimitWindowInput `json:"seven_day"`
		} `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

type claudeRateLimitWindowInput struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
}

// RecordClaudeRateLimitEvent persists a stream reading for the Claude config
// home that produced it. Stream and status-line observations share one entry;
// the newer observation supplies its source and values.
func RecordClaudeRateLimitEvent(home string, data []byte) error {
	return recordClaudeRateLimitEventAt(home, data, time.Now(), "")
}

func recordClaudeRateLimitEventAt(home string, data []byte, now time.Time, root string) error {
	entry, ok := claudeRateLimitEventReading(data, now)
	if !ok {
		return nil
	}
	home, ok = canonicalClaudeRateLimitHome(home)
	if !ok {
		return nil
	}
	if root == "" {
		var err error
		root, err = amqhome.EnsureDir()
		if err != nil {
			return err
		}
	}
	// A partial event keeps the other known window. It never manufactures a
	// zero for a window absent from Claude's report.
	return recordClaudeEntry(entry, home, now, root, true)
}

func claudeRateLimitEventReading(data []byte, now time.Time) (statuslineEntry, bool) {
	var in claudeRateLimitEventInput
	if len(data) > maxClaudeStatuslineIn || json.Unmarshal(data, &in) != nil || in.Type != "rate_limit_event" || in.RateLimitInfo == nil {
		return statuslineEntry{}, false
	}
	observed := now.UTC().Truncate(time.Second)
	reference := observed.Add(-time.Nanosecond)
	entry := statuslineEntry{ObservedAt: observed, Source: claudeStreamSource}
	info := in.RateLimitInfo
	if info.UnifiedWindows != nil {
		entry.FiveHour = currentClaudeRateLimitWindow(info.UnifiedWindows.FiveHour, reference)
		entry.SevenDay = currentClaudeRateLimitWindow(info.UnifiedWindows.SevenDay, reference)
	} else {
		fallback := &claudeRateLimitWindowInput{Utilization: info.Utilization, ResetsAt: info.ResetsAt}
		switch info.RateLimitType {
		case "five_hour":
			entry.FiveHour = currentClaudeRateLimitWindow(fallback, reference)
		case "seven_day":
			entry.SevenDay = currentClaudeRateLimitWindow(fallback, reference)
		}
	}
	return entry, entry.FiveHour != nil || entry.SevenDay != nil
}

func currentClaudeRateLimitWindow(w *claudeRateLimitWindowInput, now time.Time) *statuslineWindow {
	if w == nil || w.Utilization == nil || math.IsNaN(*w.Utilization) || math.IsInf(*w.Utilization, 0) || *w.Utilization < 0 || *w.Utilization > 1 {
		return nil
	}
	out := &statuslineWindow{UsedPercent: *w.Utilization * 100}
	if w.ResetsAt != nil {
		t := statuslineTime(*w.ResetsAt)
		if t.Before(now) {
			return nil
		}
		out.ResetsAt = &t
	}
	return out
}

func canonicalClaudeRateLimitHome(home string) (string, bool) {
	if home == "" {
		return "", false
	}
	canonical, err := filepath.Abs(home)
	if err != nil {
		return "", false
	}
	canonical, err = filepath.EvalSymlinks(canonical)
	if err != nil || filepath.Clean(canonical) == string(filepath.Separator) {
		return "", false
	}
	return canonical, true
}
