package machineagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"fiatjaf.com/nostr"
	"golang.org/x/text/unicode/norm"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// askPost holds the original reply destination even if the binding changes.
type askPost struct {
	Channel string `json:"channel"`
	// Event is empty while publication is in flight or its outcome is unknown.
	Event                string           `json:"event,omitempty"`
	Text                 string           `json:"text"`
	Decision             *format.Decision `json:"decision,omitempty"`
	QuestionDigest       string           `json:"question_digest,omitempty"`
	Answer               *askAnswer       `json:"answer,omitempty"`
	Closing              bool             `json:"closing,omitempty"`
	TaskRef              string           `json:"task_ref,omitempty"`
	LearningAttempts     int              `json:"learning_attempts,omitempty"`
	LearningAfter        time.Time        `json:"learning_after,omitempty"`
	LearningRecorded     bool             `json:"learning_recorded,omitempty"`
	LearningFailed       bool             `json:"learning_failed,omitempty"`
	LearningApplyFailed  bool             `json:"learning_apply_failed,omitempty"`
	LearningConflict     bool             `json:"learning_conflict,omitempty"`
	LearningNotice       bool             `json:"learning_notice,omitempty"`
	LearningNoticeWarned bool             `json:"learning_notice_warned,omitempty"`
	LearningCloseWarned  bool             `json:"learning_close_warned,omitempty"`
	LearningClosed       bool             `json:"learning_closed,omitempty"`
	Root                 string           `json:"root"`
	From                 string           `json:"from"`
	Thread               string           `json:"thread"`
	Kind                 string           `json:"kind"`
	Subject              string           `json:"subject"`
	Created              string           `json:"created"`
	// CopyRoots are the roots of the request's copies when it was posted. A
	// record from before they were kept has none.
	CopyRoots []string `json:"copy_roots,omitempty"`
}

// A record can repeat the entire subject in its post text. Each input byte
// can expand to a six-byte JSON escape. The remaining fields include the
// bounded body excerpt, binding label and local path.
const maxAskPostSize = 2*6*format.MaxMessageSize + 64*1024

type askAnswer struct {
	Label     string    `json:"label"`
	Event     string    `json:"event"`
	MessageID string    `json:"message_id,omitempty"`
	At        time.Time `json:"at,omitempty"`
	Delivered bool      `json:"delivered,omitempty"`
}

type learningDenyArm struct {
	firstEvent string
	at         time.Time
}

type askState struct {
	quit            <-chan struct{}
	release         func()
	mu              sync.Mutex
	edits           map[string]mirrorBackoff
	refused         map[string]time.Time // ask record path -> first refusal of its closing edit past retention
	projects        map[string]askRead
	reads, opened   int               // full reads of the mail, and the files they opened: the cost rules
	bases           map[string]string // binding root -> project base, worked out again each minute
	basesAt         time.Time
	pruneAt         time.Time
	tombstoneFailed map[string]bool // ask record path -> failure already logged
	holdChecks      map[string]time.Time
	holdNotices     map[string]buzzop.Message
	noticeEvents    map[string]string
	denyArms        map[string]learningDenyArm
}

// askRead is what the last steps saw in one project. A step between full
// reads uses the last one.
type askRead struct {
	mail    map[string]fsq.FileVersion    // mail folders before the last read; nil when one was not still
	records map[string]fsq.FileVersion    // record folders before the last step that finished every post
	owner   []*thread.Obligation          // the connected seats' requests to the owner in the last read
	roots   []thread.ScanRoot             // the roots the last read covered
	skipped []thread.Skipped              // the roots and files the last read could not read
	lineage []thread.Unresolved           // messages whose earlier message the last read could not find or read
	retry   time.Time                     // after a read that skipped a root or a file: when to read again
	waiting time.Time                     // when a step first found a changed mail folder that was not still
	seats   map[string]thread.Participant // the seats whose requests owner holds
	follows []thread.Follow               // the follows with a result and the ended ones in the last read
	// following is whether the last read holds a follow without a result yet.
	following bool
	cache     *ownerask.Cache
}

func (s *Agent) askLead() bool { return s.workerLead("ask", &s.asks.release) }

func (s *Agent) askDir(name string) string {
	return filepath.Join(s.stateDir, "asks", name)
}

