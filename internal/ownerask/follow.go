package ownerask

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// WithAdditionalSkipped returns the same scan with session roots whose folder
// list failed included in follow coverage. Controls are checked again because
// such a gap can be the writer's own sent folder.
func (r Result) WithAdditionalSkipped(extra []thread.Skipped) Result {
	if len(extra) == 0 {
		return r
	}
	r.Skipped = slices.Concat(r.Skipped, extra)
	r.refreshFollows()
	return r
}

// FollowResults returns the proved results that have not been ended. A
// partial or conflicting follow is never a new result.
func (r Result) FollowResults() []thread.Follow {
	return RetainedFollowResults(r.Follows, nil, r.Skipped)
}

// RetainedFollowResults reconciles each follow with its own proved state.
// Unrelated request ambiguity or an unreadable message cannot suppress a
// result. A missing previous row survives only evidence that could hide that
// follow; an uncertain current row keeps its predecessor, and a proved end or
// following state removes it. It never invents a result for an unread follow.
func RetainedFollowResults(current, previous []thread.Follow, skipped []thread.Skipped) []thread.Follow {
	known := make(map[string]thread.Follow, len(previous))
	for _, follow := range previous {
		known[follow.Record.ID] = follow
	}
	seen := make(map[string]bool, len(current))
	follows := make([]thread.Follow, 0, len(current)+len(previous))
	for _, follow := range current {
		seen[follow.Record.ID] = true
		switch follow.State {
		case thread.FollowResult:
			follows = append(follows, follow)
		case thread.FollowCannotTell:
			if before, ok := known[follow.Record.ID]; ok {
				follows = append(follows, before)
			}
		}
	}
	for _, before := range previous {
		if seen[before.Record.ID] {
			continue
		}
		if slices.ContainsFunc(skipped, func(sk thread.Skipped) bool {
			return filepath.Base(sk.Path) == before.Record.ID+".md" || filepath.Ext(sk.Path) != ".md"
		}) {
			follows = append(follows, before)
		}
	}
	return follows
}

func (r *Result) refreshFollows() {
	r.FollowControls, r.FollowCoverage = checkedFollowControls(r.roots, r.Entries, r.Skipped)
	r.Follows = thread.Follows(r.reduction, r.Entries, r.FollowControls, r.FollowCoverage)
}

func followRecordID(entry thread.Entry) (string, bool) {
	object, _ := entry.Context["follow"].(map[string]any)
	forHandle, _ := object["for"].(string)
	target, _ := object["target"].(string)
	subject, _ := object["subject"].(string)
	end, _ := object["end"].(string)
	return entry.ID, entry.ID != "" && forHandle == thread.HumanHandle && end == "" && (target != "" || strings.TrimSpace(subject) != "")
}

func followEndID(entry thread.Entry) string {
	object, _ := entry.Context["follow"].(map[string]any)
	end, _ := object["end"].(string)
	return end
}

func followControlCandidate(entry thread.Entry, followIDs map[string]bool) bool {
	if _, ok := followRecordID(entry); ok {
		return true
	}
	if followIDs[followEndID(entry)] {
		return true
	}
	return len(entry.Refs) != 0 && followIDs[entry.Refs[len(entry.Refs)-1]] &&
		(slices.Contains(entry.Labels, "done") || slices.Contains(entry.Labels, "withdrawn"))
}

// SubjectPromises reduces only the calling agent's promises from a turn scan.
// The owner's end is proved by its one same-session sent file, not a project scan.
func SubjectPromises(scope thread.ScanRoot, me string, scan thread.ScanResult, skipped []thread.Skipped, reduction *thread.Reduction) []thread.Follow {
	if me == thread.HumanHandle {
		return nil
	}
	followIDs := map[string]bool{}
	for _, entry := range scan.Entries {
		id, ok := followRecordID(entry)
		object, _ := entry.Context["follow"].(map[string]any)
		subject, _ := object["subject"].(string)
		if !ok || entry.From != me || strings.TrimSpace(subject) == "" || !slices.ContainsFunc(entry.Occurrences, func(copy thread.Occurrence) bool {
			return copy.Session == scope.Session && copy.Agent == me && copy.Dir == fsq.MailboxOutboxSent
		}) {
			continue
		}
		followIDs[id] = true
	}
	entries := make([]thread.Entry, 0)
	for _, entry := range scan.Entries {
		_, isFollow := followRecordID(entry)
		isResult := entry.From == me && len(entry.Refs) > 0 && followIDs[entry.Refs[len(entry.Refs)-1]] &&
			(slices.Contains(entry.Labels, "done") || slices.Contains(entry.Labels, "withdrawn"))
		isEnd := entry.From == thread.HumanHandle && followIDs[followEndID(entry)] && len(entry.To) == 1 && entry.To[0] == me
		if !followIDs[entry.ID] && !isResult && !isEnd {
			continue
		}
		if isFollow && !followIDs[entry.ID] {
			continue
		}
		if isEnd {
			path := filepath.Join(scope.Root, "agents", thread.HumanHandle, "outbox", "sent", entry.ID+".md")
			if !slices.ContainsFunc(entry.Occurrences, func(copy thread.Occurrence) bool { return filepath.Clean(copy.Path) == filepath.Clean(path) }) {
				entry.Occurrences = append(entry.Occurrences, thread.Occurrence{Session: scope.Session, Agent: thread.HumanHandle, Dir: fsq.MailboxOutboxSent, Path: path})
			}
		}
		entries = append(entries, entry)
	}
	controls, coverage := checkedFollowControls([]thread.ScanRoot{scope}, entries, skipped)
	return thread.Follows(reduction, entries, controls, coverage)
}

