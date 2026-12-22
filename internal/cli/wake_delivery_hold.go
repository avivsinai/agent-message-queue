package cli

import (
	"fmt"
	"strings"
)

// wakeDeliveryHold describes the oldest observed dialog blocking a typed
// doorbell. Age is absent when the marker has no trustworthy clock.
type wakeDeliveryHold struct {
	Transport    string `json:"transport"`
	Harness      string `json:"harness,omitempty"`
	Event        string `json:"event,omitempty"`
	Kind         string `json:"kind"`
	Tool         string `json:"tool,omitempty"`
	Source       string `json:"source"`
	AgentID      string `json:"agent_id,omitempty"`
	OpenedAt     string `json:"opened_at,omitempty"`
	AgeSeconds   *int64 `json:"age_seconds,omitempty"`
	Certainty    string `json:"certainty"`
	Cause        string `json:"cause"`
	Release      string `json:"release"`
	Remedy       string `json:"remedy"`
	HookDelivery string `json:"hook_delivery,omitempty"`
}

func (h wakeDeliveryHold) dialogName() string {
	name := h.Harness
	if name == "" || name == "unknown" {
		name = "harness unknown"
	}
	return strings.TrimSpace(name + " " + h.Event)
}

func (h wakeDeliveryHold) description() string {
	if h.AgeSeconds == nil {
		return h.Cause + " (age unknown)"
	}
	return fmt.Sprintf("%s (%d min)", h.Cause, *h.AgeSeconds/60)
}

type wakeHoldView uint8

const (
	wakeOwnerHoldView wakeHoldView = iota
	recipientHoldView
	senderHoldView
)

// wakeDoorbellDelivery describes pi-bridge doorbell delivery evidence for
// the seat's live bridge and unread cohort. State is "queued", "claimed",
// "turn_running", or "held". Held carries a cause and remedy, not proof of work.
type wakeDoorbellDelivery struct {
	State      string `json:"state"`
	Event      string `json:"event,omitempty"`
	AttemptID  string `json:"attempt_id,omitempty"`
	Generation string `json:"generation,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	AgeSource  string `json:"age_source,omitempty"`
	AgeSeconds *int64 `json:"age_seconds,omitempty"`
	Summary    string `json:"summary"`
	Inspect    string `json:"inspect,omitempty"`
}

func (d wakeDoorbellDelivery) description() string {
	summary := d.Summary
	if summary == "" {
		switch d.State {
		case "queued":
			summary = "queued behind current turn"
		case "claimed":
			summary = "claimed, start unobserved"
		case "turn_running":
			summary = "doorbell turn running"
		default:
			summary = d.State
		}
	}
	if d.AgeSeconds == nil {
		return summary
	}
	label := ""
	switch d.AgeSource {
	case "enqueued":
		label = "enqueued "
	case "oldest_unread":
		label = "oldest unread "
	case "started":
		label = "started "
	case "turn_updated":
		label = "last updated "
	}
	if label == "" {
		return summary
	}
	return fmt.Sprintf("%s (%s%s ago)", summary, label, formatElapsedSeconds(*d.AgeSeconds))
}

func formatElapsedSeconds(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%dh%dm", seconds/3600, (seconds%3600)/60)
}

type wakeHoldInspection struct {
	delivery *wakeDeliveryHold
	startup  *wakeStartupHoldStatus
	doorbell *wakeDoorbellDelivery
	// Startup warnings predate live channel inspection and also describe a
	// startup marker before the launch has published its wake.
	startupWarning bool
}

func (i wakeHoldInspection) senderText(handle string) (summary, warning string) {
	if i.startupWarning && i.startup != nil && i.delivery == nil {
		return i.startup.summary(handle), i.startup.senderWarning
	}
	h := i.delivery
	if h == nil {
		return "", ""
	}
	switch {
	case h.Certainty == "unconfirmed":
		summary = "Mail for " + handle + " may be held by " + h.description()
		if h.Transport == "typed_fallback" {
			summary += "; the hook channel is enabled"
		}
	case h.Transport == "typed_fallback":
		summary = handle + " has a typed fallback held by " + h.description() + "; the hook channel is enabled"
	default:
		summary = handle + " has mail waiting behind " + h.description()
	}
	if h.AgeSeconds != nil && *h.AgeSeconds >= int64(wakeDialogQuietHold.Seconds()) {
		warning = summary + ". Its owner can see how to end it: amq wake check --me " + handle
	}
	return summary, warning
}