// askTick reads each project that has a connected seat once for all its
// connected handles: the base root and every session.
func (s *Agent) askTick(now time.Time) (p pace) {
	if !now.Before(s.asks.basesAt) {
		s.asks.bases, s.asks.basesAt = map[string]string{}, now.Add(sessionViewReconcile)
	}
	projects, names := map[string][]dialogTarget{}, map[string]string{}
	for _, t := range s.dialogTargets() {
		if t.binding.Mailbox() {
			base, ok := s.asks.bases[t.binding.Root]
			if !ok {
				base = askBase(t.binding.Root)
				s.asks.bases[t.binding.Root] = base
			}
			projects[base] = append(projects[base], t)
			names[t.name] = base
		}
	}
	if s.asks.projects == nil {
		s.asks.projects = map[string]askRead{}
	}
	for base := range s.asks.projects {
		if _, ok := projects[base]; !ok {
			delete(s.asks.projects, base)
		}
	}
	p.watch = s.sessionWatch()
	// A closing edit that the relay refused waits for the next daily prune.
	retryRefused := !now.Before(s.asks.pruneAt) && len(s.asks.refused) > 0
	for base, group := range projects {
		roots, seats, err := askRoots(base, group)
		if err != nil {
			p.due(now.Add(machineScanInterval))
			continue
		}
		var mailDirs, recordDirs []string
		for _, root := range roots {
			mailDirs = append(mailDirs, fsq.AgentInboxNew(root.Root, thread.HumanHandle), fsq.AgentInboxCur(root.Root, thread.HumanHandle), fsq.AgentOutboxSent(root.Root, thread.HumanHandle))
		}
		q, seen := s.asks.projects[base]
		for _, root := range roots {
			for _, handle := range root.Agents[1:] {
				mailDirs = append(mailDirs, fsq.AgentInboxNew(root.Root, handle))
				if q.following {
					// A seat's answer to another agent is only in its sent mail.
					mailDirs = append(mailDirs, fsq.AgentOutboxSent(root.Root, handle))
				}
			}
		}
		for _, t := range group {
			recordDirs = append(recordDirs, s.askDir(t.name))
		}
		p.watch = append(append(p.watch, mailDirs...), recordDirs...)
		mail, records := askVersions(mailDirs, now), askVersions(recordDirs, now)
		read := !seen || !maps.Equal(mail, q.mail) || mail == nil || !q.retry.IsZero() && !now.Before(q.retry)
		if mail != nil {
			q.waiting = time.Time{}
		} else if read && seen && maps.Equal(seats, q.seats) {
			// A mail folder changed under a second ago: read once it is
			// still, so one change costs one read.
			if q.waiting.IsZero() {
				q.waiting = now
			}
			read = !now.Before(q.waiting.Add(machineScanInterval))
		}
		if read {
			if q.cache == nil {
				q.cache = &ownerask.Cache{}
			}
			result := ownerask.Open(roots, now.Add(-thread.DefaultObligationMaxAge), q.cache)
			s.asks.reads, s.asks.opened = s.asks.reads+1, s.asks.opened+result.Opened
			q = askRead{mail: mail, owner: askOwned(result.Owner, seats), roots: roots, skipped: result.Skipped, lineage: result.Unresolved, seats: seats, cache: q.cache}
			q.follows, q.following = askFollows(result)
			if len(result.Skipped) > 0 {
				q.retry = now.Add(sessionViewReconcile)
			}
		}
		if read || records == nil || !maps.Equal(records, q.records) || retryRefused {
			q.records = nil
			asked, told := s.serveAsks(group, seats, q, now), s.serveFollows(group, q, now)
			if asked && told {
				q.records = records
			}
		}
		s.asks.projects[base] = q
		switch {
		case !q.waiting.IsZero():
			p.due(now.Add(fsq.FileVersionSettle))
		case q.mail == nil || q.records == nil:
			p.due(now.Add(machineScanInterval))
		case !q.retry.IsZero():
			p.due(q.retry)
		default:
			p.due(now.Add(sessionViewReconcile))
		}
	}
	if !now.Before(s.asks.pruneAt) {
		s.asks.pruneAt = s.pruneAsks(now, func(name, id string, created time.Time, rec askPost) bool {
			// The post can still close while its request is in the last read,
			// or, for one more retention time, while the last read may have
			// missed it.
			q := s.asks.projects[names[name]]
			if q.seats[name].Handle != rec.From {
				return false
			}
			return slices.ContainsFunc(q.owner, func(ob *thread.Obligation) bool { return ob.Opener.ID == id }) ||
				now.Before(created.Add(2*askRetention)) && askRootOf(q.roots, rec.Root) >= 0 && askMissed(q.roots, q.skipped, q.lineage, id, rec.CopyRoots)
		})
	}
	p.due(s.asks.pruneAt)
	return p
}

// askVersions returns the version of each folder, or nil when one changed
// under a second ago. A folder that cannot be read counts as missing, so it
// waits for the retry after the read that skipped it.
func askVersions(dirs []string, now time.Time) map[string]fsq.FileVersion {
	versions := make(map[string]fsq.FileVersion, len(dirs))
	for _, dir := range dirs {
		v, stable, err := fsq.LstatVersion(dir, now)
		if err != nil {
			v, stable = fsq.FileVersion{}, true
		}
		if !stable {
			return nil
		}
		versions[dir] = v
	}
	return versions
}

// askOwned keeps the connected seats' requests, each with its own copy of the
// opener and the closing message, so the read's message list is not kept.
func askOwned(owner []*thread.Obligation, seats map[string]thread.Participant) []*thread.Obligation {
	var kept []*thread.Obligation
	for _, ob := range owner {
		for _, seat := range seats {
			// A seat keeps its name when it moves to another session, so
			// its posts follow its requests in every session.
			if ob.Requester.Handle != seat.Handle {
				continue
			}
			copied, opener := *ob, *ob.Opener
			copied.Opener, copied.Last = &opener, nil
			if ob.ClosedBy != nil {
				closedBy := *ob.ClosedBy
				copied.ClosedBy = &closedBy
			}
			kept = append(kept, &copied)
			break
		}
	}
	return kept
}

// askRootOf is the index of root in roots, or -1.
func askRootOf(roots []thread.ScanRoot, root string) int {
	return slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return binding.SameRoot(r.Root, root) })
}

// unread reports whether q may have missed request id posted from root: q
// did not read root, or askMissed says so.
func (q askRead) unread(root string, copyRoots []string, id string) bool {
	return askRootOf(q.roots, root) < 0 || askMissed(q.roots, q.skipped, q.lineage, id, copyRoots)
}

// askMissed reports whether a read over roots that does not list request id
// may have missed it, by ownerask.Missed over copyRoots, the roots of the
// request's copies. Missed compares roots as written, so each copy root is
// passed as the read spells it: every root of the read that is the same
// directory.
func askMissed(roots []thread.ScanRoot, skipped []thread.Skipped, lineage []thread.Unresolved, id string, copyRoots []string) bool {
	var held []string
	for _, r := range roots {
		// SHORTCUT: a record written before CopyRoots were kept has none, so
		// any root of the read may hold its request. Remove this branch one
		// release after this change ships, plus 30 days.
		if len(copyRoots) == 0 || slices.ContainsFunc(copyRoots, func(c string) bool { return binding.SameRoot(r.Root, c) }) {
			held = append(held, r.Root)
		}
	}
	return ownerask.Missed(skipped, lineage, id, held...)
}

