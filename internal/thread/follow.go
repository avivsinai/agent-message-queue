package thread

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// FollowState is what the retained follow records and request evidence prove.
type FollowState string

const (
	FollowFollowing  FollowState = "following"
	FollowResult     FollowState = "result"
	FollowEnded      FollowState = "ended"
	FollowCannotTell FollowState = "cannot_tell"
)

// FollowProof is the result of checking a control against its writer's sent
// folder. The zero value never proves a state.
type FollowProof uint8

const (
	// ProofUnknown means the sent folder was not read, or its copies differ.
	ProofUnknown FollowProof = iota
	// ProofOK means an exact writer-owned sent copy was checked.
	ProofOK
	// ProofRefused means the read sent folder has no such copy, or the writer
	// has no right to the record. A refused record does not exist to Follows.
	ProofRefused
)

// FollowControl is one follow, end, or agent's own-result record and its
// independently checked provenance.
type FollowControl struct {
	Entry Entry
	Proof FollowProof
}

// FollowMailbox identifies one mailbox folder in a scanned queue root.
type FollowMailbox struct {
	Session string
	Agent   string
	Dir     fsq.MailboxLeaf
}

// FollowCoverage names evidence that the scan could not read.
type FollowCoverage struct {
	Mailboxes []FollowMailbox
	Files     []string
}

