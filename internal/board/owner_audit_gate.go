package board

import (
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const OwnerAuditCooldown = 7 * 24 * time.Hour

// OwnerAuditGateDecision explains whether a manual proposal may proceed.
type OwnerAuditGateDecision struct {
	Due    bool   `json:"due"`
	Reason string `json:"reason"`
}

// OwnerAuditGate applies retention, cooldown, and open-question suppression.
// Its batch is ready only when due is true. All state comes from messages.
func (s Snapshot) OwnerAuditGate(cfg Config, now time.Time) (OwnerAuditGateDecision, OwnerAuditBatch) {
	notDue := func(reason string) (OwnerAuditGateDecision, OwnerAuditBatch) {
		return OwnerAuditGateDecision{Reason: reason}, OwnerAuditBatch{}
	}
	if !cfg.OwnerAudit.Enabled {
		return notDue("disabled")
	}
	if !s.ownerAuditHistoryComplete() {
		return notDue("history_incomplete")
	}
	openQuality := false
	openBatch := false
	latestAt := time.Time{}
	latestDeclined := false
	latestKey, latestVerdict := "", ""
	for _, ns := range s.requestNamespaces() {
		for _, ob := range ns.obligations(s, time.Time{}) {
			if ob.Owner.Handle != thread.HumanHandle || ob.Opener.Kind != "question" {
				continue
			}
			opener, found := s.ownerAuditOpener(ob)
			if found && (isOwnerAuditQuestion(opener) || isLegacyOwnerAuditQuestion(opener)) {
				// Every recognized audit question suppresses: an unanswerable one
				// must not let the gate propose again.
				batch, _ := parseOwnerAuditQuestion(opener)
				if ob.Open() {
					openBatch = true
				}
				key := ob.Key
				if latestAt.IsZero() || ob.Opener.RawTime.After(latestAt) || (ob.Opener.RawTime.Equal(latestAt) && key > latestKey) {
					latestAt = ob.Opener.RawTime
					latestKey = key
					latestDeclined = ob.ClosedBy != nil && slices.Contains(ob.ClosedBy.Labels, OwnerAuditDeclinedLabel)
					latestVerdict = s.ownerAuditReviewVerdict(batch)
				}
				continue
			}
			if ob.Open() && ownerQualityQuestion(*ob.Opener) {
				openQuality = true
			}
		}
	}
	if openQuality {
		return notDue("open_quality_question")
	}
	if openBatch {
		return notDue("open_batch")
	}
	if !latestAt.IsZero() && now.Sub(latestAt) < OwnerAuditCooldown {
		if latestDeclined {
			return notDue("declined_batch")
		}
		return notDue("cooldown")
	}
	preferred := ""
	switch latestVerdict {
	case "pass":
		preferred = "fix"
	case "fix":
		preferred = "pass"
	}
	batch, ok := s.selectOwnerAuditBatch(cfg.OwnerAudit.MaxFindings, preferred)
	if !ok {
		return notDue("no_findings")
	}
	return OwnerAuditGateDecision{Due: true, Reason: "due"}, batch
}

func (s Snapshot) ownerAuditHistoryComplete() bool {
	for _, result := range s.Input.Results {
		if result.Name == "amq-history" {
			return result.Result.Status == StatusOK && !result.Result.ReadFailed && !result.Result.Coverage.Partial()
		}
	}
	return false
}

// ownerAuditOpener resolves the copy in the session that owes the answer,
// not an obligation/thread key. A missing or duplicate local opener fails closed.
func (s Snapshot) ownerAuditOpener(ob *thread.Obligation) (Message, bool) {
	var found Message
	for _, message := range s.Messages {
		ownerCopy := message.Session == ob.Owner.Session || slices.ContainsFunc(message.Copies, func(c MessageCopy) bool { return c.Session == ob.Owner.Session })
		if message.ID != ob.Opener.ID || !ownerCopy || message.Thread != ob.Opener.Thread || message.From != ob.Opener.From {
			continue
		}
		if found.ID != "" {
			return Message{}, false
		}
		found = message
	}
	return found, found.ID != ""
}

// ownerQualityQuestion recognizes typed quality-loop markers only. Body text
// never decides whether a question belongs to the quality loop.
func ownerQualityQuestion(message thread.Entry) bool {
	if slices.Contains(message.Labels, "quality-proposal") || slices.Contains(message.Labels, "quality-loop") {
		return true
	}
	if message.Context["quality_proposal"] != nil || message.Context["quality_loop"] != nil {
		return true
	}
	return message.Context["event"] == "quality-proposal"
}