// askCopyRoots are the roots in roots that hold a copy of opener.
func askCopyRoots(roots []thread.ScanRoot, opener *thread.Entry) []string {
	var out []string
	for _, o := range opener.Occurrences {
		if i := slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return r.Session == o.Session }); i >= 0 && !slices.Contains(out, roots[i].Root) {
			out = append(out, roots[i].Root)
		}
	}
	return out
}

// askBase is the base root of root's project: root itself when root is a
// base or its base is not known.
func askBase(root string) string {
	if base := (route.Walker{}).ClassifyRoot(root); base != "" {
		return base
	}
	return root
}

// askRoots lists the roots of the project at base, each read only for the
// owner and the connected handles in it, and the requester each target is.
// A target in a session that is not canonical is read as a root of its own:
// the one intended difference from amq owner list.
func askRoots(base string, group []dialogTarget) ([]thread.ScanRoot, map[string]thread.Participant, error) {
	roots, err := thread.ProjectRoots(base)
	if err != nil {
		return nil, nil, err
	}
	for i := range roots {
		roots[i].Agents, roots[i].CountReads = []string{thread.HumanHandle}, true
	}
	seats := map[string]thread.Participant{}
	for _, t := range group {
		i := askRootOf(roots, t.binding.Root)
		if i < 0 {
			roots = append(roots, thread.ScanRoot{Session: filepath.Base(t.binding.Root), Root: t.binding.Root, Agents: []string{thread.HumanHandle}, CountReads: true})
			i = len(roots) - 1
		}
		seats[t.name] = thread.Participant{Session: roots[i].Session, Handle: t.binding.Handle}
	}
	// A seat keeps its name when it moves, and a phone answer to an earlier
	// post lands in its inbox there, so each root is read for every handle.
	for i := range roots {
		for _, t := range group {
			if !slices.Contains(roots[i].Agents, t.binding.Handle) {
				roots[i].Agents = append(roots[i].Agents, t.binding.Handle)
			}
		}
	}
	return roots, seats, nil
}

// serveAsks posts the open requests of each seat's current session, closes
// the posts whose requests closed, and reports whether every post is done.
func (s *Agent) serveAsks(targets []dialogTarget, seats map[string]thread.Participant, q askRead, now time.Time) bool {
	settled := true
	for _, t := range targets {
		byID := map[string]*thread.Obligation{}
		for _, ob := range q.owner {
			if ob.Requester.Handle != t.binding.Handle {
				continue
			}
			select {
			case <-s.asks.quit:
				return false
			default:
			}
			byID[ob.Opener.ID] = ob
			if ob.Requester == seats[t.name] && ob.Open() && !s.postAsk(t, ob.Opener, askCopyRoots(q.roots, ob.Opener)) {
				settled = false
			}
		}
		if !s.closeAsks(t, byID, q, now) {
			settled = false
		}
		if !s.reconcileLearningAsks(t, now) {
			settled = false
		}
	}
	return settled
}

// A claim, including one with an unknown event, prevents a second post.
// Only a definite refusal allows the next scan to try again.
func (s *Agent) postAsk(t dialogTarget, opener *thread.Entry, copyRoots []string) bool {
	id := opener.ID
	if fsq.ValidateMessageFilename(id+".md") != nil {
		return true
	}
	dir := s.askDir(t.name)
	path := filepath.Join(dir, id+".json")
	for _, file := range []string{path, filepath.Join(dir, "done", id+".json")} {
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			return err == nil
		}
	}
	m, err := format.ReadMessageFile(opener.Occurrences[0].Path)
	if err != nil || m.Header.ID != id {
		return false
	}
	text, decision := askDecisionText(t.label, m.Header, m.Body)
	taskRef, _ := m.Header.Context[format.TaskRefKey].(string)
	rec := askPost{Channel: t.channel, Text: text, Decision: decision, Root: t.binding.Root, TaskRef: taskRef,
		From: t.binding.Handle, Thread: opener.Thread, Kind: opener.Kind, Subject: opener.Subject, Created: opener.Created,
		CopyRoots: copyRoots}
	if decision != nil {
		rec.QuestionDigest = askQuestionDigest(text)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return false
	}
	s.asks.mu.Lock()
	won, err := createExclusive(path, raw)
	s.asks.mu.Unlock()
	if !won || err != nil {
		return err == nil
	}
	result := s.posts.Send(context.Background(), buzzop.Message{Key: buzzop.Key("ask/" + t.name + "/" + id),
		Channel: t.channel, Content: rec.Text, Mention: s.id.Owner})
	if result.Outcome == buzzop.NotSent {
		_ = os.Remove(path)
		return false
	}
	if result.EventID != "" && (result.Outcome == buzzop.Accepted || result.Outcome == buzzop.Unknown) {
		rec.Event = result.EventID
		raw, err = json.Marshal(rec)
		if err == nil {
			s.asks.mu.Lock()
			if _, statErr := os.Lstat(path); statErr == nil {
				_ = s.writeState(path, raw)
			}
			s.asks.mu.Unlock()
		}
	}
	return true
}

