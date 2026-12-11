package board

import "strings"

// reviewForAudit retains only an exact reviewed event matching the question's
// task and finding metadata. A missing, duplicate or bodyless source has no
// owner-readable link. The private reference never enters batch JSON.
func (s Snapshot) reviewForAudit(batch OwnerAuditBatch) *Message {
	var match *Message
	for _, candidate := range s.Messages {
		root, rootOK := ownerAuditRootForSession(candidate, batch.Session)
		if !rootOK || root != batch.root || candidate.ID != batch.ReviewedEvent || strings.TrimSpace(candidate.Body) == "" {
			continue
		}
		event, ok := candidateOwnerAuditEvent(candidate)
		if !ok || event.task != batch.Task || !matchingAuditFindings(event.findings, batch.Findings) {
			continue
		}
		if match != nil {
			return nil
		}
		message := candidate
		message.Root, message.Session = root, batch.Session
		match = &message
	}
	return match
}

func (s Snapshot) ownerAuditReviewVerdict(batch OwnerAuditBatch) string {
	verdict := ""
	for _, candidate := range s.Messages {
		root, rootOK := ownerAuditRootForSession(candidate, batch.Session)
		if !rootOK || root != batch.root || candidate.ID != batch.ReviewedEvent {
			continue
		}
		event, ok := candidateOwnerAuditEvent(candidate)
		if !ok || event.task != batch.Task || !matchingAuditFindings(event.findings, batch.Findings) {
			continue
		}
		if verdict != "" && verdict != event.verdict {
			return ""
		}
		verdict = event.verdict
	}
	return verdict
}

func matchingAuditFindings(event, sampled []OwnerAuditBatchFinding) bool {
	for _, finding := range sampled {
		if finding.Index >= len(event) || event[finding.Index] != finding {
			return false
		}
	}
	return true
}
