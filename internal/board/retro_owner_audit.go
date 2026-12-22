package board

import (
	"cmp"
	"encoding/json"
	"io/fs"
	"os"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// OwnerAudit is one immutable finding reference and its owner disposition.
// ReasonCode is empty for a decided finding; unknown rows never contain text.
type OwnerAudit struct {
	root              string
	evidenceHash      string
	ReviewedEvent     string `json:"reviewed_event"`
	Index             int    `json:"index"`
	Disposition       string `json:"disposition,omitempty"`
	DecisionMessageID string `json:"decision_message_id,omitempty"`
	ReasonCode        string `json:"reason_code,omitempty"`
}

type ownerAuditRef struct {
	root          string
	reviewedEvent string
	index         int
}

type reviewedEventRef struct {
	root          string
	reviewedEvent string
}

type reviewedFindings struct {
	task         string
	findings     int
	evidenceHash string
	conflicted   bool
}

type ownerAuditCandidate struct {
	audit OwnerAudit
	valid bool
}

// ProjectOwnerAudits resolves owner decisions against retained reviewed
// events. Only immutable decisions in the owner's outbox/sent qualify.
func (s Snapshot) ProjectOwnerAudits() []OwnerAudit {
	origins := map[reviewedEventRef]reviewedFindings{}
	messages := make([]Message, 0, len(s.Messages))
	for _, message := range s.Messages {
		messages = append(messages, message)
	}
	slices.SortFunc(messages, func(a, b Message) int { return cmp.Compare(a.Key, b.Key) })
	for _, message := range messages {
		task, count, ok := reviewedEventFindings(message)
		if !ok {
			continue
		}
		for _, root := range ownerAuditSessionRoots(message) {
			event := reviewedEventRef{root: root, reviewedEvent: message.ID}
			origin, exists := origins[event]
			if !exists {
				origins[event] = reviewedFindings{task: task, findings: count, evidenceHash: message.EvidenceHash}
				continue
			}
			if origin.task != task {
				origin.task = ""
				origin.conflicted = true
			}
			if origin.findings != count {
				origin.conflicted = true
				origin.findings = max(origin.findings, count)
			}
			if origin.evidenceHash != message.EvidenceHash {
				origin.conflicted = true
			}
			origins[event] = origin
		}
	}

	rows := map[ownerAuditSampleRef][]ownerAuditCandidate{}
	events := make([]reviewedEventRef, 0, len(origins))
	for event := range origins {
		events = append(events, event)
	}
	slices.SortFunc(events, func(a, b reviewedEventRef) int {
		return cmp.Or(cmp.Compare(a.root, b.root), cmp.Compare(a.reviewedEvent, b.reviewedEvent))
	})
	for _, event := range events {
		origin := origins[event]
		for index := 0; index < origin.findings; index++ {
			ref := ownerAuditSampleRef{identity: ownerAuditSampleIdentity(event.root, origin.evidenceHash), reviewedEvent: event.reviewedEvent, index: index}
			audit := OwnerAudit{root: event.root, evidenceHash: origin.evidenceHash, ReviewedEvent: event.reviewedEvent, Index: index, ReasonCode: "unaudited"}
			if origin.conflicted {
				audit.ReasonCode = "conflict"
			}
			if existing, ok := rows[ref]; ok {
				current := existing[0].audit
				if origin.conflicted {
					current.ReasonCode = "conflict"
				}
				if event.root < current.root {
					current.root = event.root
				}
				existing[0].audit = current
				rows[ref] = existing
				continue
			}
			rows[ref] = []ownerAuditCandidate{{audit: audit}}
		}
	}

	readers := map[string]*fsq.DeliveryRoot{}
	defer func() {
		for _, reader := range readers {
			_ = reader.Close()
		}
	}()
	for _, message := range messages {
		if message.Kind != format.KindDecision || message.ContextError != "" || message.Context["event"] != reviewaudit.DecisionEvent {
			continue
		}
		owner := message.From == thread.HumanHandle && message.FromProject == ""
		decisionRoot := ownerAuditSessionRoot(message)
		if owner {
			proofRoot, proved := ownerDecisionProofRoot(message, readers)
			owner = proved
			if proved {
				decisionRoot = proofRoot
				if root, ok := s.answeredAuditRoot(message, proofRoot); ok {
					decisionRoot = root
				}
			}
		}
		decision, err := reviewaudit.ParseDecision(message.Context)
		if err != nil {
			for _, ref := range rawDecisionRefs(message.Context, decisionRoot) {
				reason := "missing_ref"
				if rawDecisionHasDuplicate(message.Context) {
					reason = "duplicate"
				}
				if !owner {
					reason = "not_owner"
				}
				origin := origins[reviewedEventRef{root: ref.root, reviewedEvent: ref.reviewedEvent}]
				sampleRef := ownerAuditSampleRef{identity: ownerAuditSampleIdentity(ref.root, origin.evidenceHash), reviewedEvent: ref.reviewedEvent, index: ref.index}
				candidate := ownerAuditCandidate{audit: OwnerAudit{root: ref.root, evidenceHash: origin.evidenceHash, ReviewedEvent: ref.reviewedEvent, Index: ref.index, ReasonCode: reason}}
				rows[sampleRef] = append(rows[sampleRef], candidate)
			}
			continue
		}
		for _, item := range decision.Dispositions {
			origin, ok := origins[reviewedEventRef{root: decisionRoot, reviewedEvent: decision.ReviewedEvent}]
			ref := ownerAuditSampleRef{identity: ownerAuditSampleIdentity(decisionRoot, origin.evidenceHash), reviewedEvent: decision.ReviewedEvent, index: item.Index}
			candidate := ownerAuditCandidate{audit: OwnerAudit{root: decisionRoot, ReviewedEvent: ref.reviewedEvent, Index: item.Index, Disposition: item.Disposition}, valid: owner}
			candidate.audit.DecisionMessageID = message.ID
			if ok {
				candidate.audit.evidenceHash = origin.evidenceHash
			}
			switch {
			case !owner:
				candidate.valid = false
				candidate.audit.Disposition = ""
				candidate.audit.ReasonCode = "not_owner"
				candidate.audit.DecisionMessageID = ""
			case !ok || origin.conflicted || decision.Task != origin.task || item.Index >= origin.findings:
				candidate.valid = false
				candidate.audit.Disposition = ""
				candidate.audit.ReasonCode = "missing_ref"
				candidate.audit.DecisionMessageID = ""
				if ok && origin.conflicted {
					candidate.audit.ReasonCode = "conflict"
				}
			}
			rows[ref] = append(rows[ref], candidate)
		}
	}

	audits := make([]OwnerAudit, 0, len(rows))
	for _, candidates := range rows {
		current := candidates[0].audit
		valid := []OwnerAudit{}
		unknown := ""
		for _, candidate := range candidates[1:] {
			if candidate.valid {
				valid = append(valid, candidate.audit)
				continue
			}
			if candidate.audit.ReasonCode == "not_owner" {
				unknown = "not_owner"
			} else if unknown == "" {
				unknown = candidate.audit.ReasonCode
			}
		}
		switch {
		case len(valid) == 1:
			current = valid[0]
		case len(valid) > 1:
			current.ReasonCode = "duplicate"
			for _, candidate := range valid[1:] {
				if candidate.Disposition != valid[0].Disposition {
					current.ReasonCode = "conflict"
					break
				}
			}
		case unknown != "":
			current.ReasonCode = unknown
		}
		audits = append(audits, current)
	}
	slices.SortFunc(audits, func(a, b OwnerAudit) int {
		return cmp.Or(cmp.Compare(a.ReviewedEvent, b.ReviewedEvent), cmp.Compare(a.Index, b.Index), cmp.Compare(a.root, b.root))
	})
	return audits
}

func reviewedEventFindings(message Message) (string, int, bool) {
	if message.ContextError != "" || message.Context["event"] != "reviewed" {
		return "", 0, false
	}
	task, ok := message.Context["task"].(string)
	if !ok {
		return "", 0, false
	}
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: task}); err != nil {
		return "", 0, false
	}
	findings, ok := message.Context["findings"].([]any)
	if !ok {
		return "", 0, false
	}
	for _, raw := range findings {
		if _, ok := raw.(map[string]any); !ok {
			return "", 0, false
		}
	}
	return task, len(findings), true
}