// Follow is one owner's request or agent promise and its proved state.
type Follow struct {
	Record  Entry  `json:"record"`
	Session string `json:"session,omitempty"` // writer session derived from checked scan evidence
	Target  string `json:"target,omitempty"`  // current request id after valid replacements; empty for subject
	Request *Entry `json:"request,omitempty"`
	// RequestSubject, RequestBody, and RequestAgent are the immutable snapshot
	// taken when the follow was created. Live request evidence takes precedence.
	RequestSubject string      `json:"request_subject,omitempty"`
	RequestBody    string      `json:"request_body,omitempty"`
	RequestAgent   string      `json:"request_agent,omitempty"`
	State          FollowState `json:"state"`
	// Result is the closing message that came last for a request with parts.
	Result *Entry `json:"result,omitempty"`
	End    *Entry `json:"end,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type followFields struct {
	forHandle      string
	target         string
	subject        string
	requestSubject string
	requestBody    string
	requestAgent   string
	end            string
	result         string
	valid          bool
}

// Follows reduces checked follow controls against the complete request
// reduction. It has no clock and ignores Obligation.Expired: retention never
// makes a live follow disappear. Inputs may arrive in any order.
func Follows(reduction *Reduction, entries []Entry, controls map[string]FollowControl, coverage FollowCoverage) []Follow {
	byID := make(map[string]*Entry, len(entries))
	for i := range entries {
		byID[entries[i].ID] = &entries[i]
	}
	ordered := make([]FollowControl, 0, len(controls))
	for _, control := range controls {
		ordered = append(ordered, control)
	}
	slices.SortFunc(ordered, func(a, b FollowControl) int {
		switch {
		case lessEntries(&a.Entry, &b.Entry):
			return -1
		case lessEntries(&b.Entry, &a.Entry):
			return 1
		default:
			return 0
		}
	})

	ends := make(map[string][]FollowControl)
	unknownEnds := make(map[string][]FollowControl)
	results := make(map[string][]FollowControl)
	unknownResults := make(map[string][]FollowControl)
	follows := make([]Follow, 0)
	for _, control := range ordered {
		fields, present := parseFollowFields(control.Entry)
		switch {
		case fields.end != "":
			if fields.forHandle != "" || fields.target != "" || fields.subject != "" {
				continue
			}
			if control.Proof == ProofRefused || !validControlEnvelope(control.Entry) || !ownerEndEnvelope(control.Entry) {
				continue
			}
			if control.Proof != ProofOK || !fields.valid {
				unknownEnds[fields.end] = append(unknownEnds[fields.end], control)
				continue
			}
			ends[fields.end] = append(ends[fields.end], control)
		case present && fields.forHandle == HumanHandle && (fields.target != "" || fields.subject != ""):
			if control.Proof == ProofRefused || control.Entry.From == HumanHandle && fields.subject != "" {
				continue
			}
			follow := Follow{Record: control.Entry, Session: FollowWriterSentMailbox(control.Entry).Session, Target: fields.target,
				RequestSubject: fields.requestSubject, RequestBody: fields.requestBody, RequestAgent: fields.requestAgent, State: FollowFollowing}
			if control.Proof != ProofOK || !fields.valid || !validControlEnvelope(control.Entry) || control.Entry.To[0] != HumanHandle || !writerSent(control.Entry) ||
				(fields.target != "" && fields.subject != "") {
				follow.State = FollowCannotTell
				follow.Reason = "follow record or proof is not valid"
			}
			follows = append(follows, follow)
		default:
			// A result is a direct done/withdrawn reply by the promising agent.
			if control.Proof == ProofRefused || len(control.Entry.Refs) == 0 ||
				!slices.Contains(control.Entry.Labels, "done") && !slices.Contains(control.Entry.Labels, "withdrawn") {
				continue
			}
			followID := control.Entry.Refs[len(control.Entry.Refs)-1]
			if control.Proof != ProofOK || !writerSent(control.Entry) {
				unknownResults[followID] = append(unknownResults[followID], control)
				continue
			}
			results[followID] = append(results[followID], control)
		}
	}

	for i := range follows {
		resolveFollow(&follows[i], reduction, byID, ends, unknownEnds, results, unknownResults, coverage)
	}
	slices.SortFunc(follows, func(a, b Follow) int {
		switch {
		case lessEntries(&a.Record, &b.Record):
			return -1
		case lessEntries(&b.Record, &a.Record):
			return 1
		default:
			return 0
		}
	})
	return follows
}

func parseFollowFields(entry Entry) (followFields, bool) {
	raw, present := entry.Context["follow"]
	if !present {
		return followFields{}, false
	}
	fields := followFields{valid: entry.ContextError == ""}
	object, ok := raw.(map[string]any)
	if !ok {
		return fields, true
	}
	values := []struct {
		name string
		dst  *string
	}{
		{"for", &fields.forHandle}, {"target", &fields.target}, {"subject", &fields.subject},
		{"request_subject", &fields.requestSubject}, {"request_body", &fields.requestBody}, {"request_agent", &fields.requestAgent},
		{"end", &fields.end}, {"result", &fields.result},
	}
	for _, value := range values {
		rawValue, exists := object[value.name]
		if !exists {
			continue
		}
		text, ok := rawValue.(string)
		if !ok {
			fields.valid = false
			continue
		}
		*value.dst = text
	}
	if fields.subject != "" && strings.TrimSpace(fields.subject) == "" {
		fields.valid = false
	}
	return fields, true
}

func validControlEnvelope(entry Entry) bool {
	return entry.ID != "" && entry.From != "" && entry.Kind == format.KindStatus &&
		entry.Notify == format.NotifyPassive && len(entry.To) == 1 && entry.To[0] != "" &&
		slices.Contains(entry.Labels, "pinned")
}

func validEndRecipient(record, end Entry) bool {
	recipient := HumanHandle
	if fields, present := parseFollowFields(record); present && fields.subject != "" {
		recipient = record.From
	}
	return end.Thread == record.Thread && len(end.To) == 1 && end.To[0] == recipient && ownerEndSent(record, end)
}

// FollowWriterSentMailbox identifies the writer's own sent folder. Reply
// routing names the session. Without it the writer's copy and the recipient's
// copy are in one queue root, so any remaining copy names the session, also
// when the sent folder could not be read.
func FollowWriterSentMailbox(entry Entry) FollowMailbox {
	mailbox := FollowMailbox{Agent: entry.From, Dir: fsq.MailboxOutboxSent}
	_, replySession, _ := strings.Cut(entry.ReplyTo, "@")
	mailbox.Session = replySession
	for _, copy := range entry.Occurrences {
		if copy.Dir == fsq.MailboxOutboxSent && copy.Agent == entry.From && (entry.ReplyTo == "" || copy.Session == replySession) {
			mailbox.Session = copy.Session
			return mailbox
		}
	}
	if entry.ReplyTo == "" && len(entry.Occurrences) != 0 {
		mailbox.Session = entry.Occurrences[0].Session
	}
	return mailbox
}

func writerSent(entry Entry) bool {
	sender := FollowWriterSentMailbox(entry)
	return slices.ContainsFunc(entry.Occurrences, func(copy Occurrence) bool {
		return copy.Dir == fsq.MailboxOutboxSent && copy.Agent == sender.Agent && copy.Session == sender.Session
	})
}

func ownerEndEnvelope(entry Entry) bool {
	return entry.From == HumanHandle && entry.FromProject == "" && entry.ReplyProject == ""
}

func ownerEndSent(record, end Entry) bool {
	session := FollowWriterSentMailbox(record).Session
	return ownerEndEnvelope(end) && slices.ContainsFunc(end.Occurrences, func(copy Occurrence) bool {
		return copy.Dir == fsq.MailboxOutboxSent && copy.Agent == HumanHandle && copy.Session == session
	})
}

// Title is the request's own title, never the generic follow-record title.
func (f Follow) Title() string {
	if f.Target != "" {
		subject, body := f.RequestSubject, f.RequestBody
		if f.Request != nil {
			subject, body = f.Request.Subject, f.Request.Body
		}
		if title := strings.TrimSpace(subject); title != "" {
			return title
		}
		if line, _, _ := strings.Cut(strings.TrimSpace(body), "\n"); strings.TrimSpace(line) != "" {
			return strings.TrimSpace(line)
		}
		return "Request " + f.Target
	}
	return strings.TrimSpace(f.Record.Subject)
}

func resolveFollow(follow *Follow, reduction *Reduction, byID map[string]*Entry,
	ends map[string][]FollowControl, unknownEnds map[string][]FollowControl,
	results map[string][]FollowControl, unknownResults map[string][]FollowControl, coverage FollowCoverage) {
	if follow.State == FollowCannotTell {
		return
	}
	if i := slices.IndexFunc(ends[follow.Record.ID], func(control FollowControl) bool {
		return validEndRecipient(follow.Record, control.Entry)
	}); i >= 0 {
		follow.State = FollowEnded
		follow.End = entryCopy(ends[follow.Record.ID][i].Entry)
		return
	}
	if slices.ContainsFunc(unknownEnds[follow.Record.ID], func(control FollowControl) bool {
		return validEndRecipient(follow.Record, control.Entry)
	}) {
		follow.State = FollowCannotTell
		follow.Reason = "a deciding control could not be checked"
		return
	}
	fields, _ := parseFollowFields(follow.Record)
	if fields.subject != "" || follow.Target == "" {
		if slices.ContainsFunc(unknownResults[follow.Record.ID], func(control FollowControl) bool {
			return control.Entry.From == follow.Record.From && directPromiseReply(follow.Record, control.Entry)
		}) {
			follow.State = FollowCannotTell
			follow.Reason = "a deciding control could not be checked"
			return
		}
		resolveSubjectFollow(follow, reduction, results, coverage)
		return
	}
	resolveRequestFollow(follow, reduction, byID, coverage)
	if opener := byID[follow.Target]; opener != nil {
		follow.Request = entryCopy(*opener)
	}
}

func resolveSubjectFollow(follow *Follow, reduction *Reduction, results map[string][]FollowControl, coverage FollowCoverage) {
	if followCoverageGap(reduction, follow.Record, "", nil, coverage) {
		follow.State = FollowCannotTell
		follow.Reason = "promise evidence could not be read"
		return
	}
	var result *Entry
	for _, candidate := range results[follow.Record.ID] {
		if candidate.Entry.From != follow.Record.From || !writerSent(candidate.Entry) || !directPromiseReply(follow.Record, candidate.Entry) {
			continue
		}
		if result == nil || lessEntries(result, &candidate.Entry) {
			result = entryCopy(candidate.Entry)
		}
	}
	if result != nil {
		follow.State = FollowResult
		follow.Result = result
	}
}

func directPromiseReply(record, candidate Entry) bool {
	return candidate.Thread == record.Thread && len(candidate.To) == 1 && candidate.To[0] == HumanHandle &&
		len(candidate.Refs) > 0 && candidate.Refs[len(candidate.Refs)-1] == record.ID
}

func resolveRequestFollow(follow *Follow, reduction *Reduction, byID map[string]*Entry, coverage FollowCoverage) {
	seen := make(map[string]bool)
	for follow.Target != "" {
		if seen[follow.Target] {
			follow.State = FollowCannotTell
			follow.Reason = "replacement cycle"
			return
		}
		seen[follow.Target] = true
		parts := requestParts(reduction, byID, follow.Target)
		if len(parts) == 0 || slices.ContainsFunc(parts, func(part requestPart) bool { return part.opener == nil }) {
			follow.State = FollowCannotTell
			follow.Reason = "request evidence is missing"
			return
		}
		if followCoverageGap(reduction, follow.Record, follow.Target, parts, coverage) {
			follow.State = FollowCannotTell
			follow.Reason = "request evidence could not be read"
			return
		}
		replacement, conflict := requestReplacement(parts, byID)
		if conflict {
			follow.State = FollowCannotTell
			follow.Reason = "request replacements disagree"
			return
		}
		if replacement != "" {
			follow.Target = replacement
			continue
		}
		var latest *Entry
		for _, part := range parts {
			if part.opener == nil {
				follow.State = FollowCannotTell
				follow.Reason = "request opener is missing"
				return
			}
			if !part.closed {
				follow.State = FollowFollowing
				return
			}
			if part.closedBy != nil && (latest == nil || lessEntries(latest, part.closedBy)) {
				latest = part.closedBy
			}
		}
		follow.State = FollowResult
		follow.Result = latest
		return
	}
}

type requestPart struct {
	opener   *Entry
	closed   bool
	closedBy *Entry
}

func requestParts(reduction *Reduction, byID map[string]*Entry, target string) []requestPart {
	if reduction == nil {
		return nil
	}
	var parts []requestPart
	for _, list := range [][]*Obligation{reduction.Obligations, reduction.RoutedObligations} {
		for _, obligation := range list {
			if obligation != nil && obligation.Opener != nil && obligation.Opener.ID == target {
				parts = append(parts, requestPart{opener: obligation.Opener, closed: obligation.Closed, closedBy: obligation.ClosedBy})
			}
		}
	}
	for _, opener := range reduction.OutboundOpeners {
		if opener.ID == target {
			parts = append(parts, requestPart{opener: byID[target], closed: opener.Closed, closedBy: opener.ClosedBy})
		}
	}
	return parts
}

func requestReplacement(parts []requestPart, byID map[string]*Entry) (string, bool) {
	replacement := ""
	for _, part := range parts {
		if part.opener == nil || part.closedBy == nil {
			continue
		}
		next := ""
		if part.closedBy.Kind == format.KindReviewRequest && ValidSuccessor(part.opener, part.closedBy) {
			next = part.closedBy.ID
		} else if id, _ := ReplacementID(part.opener, part.closedBy); id != "" {
			if successor := byID[id]; ValidSuccessor(part.opener, successor) {
				next = id
			}
		}
		if next != "" && replacement != "" && replacement != next {
			return "", true
		}
		if next != "" {
			replacement = next
		}
	}
	return replacement, false
}

func followCoverageGap(reduction *Reduction, record Entry, target string, parts []requestPart, coverage FollowCoverage) bool {
	controlMailbox := FollowWriterSentMailbox(record)
	mailboxes := map[FollowMailbox]bool{
		controlMailbox: true,
		// The owner ends a follow in the queue root of its writer.
		{Session: controlMailbox.Session, Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}: true,
	}
	controlFiles := map[string]bool{}
	for _, copy := range record.Occurrences {
		if copy.Session == controlMailbox.Session && copy.Agent == controlMailbox.Agent && copy.Dir == fsq.MailboxOutboxSent {
			controlFiles[filepath.Clean(copy.Path)] = true
		}
	}
	ids := map[string]bool{target: target != ""}
	if target != "" {
		mailboxes[FollowMailbox{Session: "", Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}] = true
	}
	for _, part := range parts {
		if part.opener != nil {
			for _, occurrence := range part.opener.Occurrences {
				mailboxes[FollowMailbox{Session: occurrence.Session, Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}] = true
				for _, recipient := range part.opener.To {
					recipientSession := occurrence.Session
					if handle, session, routed := strings.Cut(recipient, "@"); routed {
						recipient = handle
						if session != "" {
							recipientSession = session
						}
					}
					mailboxes[FollowMailbox{Session: recipientSession, Agent: recipient, Dir: fsq.MailboxInboxNew}] = true
					mailboxes[FollowMailbox{Session: recipientSession, Agent: recipient, Dir: fsq.MailboxInboxCur}] = true
					mailboxes[FollowMailbox{Session: recipientSession, Agent: recipient, Dir: fsq.MailboxOutboxSent}] = true
				}
			}
		}
		for _, entry := range []*Entry{part.opener, part.closedBy} {
			if entry == nil {
				continue
			}
			ids[entry.ID] = true
			for _, copy := range entry.Occurrences {
				for _, dir := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
					mailboxes[FollowMailbox{Session: copy.Session, Agent: copy.Agent, Dir: dir}] = true
				}
			}
		}
	}
	if reduction != nil {
		for _, unresolved := range reduction.Unresolved {
			if ids[unresolved.ID] || ids[unresolved.MissingRef] {
				return true
			}
		}
		for _, ambiguous := range reduction.Ambiguous {
			if ids[ambiguous.ID] {
				return true
			}
		}
	}
	for _, gap := range coverage.Mailboxes {
		for mailbox := range mailboxes {
			if gap.Session == mailbox.Session && (gap.Agent == "" || gap.Agent == mailbox.Agent) && (gap.Dir == "" || gap.Dir == mailbox.Dir) {
				return true
			}
		}
	}
	for _, path := range coverage.Files {
		path = filepath.Clean(path)
		name := filepath.Base(path)
		if controlFiles[path] || target != "" && ids[strings.TrimSuffix(name, filepath.Ext(name))] {
			return true
		}
		if mailbox, ok := followCoveragePathMailbox(reduction, path); ok && mailboxes[mailbox] {
			return true
		}
	}
	return false
}

func followCoveragePathMailbox(reduction *Reduction, path string) (FollowMailbox, bool) {
	if reduction == nil {
		return FollowMailbox{}, false
	}
	for _, root := range reduction.roots {
		rel, err := filepath.Rel(root.Root, path)
		if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 5 || parts[0] != "agents" || parts[4] != filepath.Base(path) {
			continue
		}
		dir := fsq.MailboxLeaf(filepath.ToSlash(filepath.Join(parts[2], parts[3])))
		if dir != fsq.MailboxInboxNew && dir != fsq.MailboxInboxCur && dir != fsq.MailboxOutboxSent {
			continue
		}
		return FollowMailbox{Session: root.Session, Agent: parts[1], Dir: dir}, true
	}
	return FollowMailbox{}, false
}

func entryCopy(entry Entry) *Entry {
	copy := entry
	return &copy
}