func readAskPosts(dir string) (map[string]askPost, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	posts := make(map[string]askPost)
	var readErr error
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, e.Name()), maxAskPostSize)
		if errors.Is(err, os.ErrNotExist) {
			continue // the worker may have moved it to done
		}
		var rec askPost
		if err == nil {
			err = json.Unmarshal(raw, &rec)
		}
		if err != nil {
			readErr = err
			continue
		}
		posts[id] = rec
	}
	return posts, readErr
}

// closeAsks edits the post of each request that closed, found by id in any
// session of q, and moves its record to done. A post stays while its request
// waits, also past the cutoff, or is missing but may be unread.
func (s *Agent) closeAsks(t dialogTarget, byID map[string]*thread.Obligation, q askRead, now time.Time) bool {
	dir := s.askDir(t.name)
	doneDir := filepath.Join(dir, "done")
	posts, err := readAskPosts(dir)
	settled := err == nil
	for id, rec := range posts {
		select {
		case <-s.asks.quit:
			return false
		default:
		}
		ob := byID[id]
		if rec.From != t.binding.Handle {
			continue
		}
		if ob == nil && q.unread(rec.Root, rec.CopyRoots, id) {
			continue
		}
		path := filepath.Join(dir, id+".json")
		if ob != nil && !ob.Closed {
			if rec.Closing {
				s.asks.mu.Lock()
				fresh, found, readErr := readAskPost(dir, id)
				if readErr == nil && found && fresh.Closing {
					fresh.Closing = false
					readErr = s.writeAskPostState(dir, id, fresh)
				}
				s.asks.mu.Unlock()
				if readErr != nil {
					settled = false
				}
			}
			continue
		}
		if s.askRefusalWaits(path, now) {
			continue
		}
		if rec.Event != "" {
			fresh, found, readErr := s.markAskClosing(dir, id)
			if readErr != nil {
				settled = false
				continue
			}
			if !found {
				continue
			}
			rec = fresh
		}
		if now.Before(s.asks.edits[path].until) {
			settled = false
			continue
		}
		if rec.Event != "" {
			result := s.posts.Edit(context.Background(), buzzop.Key("ask/"+t.name+"/"+id+"/closed"), rec.Channel, rec.Event,
				rec.Text+"\n\n"+askOutcome(ob))
			// A record whose date cannot be read is never dropped by a
			// refusal: it backs off, and the prune removes it by the age of
			// its file.
			created, dateErr := time.Parse(time.RFC3339, rec.Created)
			switch {
			case result.Outcome == buzzop.Accepted:
			case result.Outcome == buzzop.Rejected && dateErr == nil && now.After(created.Add(askRetention)):
				if s.askFirstRefusal(path, now) {
					continue
				}
				fmt.Fprintf(os.Stderr, "machine agent: ask record %q leaves its post open: the relay refused its closing edit twice: %s\n", path, result.Reason)
			default:
				backOffEdit(&s.asks.edits, path, now)
				settled = false
				continue
			}
		}
		s.asks.mu.Lock()
		delete(s.asks.edits, path)
		delete(s.asks.refused, path)
		if os.MkdirAll(doneDir, 0o700) != nil || os.Rename(path, filepath.Join(doneDir, id+".json")) != nil {
			settled = false
		}
		s.asks.mu.Unlock()
	}
	return settled
}

func (s *Agent) writeAskOrphanTombstone(path, event string, now time.Time) error {
	err := s.writeOrphanTombstone(filepath.Join(s.stateDir, "asks", orphanTombstoneDir), "ask", event, now)
	if err == nil {
		delete(s.asks.tombstoneFailed, path)
		return nil
	}
	if !s.asks.tombstoneFailed[path] {
		fmt.Fprintf(os.Stderr, "machine agent: could not write orphan tombstone for ask record %q: %q\n", path, err.Error())
		if s.asks.tombstoneFailed == nil {
			s.asks.tombstoneFailed = map[string]bool{}
		}
		s.asks.tombstoneFailed[path] = true
	}
	return err
}

// askRetention is how long a record stays after its request was created.
const askRetention = thread.DefaultObligationMaxAge + 24*time.Hour