// ownerDecisionProofRoot accepts only one exact owner sent record. Inbox
// copies cannot prove ownership; answeredAuditRoot binds the review next.
func ownerDecisionProofRoot(message Message, readers map[string]*fsq.DeliveryRoot) (string, bool) {
	proofRoot := ""
	for _, sessionRoot := range ownerAuditSessionRoots(message) {
		reader, ok := readers[sessionRoot]
		if !ok && sessionRoot != "" {
			reader, _ = openVerifiedDeliveryRoot(sessionRoot)
			if reader != nil {
				readers[sessionRoot] = reader
			}
		}
		if reader == nil {
			continue
		}
		sent, err := instruction.LookupSentEntry(reader, sessionRoot, message.ID)
		boardContext, boardErr := json.Marshal(message.Context)
		sentContext, sentErr := json.Marshal(sent.Context)
		if err != nil || boardErr != nil || sentErr != nil || message.Kind != sent.Kind || message.Thread != sent.Thread || string(boardContext) != string(sentContext) {
			continue
		}
		if proofRoot != "" {
			return "", false
		}
		proofRoot = sessionRoot
	}
	return proofRoot, proofRoot != ""
}

func openVerifiedDeliveryRoot(baseRoot string) (*fsq.DeliveryRoot, error) {
	root, err := os.OpenRoot(baseRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	rootInfo, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	identity, err := fsq.SnapshotDeliveryRoot(baseRoot)
	if err != nil || !os.SameFile(rootInfo, identity.FileInfo()) {
		if err == nil {
			err = fs.ErrPermission
		}
		return nil, err
	}
	return fsq.OpenDeliveryRoot(baseRoot, identity)
}

// answeredAuditRoot joins a proved decision to the review its audit question
// bound. The lead's question must reach the owner in the proved sent root.
func (s Snapshot) answeredAuditRoot(decision Message, proofRoot string) (string, bool) {
	if len(decision.Refs) == 0 {
		return "", false
	}
	question, ok := s.Messages[decision.Namespace+"#"+decision.Refs[len(decision.Refs)-1]]
	// The proved owner record is history: never re-judge it by the live roster.
	if !ok || !isOwnerAuditQuestion(question) || question.FromProject != "" {
		return "", false
	}
	batch, _ := parseOwnerAuditQuestion(question)
	if !slices.ContainsFunc(question.Copies, func(c MessageCopy) bool {
		return c.Root == proofRoot && slices.Contains(c.Agents, thread.HumanHandle)
	}) {
		return "", false
	}
	if decision.Context["reviewed_event"] != batch.ReviewedEvent || decision.Context["task"] != batch.Task {
		return "", false
	}
	return batch.root, true
}

func rawDecisionRefs(context map[string]any, root string) []ownerAuditRef {
	reviewedEvent, _ := context["reviewed_event"].(string)
	if fsq.ValidateMessageFilename(reviewedEvent+".md") != nil {
		return nil
	}
	dispositions, _ := context["dispositions"].([]any)
	refs := []ownerAuditRef{}
	for _, raw := range dispositions {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		index, ok := item["index"].(float64)
		if reviewedEvent == "" || !ok || index < 0 || index != float64(int(index)) {
			continue
		}
		refs = append(refs, ownerAuditRef{root: root, reviewedEvent: reviewedEvent, index: int(index)})
	}
	return refs
}

func rawDecisionHasDuplicate(context map[string]any) bool {
	seen := map[ownerAuditRef]bool{}
	for _, ref := range rawDecisionRefs(context, "") {
		if seen[ref] {
			return true
		}
		seen[ref] = true
	}
	return false
}
