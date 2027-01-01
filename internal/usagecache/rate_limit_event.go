package usagecache

import (
	"encoding/json"
	"iter"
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

// RecordClaudeRateLimitEvent accepts a transcript only from the caller that
// resolved the session. An unbound relay supplies the home and an empty path.
func RecordClaudeRateLimitEvent(home, transcript string, data []byte) error {
	return recordClaudeRateLimitEventAt(home, transcript, data, time.Now(), "")
}

func recordClaudeRateLimitEventAt(home, transcript string, data []byte, now time.Time, root string) error {
	return recordClaudeRateLimitEvents(home, transcript, func(yield func(time.Time, []byte) bool) {
		yield(now, data)
	}, root)
}

// RecordClaudeRateLimitEvents accepts live and recovered observations from
// one print session. The caller supplies the time of each original reading.
func RecordClaudeRateLimitEvents(home, transcript string, events iter.Seq2[time.Time, []byte]) error {
	return recordClaudeRateLimitEvents(home, transcript, events, "")
}

func recordClaudeRateLimitEvents(home, transcript string, events iter.Seq2[time.Time, []byte], root string) error {
	var entries []statuslineEntry
	for at, data := range events {
		if entry, ok := claudeRateLimitEventReading(data, at); ok {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	home, ok := canonicalClaudeRateLimitHome(home)
	if !ok {
		return nil
	}
	if transcript != "" {
		path := claudeStreamTranscript(home, transcript)
		for i := range entries {
			entries[i].TranscriptPath = path
		}
	}
	if root == "" {
		var err error
		root, err = amqhome.EnsureDir()
		if err != nil {
			return err
		}
	}
	return recordClaudeEntries(home, root, entries...)
}

func claudeStreamTranscript(home, transcript string) string {
	path, err := filepath.Abs(transcript)
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != canonicalTranscriptPath(path, home) {
		return ""
	}
	return resolved
}

func claudeRateLimitEventReading(data []byte, now time.Time) (statuslineEntry, bool) {
	var in claudeRateLimitEventInput
	if len(data) > maxClaudeStatuslineIn || json.Unmarshal(data, &in) != nil || in.Type != "rate_limit_event" || in.RateLimitInfo == nil {
		return statuslineEntry{}, false
	}
	observed := now.UTC()
	reference := observed.Truncate(time.Second).Add(-time.Nanosecond)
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