// Records outlive a disconnected binding, so retention covers every name.
// An open record of a connected seat stays past it while keep says so. A newly
// posted opener is at most DefaultObligationMaxAge old and thus cannot need
// pruning in the next day.
func (s *Agent) pruneAsks(now time.Time, keep func(name, id string, created time.Time, rec askPost) bool) time.Time {
	next := now.Add(24 * time.Hour)
	root := filepath.Join(s.stateDir, "asks")
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				next = earliest(next, now.Add(sessionViewReconcile))
			}
			return nil
		}
		if path == root {
			return nil
		}
		parent := filepath.Dir(path)
		if e.IsDir() {
			if e.Name() == orphanTombstoneDir && parent == root {
				return filepath.SkipDir
			}
			if parent == root || e.Name() == "done" && filepath.Dir(parent) == root {
				return nil
			}
			return filepath.SkipDir
		}
		if parent == root || !e.Type().IsRegular() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		select {
		case <-s.asks.quit:
			return filepath.SkipAll
		default:
		}
		var record askPost
		raw, readErr := fsq.ReadRegularNoFollowBounded(path, maxAskPostSize)
		decodeErr := json.Unmarshal(raw, &record)
		created, timeErr := time.Parse(time.RFC3339, record.Created)
		until := created.Add(askRetention)
		unreadable := readErr != nil || decodeErr != nil || timeErr != nil || created.IsZero()
		if !unreadable && filepath.Dir(parent) == root && keep != nil && keep(filepath.Base(parent), strings.TrimSuffix(e.Name(), ".json"), created, record) {
			return nil
		}
		if unreadable {
			info, infoErr := e.Info()
			if infoErr != nil {
				next = earliest(next, now.Add(sessionViewReconcile))
				return nil
			}
			until = info.ModTime().Add(askRetention)
		}
		if !now.After(until) {
			next = earliest(next, until)
		} else {
			// An open post ends as expired, outside asks.mu, before its record
			// goes. Closing refuses a pick while the edit is out. Only a second
			// refusal or an answer claim lets the record go without the edit.
			if !unreadable && filepath.Dir(parent) == root && record.Event != "" {
				if until := s.asks.edits[path].until; now.Before(until) {
					next = earliest(next, until)
					return nil
				}
				if s.askRefusalWaits(path, now) {
					return nil
				}
				id := strings.TrimSuffix(e.Name(), ".json")
				key := buzzop.Key("ask/" + filepath.Base(parent) + "/" + id + "/closed")
				var r buzzop.Result
				if fresh, found, err := s.markAskClosing(parent, id); err != nil {
					r = buzzop.Result{Outcome: buzzop.NotSent, Reason: err.Error()}
				} else if found && fresh.Answer == nil {
					r = s.posts.Edit(context.Background(), key, record.Channel, record.Event, record.Text+"\n\n"+askOutcome(nil))
				}
				if r.Outcome == buzzop.Rejected {
					if s.askFirstRefusal(path, now) {
						return nil
					}
					fmt.Fprintf(os.Stderr, "machine agent: ask record %q leaves its post open: the relay refused its expired edit twice: %s\n", path, r.Reason)
				}
				if r.Outcome == buzzop.NotSent || r.Outcome == buzzop.Unknown {
					if s.asks.edits[path].step == 0 {
						fmt.Fprintf(os.Stderr, "machine agent: ask record %q keeps waiting for its expired edit: %s %s\n", path, r.Outcome, r.Reason)
					}
					backOffEdit(&s.asks.edits, path, now)
					next = earliest(next, s.asks.edits[path].until)
					return nil
				}
			}
			s.asks.mu.Lock()
			defer s.asks.mu.Unlock()
			if err := s.writeAskOrphanTombstone(path, record.Event, now); err != nil {
				next = earliest(next, now.Add(sessionViewReconcile))
			} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				next = earliest(next, now.Add(sessionViewReconcile))
			} else {
				delete(s.asks.edits, path)
				delete(s.asks.refused, path)
				if unreadable && record.Event == "" {
					fmt.Fprintf(os.Stderr, "machine agent: pruned unreadable ask record %q; replies in its thread will not be refused\n", path)
				}
			}
		}
		return nil
	})
	pruneOrphanTombstones(filepath.Join(root, orphanTombstoneDir), now)
	pruneOrphanTombstones(filepath.Join(s.stateDir, "dialogs", orphanTombstoneDir), now)
	if err != nil {
		return now.Add(sessionViewReconcile)
	}
	return next
}

// askFirstRefusal notes a refusal of the closing edit of the record at path,
// past its retention, and reports whether it is the first. One refusal can be
// short, for example a rate limit, so the edit is not backed off: it waits for
// the next daily prune, and a second refusal there lets the record go. The
// note is kept in memory only: a restart starts it again.
func (s *Agent) askFirstRefusal(path string, now time.Time) bool {
	if _, ok := s.asks.refused[path]; ok {
		return false
	}
	if s.asks.refused == nil {
		s.asks.refused = map[string]time.Time{}
	}
	s.asks.refused[path] = now
	return true
}

// askRefusalWaits reports whether the closing edit of the record at path was
// refused less than a day ago.
func (s *Agent) askRefusalWaits(path string, now time.Time) bool {
	at, ok := s.asks.refused[path]
	return ok && now.Before(at.Add(24*time.Hour))
}

func askOutcome(ob *thread.Obligation) string {
	if ob == nil || ob.ClosedBy == nil {
		return "→ Expired"
	}
	if _, ok := thread.ChatSettlementID(ob.ClosedBy); ok {
		return "→ settled in chat"
	}
	if ob.ClosedBy.From == thread.HumanHandle {
		if slices.Contains(ob.ClosedBy.Labels, "buzz") {
			return "→ Answered (Buzz)"
		}
		return "→ Answered"
	}
	return "→ Closed by " + ob.Requester.Handle
}

func askDecisionText(label string, h format.Header, body string) (string, *format.Decision) {
	plain := askText(label, h, body, nil)
	if h.Kind != format.KindQuestion {
		return plain, nil
	}
	decision, ok, _ := ownerask.Decision(thread.EntryFromHeader(h))
	if !ok {
		return plain, nil
	}
	for _, option := range decision.Options {
		if askNumericLabel(option.Label) {
			return plain, nil
		}
		if strings.ContainsFunc(option.Summary, format.IsControl) {
			return plain, nil
		}
	}
	text := askText(label, h, body, &decision)
	if len(text) > dialogTextMax {
		return plain, nil
	}
	return text, &decision
}

func askQuestionDigest(text string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
}

// oneWayMark is the mark the board prints on the same question or approval.
const oneWayMark = "One-way door"