// checkedFollowControls re-reads only control copies. The joined scan entry
// proves which copies exist; the direct reads prove that their decisive
// headers agree and that the writer owns a readable sent copy.
func checkedFollowControls(roots []thread.ScanRoot, entries []thread.Entry, skipped []thread.Skipped) (map[string]thread.FollowControl, thread.FollowCoverage) {
	coverage := followCoverage(roots, skipped)
	controls := make(map[string]thread.FollowControl)
	followIDs := map[string]bool{}
	for _, entry := range entries {
		if id, ok := followRecordID(entry); ok {
			followIDs[id] = true
		}
	}
	for _, entry := range entries {
		if !followControlCandidate(entry, followIDs) {
			continue
		}
		control := thread.FollowControl{Entry: entry, Proof: thread.ProofOK}
		writer := thread.FollowWriterSentMailbox(entry)
		baseline := entry
		baseline.Occurrences = nil
		ownSentRead := false
		ownSentUnread := false
		copiesDiffer := false
		readPaths := map[string]bool{}
		for _, occurrence := range entry.Occurrences {
			path := filepath.Clean(occurrence.Path)
			if readPaths[path] {
				continue
			}
			readPaths[path] = true
			ownSent := occurrence.Session == writer.Session && occurrence.Agent == writer.Agent && occurrence.Dir == fsq.MailboxOutboxSent
			header, err := format.ReadHeaderFile(path)
			if err != nil {
				if ownSent {
					ownSentUnread = true
				}
				continue
			}
			copyEntry := thread.EntryFromHeader(header)
			if !reflect.DeepEqual(baseline, copyEntry) {
				copiesDiffer = true
			}
			if ownSent {
				ownSentRead = true
			}
		}
		switch {
		case !ownSentRead && (ownSentUnread || followMailboxGap(coverage, writer)):
			control.Proof = thread.ProofUnknown
		case !ownSentRead:
			control.Proof = thread.ProofRefused
		case copiesDiffer:
			control.Proof = thread.ProofUnknown
		}
		controls[entry.ID] = control
	}
	return controls, coverage
}

func followCoverage(roots []thread.ScanRoot, skipped []thread.Skipped) thread.FollowCoverage {
	coverage := thread.FollowCoverage{}
	// The base root contains the session roots: the deepest root owns a path.
	roots = slices.Clone(roots)
	slices.SortFunc(roots, func(a, b thread.ScanRoot) int { return len(b.Root) - len(a.Root) })
	for _, gap := range skipped {
		matched := false
		for _, root := range roots {
			rel, err := filepath.Rel(root.Root, gap.Path)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			matched = true
			if NotRead(gap, root.Root) {
				mailbox := thread.FollowMailbox{Session: root.Session}
				parts := strings.Split(filepath.ToSlash(rel), "/")
				if len(parts) >= 2 && parts[0] == "agents" {
					mailbox.Agent = parts[1]
				}
				if len(parts) >= 4 && (parts[2] == "inbox" || parts[2] == "outbox") {
					mailbox.Dir = fsq.MailboxLeaf(parts[2] + "/" + parts[3])
				}
				coverage.Mailboxes = append(coverage.Mailboxes, mailbox)
			} else {
				coverage.Files = append(coverage.Files, gap.Path)
			}
			break
		}
		if !matched {
			coverage.Files = append(coverage.Files, gap.Path)
		}
	}
	return coverage
}

func followMailboxGap(coverage thread.FollowCoverage, writer thread.FollowMailbox) bool {
	return slices.ContainsFunc(coverage.Mailboxes, func(gap thread.FollowMailbox) bool {
		return gap.Session == writer.Session && (gap.Agent == "" || gap.Agent == writer.Agent) && (gap.Dir == "" || gap.Dir == writer.Dir)
	})
}