func askText(label string, h format.Header, body string, decision *format.Decision) string {
	body = picture.RedactBody(body)
	if label == "" {
		label = "A session"
	}
	action, deadline := "asks:", "Default at %s."
	switch h.Kind {
	case format.KindQuestion:
		if slices.Contains(h.Labels, "ruling") {
			action, deadline = "decided:", "Stands at %s unless you reply."
		}
	case format.KindTodo:
		action, deadline = "has a task for you:", "Reply by %s."
	case format.KindReviewRequest:
		action, deadline = "asks for a review:", "Reply by %s."
	}
	var b strings.Builder
	b.WriteString(label + " " + action)
	if asked, ok, _ := ownerask.Decision(thread.EntryFromHeader(h)); ok && asked.IsOneWayDoor() {
		b.WriteString("\n" + oneWayMark)
	}
	if h.Subject != "" {
		b.WriteString("\n" + h.Subject)
	}
	body = strings.TrimSpace(body)
	if len(body) > dialogTextMax {
		cut := dialogTextMax
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut] + "\n… full text: amq read --id " + h.ID
	}
	if body != "" {
		b.WriteString("\n\n" + body)
	}
	b.WriteString("\n\n")
	b.WriteString(askDecisionBlock(decision))
	if at, err := time.Parse(time.RFC3339, h.ReplyBy); err == nil {
		fmt.Fprintf(&b, deadline+"\n", at.Local().Format("Mon 2 Jan 15:04 MST"))
	} else if h.Kind == format.KindQuestion {
		b.WriteString("No default: this waits for you.\n")
	}
	if decision != nil {
		b.WriteString("Reply in this thread with a number or option label.")
	} else {
		b.WriteString("Reply in this thread to answer.")
	}
	return b.String()
}

func askDecisionBlock(decision *format.Decision) string {
	if decision == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("Options:\n")
	for i, option := range decision.Options {
		fmt.Fprintf(&b, "%d. %s", i+1, option.Label)
		if option.Summary != "" {
			b.WriteString(": " + option.Summary)
		}
		b.WriteString("\n")
	}
	if decision.Recommended != "" {
		b.WriteString("Recommended: " + decision.Recommended + "\n")
	}
	if decision.Why != "" {
		b.WriteString("Why: " + decision.Why + "\n")
	}
	return b.String()
}

func askShownOptionsMatch(text string, decision format.Decision) bool {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if line == "Options:" {
			start = i
		}
	}
	if start < 0 {
		return false
	}
	lines = lines[start+1:]
	for i, option := range decision.Options {
		prefix := fmt.Sprintf("%d. %s", i+1, option.Label)
		found := false
		for _, line := range lines {
			if line == prefix || strings.HasPrefix(line, prefix+":") {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func askNumericLabel(label string) bool {
	if dialog.HasOptionNumberForm(label) || dialog.HasOptionNumberForm(norm.NFKC.String(label)) {
		return true
	}
	text := strings.TrimSuffix(strings.TrimSpace(label), ".")
	if text == "" {
		return false
	}
	for _, r := range text {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

type askReply struct {
	post              askPost
	id                string
	dir               string
	done              bool
	text              string
	event             nostr.Event
	viaLearningNotice bool
}

func refuseAsk(m ownerMsg) (decision, bool) {
	return decision{kind: decidedOrphan, orphan: m.event}, true
}

func (s *Agent) askReplyOf(m ownerMsg) (decision, bool) {
	refs, tagged := replyRefs(m.event)
	if !tagged || len(refs) == 0 {
		return decision{}, false
	}
	r, ok := s.channelRoute(m.channel)
	if !ok {
		return decision{}, false
	}
	dir := s.askDir(r.Name)
	var a askReply
	for _, folder := range []string{dir, filepath.Join(dir, "done")} {
		posts, err := readAskPosts(folder)
		if err != nil {
			return refuseAsk(m)
		}
		for id, post := range posts {
			if post.Channel != m.channel || post.Event == "" || !slices.Contains(refs, post.Event) {
				continue
			}
			// A record can move to done between the two directory reads.
			if a.id != "" && (a.id != id || a.post.Event != post.Event || a.post.Text != post.Text ||
				a.post.QuestionDigest != post.QuestionDigest || !notExist(filepath.Join(dir, id+".json"))) {
				return refuseAsk(m)
			}
			a = askReply{post: post, id: id, done: folder != dir}
		}
	}
	if a.id == "" {
		a = s.learningNoticeReplyOf(m, dir)
	}
	if a.id == "" {
		return decision{}, false
	}
	created, err := time.Parse(time.RFC3339, a.post.Created)
	if err != nil || !signedWithin(m.event, created.Add(-ownerSkew), time.Now()) {
		return refuseAsk(m)
	}
	text := strings.TrimSpace(m.event.Content)
	if text == "" {
		return refuseAsk(m)
	}
	a.text, a.event = unfetchedImages(m.event, text), m.event
	a.dir = dir
	return decision{kind: decidedAsk, ask: a}, true
}

// deliveryStateError distinguishes an unreadable target from an absent or
// closed one. Unrelated unreadable headers stay tolerated.
func (a askReply) deliveryStateError(now time.Time) error {
	var targetErr error
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Root: a.post.Root, Agents: []string{thread.HumanHandle, a.post.From}}}, now.Add(-thread.DefaultObligationMaxAge), func(path string, err error) error {
		if filepath.Base(path) == a.id+".md" {
			targetErr = err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read request state: %w", err)
	}
	for _, ob := range reduced.Obligations {
		if ob.Opener.ID != a.id || ob.Owner != (thread.Participant{Handle: thread.HumanHandle}) ||
			ob.Requester != (thread.Participant{Handle: a.post.From}) {
			continue
		}
		return nil
	}
	if targetErr != nil {
		return fmt.Errorf("read target opener %s: %w", a.id, targetErr)
	}
	return nil
}

// askDeliveryLockedHook is a crash-point seam for lock-order tests.
// Production leaves it empty.
var askDeliveryLockedHook = func() {}

func (s *Agent) deliverAsk(a askReply) (string, error) {
	decision := a.post.Decision != nil || a.post.QuestionDigest != ""
	identity, err := fsq.SnapshotDeliveryRoot(a.post.Root)
	if err != nil {
		if decision {
			fmt.Fprintf(os.Stderr, "machine agent: ask %s delivery root unavailable: %v\n", a.id, err)
			return "Answer not sent: the live question state is unreadable. Answer in the terminal.", nil
		}
		return fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	root, err := fsq.OpenDeliveryRoot(a.post.Root, identity)
	if err != nil {
		if decision {
			fmt.Fprintf(os.Stderr, "machine agent: ask %s delivery root unavailable: %v\n", a.id, err)
			return "Answer not sent: the live question state is unreadable. Answer in the terminal.", nil
		}
		return fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	defer func() { _ = root.Close() }()
	ack := ""
	err = thread.WithObligationReplyLock(root, a.id, func() error {
		askDeliveryLockedHook()
		if decision {
			ack, err = s.deliverDecisionAskLocked(a)
		} else {
			ack, err = s.deliverPlainAskLocked(a, root)
		}
		return err
	})
	var lockFailure *thread.ObligationReplyLockError
	var lockTimeout *thread.ObligationReplyLockTimeoutError
	if errors.As(err, &lockFailure) || errors.As(err, &lockTimeout) {
		if decision {
			return "Answer not sent: the question is busy. Answer in the terminal.", nil
		}
		return publishOrdinaryAsk(a, root, "Delivered as an ordinary message; reply lock unavailable.")
	}
	return ack, err
}

func (s *Agent) deliverPlainAskLocked(a askReply, root *fsq.DeliveryRoot) (string, error) {
	stateErr := a.deliveryStateError(time.Now())
	if stateErr != nil {
		fmt.Fprintf(os.Stderr, "machine agent: ask %s state is unreadable: %v\n", a.id, stateErr)
		return "Answer not sent: the live question state is unreadable. Answer in the terminal.", stateErr
	}
	_, ack, err := s.publishAsk(a, dropMentions(a.text), eventContext(a.event))
	return ack, err
}

func publishOrdinaryAsk(a askReply, root *fsq.DeliveryRoot, ack string) (string, error) {
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err == nil {
		err = mailprompt.Publish(root, id, now, mailprompt.Prompt{To: a.post.From, From: thread.HumanHandle,
			Thread: a.post.Thread, Subject: "Buzz message", Kind: format.KindStatus,
			Labels: []string{"buzz", "nostr:" + a.event.ID.Hex()}, Context: eventContext(a.event), Body: a.text})
	}
	if err != nil {
		return fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	return ack, nil
}

func (s *Agent) deliverDecisionAskLocked(a askReply) (string, error) {
	s.asks.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.asks.mu.Unlock()
		}
	}()
	fresh, found, err := readAskPost(a.dir, a.id)
	if err != nil {
		return fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	if found {
		if fresh.Event != a.post.Event || fresh.Text != a.post.Text || fresh.QuestionDigest != a.post.QuestionDigest || fresh.Decision == nil {
			return "Answer not sent: the question record changed. Answer in the terminal.", nil
		}
		a.post = fresh
	}
	if handled, location, undoAck, undoErr := s.undoLearningWriteLocked(a); handled {
		notice, hasNotice, noticeErr := learningNoticeLocked(location, a.id)
		if noticeErr == nil && hasNotice {
			s.asks.mu.Unlock()
			locked = false
			s.notifyLearningFailure(location, a.id, notice)
		}
		return undoAck, undoErr
	}
	if !found || fresh.Closing {
		return "Already answered. No new answer was sent.", nil
	}
	if a.post.QuestionDigest == "" || askQuestionDigest(a.post.Text) != a.post.QuestionDigest {
		return "Answer not sent: the question record changed. Answer in the terminal.", nil
	}
	opener, open, err := openAskOpener(a.post, a.id, time.Now())
	if err != nil {
		return "Answer not sent: the live question state is unreadable. Answer in the terminal.", err
	}
	if !open {
		return "Already answered. No new answer was sent.", nil
	}
	if opener.From != a.post.From || opener.Thread != a.post.Thread || opener.Kind != a.post.Kind ||
		opener.Subject != a.post.Subject || opener.Created != a.post.Created {
		return "Answer not sent: the question record changed. Answer in the terminal.", nil
	}
	sourceDecision, ok, err := format.ParseDecision(opener.Context)
	want, wantErr := json.Marshal(sourceDecision)
	got, gotErr := json.Marshal(*a.post.Decision)
	if err != nil || !ok || wantErr != nil || gotErr != nil || !bytes.Equal(want, got) ||
		!askShownOptionsMatch(a.post.Text, *a.post.Decision) {
		return "Answer not sent: the question record changed. Answer in the terminal.", nil
	}
	label, ok := askDecisionLabel(*a.post.Decision, a.text)
	if !ok {
		return askDecisionRefusal(*a.post.Decision), nil
	}
	eventID := a.event.ID.Hex()
	if learningAsk(a.post) {
		if label != permlearn.DenyDecisionLabel() {
			delete(s.asks.denyArms, learningDenyKey(a.id, a.post))
		} else if handled, denyAck, denyErr := s.confirmLearningDenyLocked(a); handled {
			return denyAck, denyErr
		}
	}
	if answer := a.post.Answer; answer != nil {
		if !answer.Delivered {
			return "Answer delivery is uncertain. Answer in the terminal. No new phone answer was sent.", nil
		}
		if answer.Event == eventID {
			return "Answered.", nil
		}
		return "Already answered. No new answer was sent.", nil
	}
	claim := a.post
	claim.Answer = &askAnswer{Label: label, Event: eventID}
	if err := s.writeAskPostState(a.dir, a.id, claim); err != nil {
		return fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	context := eventContext(a.event)
	context["question_digest"] = a.post.QuestionDigest
	answerID, ack, err := s.publishAsk(a, label, context)
	if err != nil {
		if clearErr := s.writeAskPostState(a.dir, a.id, a.post); clearErr != nil {
			err = errors.Join(err, fmt.Errorf("clear answer claim: %w", clearErr))
		}
		return ack, err
	}
	claim.Answer.MessageID = answerID
	claim.Answer.At = time.Now().UTC().Round(0)
	claim.Answer.Delivered = true
	if learningAsk(claim) && label == permlearn.WriteDecisionLabel() {
		claim.LearningAfter = claim.Answer.At.Add(learningWriteHold)
		ack = learningWriteHoldText
	}
	if err := s.writeAskPostState(a.dir, a.id, claim); err != nil {
		return fmt.Sprintf("Answer delivered to %s, but its claim was not marked delivered: %v.", a.post.From, err), err
	}
	s.reconcileLearningAskLocked(a.dir, a.id, time.Now())
	notice, hasNotice, noticeErr := learningNoticeLocked(a.dir, a.id)
	if noticeErr == nil && hasNotice {
		s.asks.mu.Unlock()
		locked = false
		s.notifyLearningFailure(a.dir, a.id, notice)
	}
	return ack, nil
}

// openAskOpener reads the request by the read that posts it: every session
// of the project, and open until a message closes it, also after the cutoff.
func openAskOpener(record askPost, id string, now time.Time) (*thread.Entry, bool, error) {
	// The caller holds the root reply lock across this check and publication.
	roots, _, err := askRoots(askBase(record.Root), []dialogTarget{{binding: binding.Binding{Root: record.Root, Handle: record.From}}})
	if err != nil {
		return nil, false, err
	}
	result := ownerask.Open(roots, now.Add(-thread.DefaultObligationMaxAge), nil)
	// An owner reply lands in the root of its request, so a root or a file
	// elsewhere that could not be read does not refuse the pick. askRoots
	// lists the request's root.
	ownRoot := roots[askRootOf(roots, record.Root)].Root
	if slices.ContainsFunc(result.Ambiguous, func(am thread.Ambiguous) bool {
		return am.ID == id || slices.ContainsFunc(am.Candidates, func(key string) bool { return strings.HasSuffix(key, "/"+id+"/"+thread.HumanHandle) })
	}) || slices.ContainsFunc(result.Skipped, func(sk thread.Skipped) bool {
		return sk.Path == ownRoot || strings.HasPrefix(sk.Path, filepath.Join(ownRoot, "agents")+string(filepath.Separator))
	}) || slices.ContainsFunc(result.Unresolved, func(un thread.Unresolved) bool { return un.ID == id && un.Reason == "skipped" }) {
		return nil, false, errors.New("question obligation is ambiguous")
	}
	var found *thread.Obligation
	for _, ob := range result.Owner {
		if ob.Opener.ID != id {
			continue
		}
		if found != nil {
			return nil, false, errors.New("question obligation is duplicated")
		}
		found = ob
	}
	if found == nil && askMissed(roots, result.Skipped, result.Unresolved, id, record.CopyRoots) {
		return nil, false, errors.New("a session of the project could not be read")
	}
	if found == nil || found.Closed {
		return nil, false, nil
	}
	return found.Opener, true, nil
}

// chatProof is the proof of an owner event whose signature was verified.
var chatProof = format.OwnerProof{Surface: format.OwnerSurfaceChat, Proof: format.OwnerProofSignature}

func (s *Agent) publishAsk(a askReply, body string, context map[string]any) (string, string, error) {
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err == nil {
		rec := a.post
		kind, labels := thread.ClosingReply(rec.Kind)
		subject := rec.Subject
		if subject == "" {
			subject = "Re: (no subject)"
		} else if !strings.HasPrefix(subject, "Re: ") {
			subject = "Re: " + subject
		}
		err = publishPromptAt(rec.Root, id, now, mailprompt.Prompt{To: rec.From, From: thread.HumanHandle,
			Thread: rec.Thread, Subject: subject, Kind: kind, Labels: append(labels, "buzz", "nostr:"+a.event.ID.Hex()),
			Refs: []string{a.id}, Context: format.WithOwnerProof(context, chatProof), Body: body})
	}
	if err != nil {
		return "", fmt.Sprintf("Not delivered to %s: %v.", a.post.From, err), err
	}
	if a.done {
		return id, "Delivered. This request was already closed.", nil
	}
	return id, "Answered.", nil
}

func readAskPost(dir, id string) (askPost, bool, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, id+".json"), maxAskPostSize)
	if errors.Is(err, os.ErrNotExist) {
		return askPost{}, false, nil
	}
	if err != nil {
		return askPost{}, false, err
	}
	var record askPost
	if err := json.Unmarshal(raw, &record); err != nil {
		return askPost{}, false, err
	}
	return record, true, nil
}

// markAskClosing sets Closing under asks.mu, so a pick refuses during the edit.
func (s *Agent) markAskClosing(dir, id string) (askPost, bool, error) {
	s.asks.mu.Lock()
	defer s.asks.mu.Unlock()
	fresh, found, err := readAskPost(dir, id)
	if err == nil && found && !fresh.Closing {
		fresh.Closing = true
		err = s.writeAskPostState(dir, id, fresh)
	}
	return fresh, found, err
}

func (s *Agent) writeAskPostState(dir, id string, record askPost) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.writeState(filepath.Join(dir, id+".json"), raw)
}

func askDecisionLabel(decision format.Decision, reply string) (string, bool) {
	return ownerask.DecisionLabel(decision.Options, reply)
}

func askDecisionRefusal(decision format.Decision) string {
	return "Answer not sent. Reply with " + ownerask.OptionChoices(decision.Options) + "."
}
