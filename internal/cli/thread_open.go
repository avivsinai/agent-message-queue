package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	threadOpenSchema          = "amq/thread-open/v1"
	threadOpenUnsettledParent = thread.UnsettledParent
)

// The reduction's records appear in thread open output as they are.
type (
	participant            = thread.Participant
	threadOpenSkipped      = thread.Skipped
	threadOpenUnresolved   = thread.Unresolved
	threadOpenAmbiguous    = thread.Ambiguous
	threadOpenRoutedOpener = thread.RoutedOpener
)

type threadOpenResult struct {
	Schema      string                 `json:"schema"`
	GeneratedAt string                 `json:"generated_at"`
	BaseRoot    string                 `json:"base_root"`
	Sessions    []string               `json:"sessions"`
	Obligations []threadOpenObligation `json:"obligations"`
	Coverage    threadOpenCoverage     `json:"coverage"`
	// Follow is set by --follow: one entry per listed opener and per
	// outbound routed opener, as trace --follow reports it.
	Follow []traceFollow `json:"follow,omitempty"`
}

type threadOpenObligation struct {
	Key                   string                 `json:"key"`
	Thread                string                 `json:"thread"`
	Opener                threadOpenOpener       `json:"opener"`
	OwedBy                participant            `json:"owed_by"`
	OwedByKind            string                 `json:"owed_by_kind"`
	OwedTo                participant            `json:"owed_to"`
	ReplyDestination      *threadOpenDestination `json:"reply_destination"`
	ReplyDestinationError string                 `json:"reply_destination_error,omitempty"`
	State                 string                 `json:"state"`
	// RequesterUnreachable marks an ask whose requester project cannot be
	// routed to from this project: the project is not a peer in .amqrc, or
	// its configured base root directory is gone. The ask still lists; no
	// one here can answer it.
	RequesterUnreachable bool                `json:"requester_unreachable,omitempty"`
	NewsBy               string              `json:"news_by,omitempty"`
	OwnerReplied         *bool               `json:"owner_replied,omitempty"`
	Completion           threadOpenRecipe    `json:"completion"`
	Acknowledge          threadOpenRecipe    `json:"acknowledge"`
	LastActivity         *threadOpenActivity `json:"last_activity,omitempty"`
	AgeSeconds           int64               `json:"age_seconds"`
	OwnerQuestion        *ownerQuestion      `json:"owner_question,omitempty"`
}

type threadOpenOpener struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	From         string   `json:"from"`
	To           []string `json:"to"`
	ReplyTo      string   `json:"reply_to"`
	ReplyProject string   `json:"reply_project"`
	FromProject  string   `json:"from_project"`
	ReplyBy      string   `json:"reply_by,omitempty"`
	Subject      string   `json:"subject"`
	Created      string   `json:"created"`
	Priority     string   `json:"priority"`
	Labels       []string `json:"labels"`
}

type threadOpenDestination = thread.Destination

type threadOpenRecipe struct {
	Kind   string   `json:"kind"`
	Labels []string `json:"labels"`
	Notify string   `json:"notify,omitempty"`
}

type threadOpenActivity struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	From    string `json:"from"`
	Created string `json:"created"`
}

type threadOpenCoverage struct {
	MaxAgeSeconds     int64                     `json:"max_age_seconds"`
	AssessedSince     string                    `json:"assessed_since,omitempty"`
	PrunedFiles       []threadOpenCount         `json:"pruned_files"`
	Expired           []threadOpenExpired       `json:"expired"`
	Skipped           []threadOpenSkipped       `json:"skipped"`
	UnresolvedLineage []threadOpenUnresolved    `json:"unresolved_lineage"`
	Ambiguous         []threadOpenAmbiguous     `json:"ambiguous"`
	OutboundRouted    []threadOpenCount         `json:"outbound_routed"`
	OutboundOpeners   []threadOpenRoutedOpener  `json:"outbound_routed_openers"`
	ActionOutcomes    []threadOpenActionOutcome `json:"action_outcomes"`
	SkewDeferred      []threadOpenCount         `json:"skew_deferred"`
	TruncatedByLimit  threadOpenTruncated       `json:"truncated_by_limit"`
}

type threadOpenCount struct {
	Session string `json:"session"`
	Count   int    `json:"count"`
}

type threadOpenActionOutcome struct {
	OpenerID string      `json:"opener_id"`
	Key      string      `json:"key"`
	OwedBy   participant `json:"owed_by"`
	State    string      `json:"state"`
	// OwnerQuestion is set for a question to the owner.
	OwnerQuestion *ownerQuestion `json:"owner_question,omitempty"`
}

type threadOpenExpired struct {
	Session string `json:"session"`
	OwedBy  string `json:"owed_by"`
	Count   int    `json:"count"`
}

type threadOpenTruncated struct {
	Limit   int `json:"limit"`
	Omitted int `json:"omitted"`
}

type threadOpenFilter struct {
	owedBy, owedTo, kinds []string
}

func (f threadOpenFilter) match(ob *thread.Obligation) bool {
	return (len(f.kinds) == 0 || slices.Contains(f.kinds, ob.Opener.Kind)) &&
		(len(f.owedBy) == 0 || slices.Contains(f.owedBy, ob.Owner.Handle)) &&
		(len(f.owedTo) == 0 || slices.Contains(f.owedTo, ob.Requester.Handle))
}

// parseParticipants reads an --owed-by or --owed-to list. A value is a local
// handle, or the host/handle form that send --to takes for a bridged agent.
func parseParticipants(raw string) ([]string, error) {
	var out []string
	for _, part := range splitHandleList(raw) {
		value, isHost, err := parseBridgeRecipient(part)
		if err == nil && !isHost {
			value, err = normalizeHandle(part)
		}
		if err != nil {
			return nil, fmt.Errorf("%w (use handle or host/handle)", err)
		}
		out = append(out, value)
	}
	return out, nil
}

func runThreadOpen(args []string) error {
	fs := flag.NewFlagSet("thread open", flag.ContinueOnError)
	common := addCommonFlags(fs)
	allSessions := fs.Bool("all-sessions", false, "Scan every canonical session under the base root")
	includeBase := fs.Bool("include-base", false, "Include base-root mailboxes with --all-sessions")
	owedByFlag := fs.String("owed-by", "", "Comma-separated handles that owe a reply (host/handle for an agent on a bridged host)")
	owedToFlag := fs.String("owed-to", "", "Comma-separated handles that are owed a reply (host/handle for an agent on a bridged host)")
	kindFlag := fs.String("kind", "", "Comma-separated opener kinds: review_request, question, todo")
	maxAgeFlag := fs.String("max-age", fmt.Sprintf("%dd", thread.DefaultObligationMaxAge/(24*time.Hour)), "Ignore openers older than this (e.g. 14d, 36h; 0 = read every file)")
	limitFlag := fs.Int("limit", 0, "List at most N obligations, oldest first, after the whole window is reduced (0 = no limit)")
	schemaFlag := fs.Int("json-schema", 1, "JSON schema version: 1 (requires --json)")
	followFlag := fs.Bool("follow", false, "Follow each listed request and each request routed outside the scan, as trace --follow does")

	usage := usageWithFlags(fs, "amq thread open [--all-sessions] [--include-base] [--owed-by <handles>] [--owed-to <handles>] [--kind <kinds>] [--max-age <dur>] [--follow] [options]",
		"List open review requests, questions, and todos per thread.",
		"An obligation closes when its owner replies with the expected kind, with a closing label, or when its requester settles it.",
		"Read-only: it never moves a message, writes a receipt, or reads a body.",
		"",
		"With --json, a question to the owner has an owner_question object: one_way, state (waiting,",
		"answered, refused, expired) and answer_on, the surfaces known to accept an answer now:",
		"terminal, and chat when amq-remote connects the asking seat. The board is never listed,",
		"because only the running board knows whether it can accept one. A closed or expired",
		"question that was read has its owner_question under coverage.action_outcomes, without",
		"answer_on. A file pruned by --max-age is not read, so its question has no row. Use",
		"--max-age 0 to read every file.",
		"",
		"--follow adds, for each listed request and each request sent to a root outside",
		"the scan (outbound_routed_openers), where it was delivered and drained and whether",
		"a reply came back and was drained, with the result of 'amq trace <id> --follow'.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if flagWasVisited(fs, "json-schema") && !common.JSON {
		return UsageError("--json-schema requires --json")
	}
	if *schemaFlag != 1 {
		return UsageError("--json-schema must be 1")
	}
	if *limitFlag < 0 {
		return UsageError("--limit must be >= 0")
	}
	if *includeBase && !*allSessions {
		return UsageError("--include-base requires --all-sessions")
	}
	maxAge, err := parseMaxAge(*maxAgeFlag)
	if err != nil {
		return UsageError("--max-age: %v", err)
	}
	var filter threadOpenFilter
	if filter.owedBy, err = parseParticipants(*owedByFlag); err != nil {
		return UsageError("--owed-by: %v", err)
	}
	if filter.owedTo, err = parseParticipants(*owedToFlag); err != nil {
		return UsageError("--owed-to: %v", err)
	}
	for _, kind := range splitList(*kindFlag) {
		if !slices.Contains(thread.OpenerKinds, kind) {
			return UsageError("--kind must be one of: %s", strings.Join(thread.OpenerKinds, ", "))
		}
		filter.kinds = append(filter.kinds, kind)
	}

	root := absPath(resolveRoot(common.Root))
	if !dirExists(root) {
		return NotFoundError("root not found at %s", root)
	}
	// Inspection path: a session pin mismatch is reported and the scan goes on.
	if mismatch, err := sessionPinMismatch(root); err != nil {
		_ = writeStderr("warning: %v\n", err)
	} else if mismatch != nil && !isPinnedBaseRoot(root) {
		_ = writeStderr("warning: %s\n", mismatch.Error())
	}

	baseRoot := absPath(baseRootOf(root))
	scanRoots := []thread.ScanRoot{threadOpenScanRoot(root)}
	if *allSessions {
		if baseRoot, err = sessionBaseRoot(root); err != nil {
			return err
		}
		if scanRoots, err = canonicalSessionRoots(baseRoot); err != nil {
			return err
		}
		if *includeBase {
			scanRoots = append([]thread.ScanRoot{{Root: baseRoot}}, scanRoots...)
		}
	}

	now := time.Now().UTC()
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = now.Add(-maxAge)
	}
	result := threadOpenResult{
		Schema:      threadOpenSchema,
		GeneratedAt: now.Format(time.RFC3339),
		BaseRoot:    baseRoot,
		Sessions:    []string{},
		Obligations: []threadOpenObligation{},
		Coverage: threadOpenCoverage{
			MaxAgeSeconds: int64(maxAge / time.Second),
			PrunedFiles:   []threadOpenCount{},
			Skipped:       []threadOpenSkipped{},
		},
	}
	if !cutoff.IsZero() {
		result.Coverage.AssessedSince = cutoff.Format(time.RFC3339)
	}
	for _, scanRoot := range scanRoots {
		result.Sessions = append(result.Sessions, scanRoot.Session)
	}

	scan, red, err := thread.ScanObligations(scanRoots, cutoff, func(path string, parseErr error) error {
		result.Coverage.Skipped = append(result.Coverage.Skipped, threadOpenSkipped{Path: path, Error: parseErr.Error()})
		return nil
	})
	if err != nil {
		return err
	}
	result.Coverage.PrunedFiles = countsBySession(result.Sessions, scan.Pruned)
	result.Coverage.Skipped = append(result.Coverage.Skipped, red.Skipped...)
	result.Coverage.UnresolvedLineage = red.Unresolved
	result.Coverage.Ambiguous = red.Ambiguous
	result.Coverage.OutboundRouted = countsBySession(result.Sessions, red.Outbound)
	result.Coverage.OutboundOpeners = red.OutboundOpeners
	result.Coverage.ActionOutcomes = make([]threadOpenActionOutcome, 0, len(red.Obligations))
	for _, ob := range red.Obligations {
		state := "open"
		if ob.Closed {
			state = "closed"
		}
		result.Coverage.ActionOutcomes = append(result.Coverage.ActionOutcomes, threadOpenActionOutcome{
			OpenerID: ob.Opener.ID,
			Key:      ob.Key,
			OwedBy:   ob.Owner,
			State:    state,
			// Only this list still names a question that is closed or expired.
			OwnerQuestion: ownerQuestionOf(ob),
		})
	}
	result.Coverage.SkewDeferred = countsBySession(result.Sessions, red.Deferred)

	open, expired := report(red, filter)
	result.Coverage.Expired = expired
	result.Coverage.TruncatedByLimit.Limit = *limitFlag
	if *limitFlag > 0 && len(open) > *limitFlag {
		result.Coverage.TruncatedByLimit.Omitted = len(open) - *limitFlag
		open = open[:*limitFlag]
	}
	// Unreachable requesters, from this root's own facts: the .amqrc peers
	// map and whether each configured peer's base root directory exists.
	ownProject, peers, gone := threadOpenPeerFacts(baseRoot)
	chatSeats := ownerChatSeats(scanRoots, open)
	for _, ob := range open {
		row := obligationJSON(ob, now)
		row.RequesterUnreachable = requesterUnreachable(ob, ownProject, peers, gone)
		if row.OwnerQuestion = ownerQuestionOf(ob); row.OwnerQuestion != nil {
			if row.ReplyDestination != nil && !row.RequesterUnreachable {
				row.OwnerQuestion.AnswerOn = append(row.OwnerQuestion.AnswerOn, format.OwnerSurfaceTerminal)
			}
			// amq-remote refuses a chat answer to an older question.
			recent := !ob.Opener.RawTime.Before(now.Add(-thread.DefaultObligationMaxAge))
			if recent && ob.Requester.Session == ob.Owner.Session && chatSeats[ob.Requester] {
				row.OwnerQuestion.AnswerOn = append(row.OwnerQuestion.AnswerOn, format.OwnerSurfaceChat)
			}
		}
		result.Obligations = append(result.Obligations, row)
	}
	if *followFlag {
		result.Follow = followOpeners(scanRoots, scan.Entries, open, red.OutboundOpeners)
	}

	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	return writeThreadOpenText(result)
}

// followOpeners follows each listed opener, then each routed opener, once,
// from the scan root that holds its sender's outbox copy.
func followOpeners(scanRoots []thread.ScanRoot, entries []thread.Entry, open []*thread.Obligation, routed []thread.RoutedOpener) []traceFollow {
	rootOf := map[string]string{}
	for _, r := range scanRoots {
		rootOf[r.Session] = r.Root
	}
	byID := map[string]*thread.Entry{}
	for i := range entries {
		byID[entries[i].ID] = &entries[i]
	}
	ids := []string{}
	for _, ob := range open {
		ids = append(ids, ob.Opener.ID)
	}
	for _, r := range routed {
		ids = append(ids, r.ID)
	}
	f := newFollower()
	defer f.Close()
	out := []traceFollow{}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, followOpener(f, byID[id], id, rootOf))
	}
	return out
}

func followOpener(f *follower, entry *thread.Entry, id string, rootOf map[string]string) traceFollow {
	if entry != nil {
		for _, occ := range entry.Occurrences {
			root, ok := rootOf[occ.Session]
			if !ok || occ.Dir != fsq.MailboxOutboxSent || occ.Agent != entry.From {
				continue
			}
			return f.follow(followedMessage{
				ID: entry.ID, From: entry.From, Kind: entry.Kind, To: entry.To,
				ReplyTo: entry.ReplyTo, ReplyProject: entry.ReplyProject, Root: root,
			})
		}
	}
	return traceFollow{
		MessageID: id, Status: "unknown", Detail: "no sender outbox copy in the scanned roots",
		Searched: []followRoot{}, Recipients: []followRecipient{},
	}
}

// threadOpenScanRoot is the root thread open scans without --all-sessions.
func threadOpenScanRoot(root string) thread.ScanRoot {
	session := ""
	if root != absPath(baseRootOf(root)) {
		session = sessionName(root)
	}
	return thread.ScanRoot{Session: session, Root: root}
}

// historyIDs returns all storage names by which a message participates in
// history retention. Bridged messages retain their header ID but use a
// transfer-derived occurrence filename and receipt name.
func historyIDs(scan thread.ScanResult) map[string]string {
	ids := map[string]string{}
	for _, entry := range scan.Entries {
		for _, occurrence := range entry.Occurrences {
			ids[filepath.Clean(occurrence.Path)] = entry.ID
			ids[fsq.HistoryID(filepath.Base(occurrence.Path))] = entry.ID
		}
	}
	return ids
}

func historyID(path string, ids map[string]string) string {
	if id, ok := ids[absPath(path)]; ok {
		return id
	}
	return fsq.HistoryID(filepath.Base(path))
}

// openObligationIDs are the ids of the openers that `thread open --max-age 0`
// lists as open under root, and of every message whose refs name one: a
// reply that acknowledges an opener decides its state. As in amq owner list,
// a missing earlier message counts as settled, so an open request whose
// earlier message was removed is open too, and the message that closed a
// request still closes it. A message whose header does not parse is included
// too: its obligation is unknown and it belongs to dead-letter handling.
// closers maps the id of each message on the path that closed an obligation
// under root (the closing message and its direct parents up to the opener) to
// the ids of those openers. The ids hold storage occurrences as well as
// header IDs.
func openObligationIDs(root string) (scan thread.ScanResult, ids map[string]bool, closers map[string][]string, err error) {
	ids, closers = map[string]bool{}, map[string][]string{}
	scan, err = thread.CollectAll([]thread.ScanRoot{threadOpenScanRoot(root)}, time.Time{}, nil, func(path string, _ error) error {
		ids[strings.TrimSuffix(filepath.Base(path), ".md")] = true
		return nil
	})
	if err != nil {
		return thread.ScanResult{}, nil, nil, err
	}
	held := map[string]bool{}
	for _, e := range scan.Entries {
		held[e.ID] = true
	}
	red := thread.ReduceObligations(nil, scan.Entries, time.Time{}, func(id string) bool { return !held[id] })
	parent := map[string]string{}
	for _, entry := range scan.Entries {
		if n := len(entry.Refs); n > 0 {
			parent[entry.ID] = entry.Refs[n-1]
		}
	}
	for _, ob := range red.Obligations {
		if ob.Open() {
			ids[ob.Opener.ID] = true
			continue
		}
		if !ob.Closed || ob.ClosedBy == nil {
			continue
		}
		seen := map[string]bool{}
		for id := ob.ClosedBy.ID; id != "" && id != ob.Opener.ID && !seen[id]; id = parent[id] {
			seen[id] = true
			closers[id] = append(closers[id], ob.Opener.ID)
		}
	}
	aliases := historyIDs(scan)
	var replies []string
	for _, entry := range scan.Entries {
		for _, ref := range entry.Refs {
			if ids[ref] {
				replies = append(replies, entry.ID)
				break
			}
		}
	}
	for _, id := range replies {
		ids[id] = true
	}
	headerIDs := make(map[string]bool, len(ids))
	for id := range ids {
		headerIDs[id] = true
	}
	for name, id := range aliases {
		if headerIDs[id] {
			ids[name] = true
		}
		if _, ok := closers[id]; ok {
			closers[name] = closers[id]
		}
	}
	return scan, ids, closers, nil
}

// report returns the obligations filter keeps that are still open, oldest
// opener first, and the expired ones counted per owner.
func report(red *thread.Reduction, filter threadOpenFilter) ([]*thread.Obligation, []threadOpenExpired) {
	open := []*thread.Obligation{}
	expiredCount := map[[2]string]int{}
	for _, ob := range red.Obligations {
		if !filter.match(ob) {
			continue
		}
		if ob.Expired {
			expiredCount[[2]string{ob.Owner.Session, ob.Owner.Handle}]++
			continue
		}
		if ob.Open() {
			open = append(open, ob)
		}
	}
	sort.SliceStable(open, func(i, j int) bool {
		a, b := open[i].Opener.RawTime, open[j].Opener.RawTime
		if !a.Equal(b) {
			return a.Before(b)
		}
		return open[i].Key < open[j].Key
	})
	expired := []threadOpenExpired{}
	for k, count := range expiredCount {
		expired = append(expired, threadOpenExpired{Session: k[0], OwedBy: k[1], Count: count})
	}
	sort.Slice(expired, func(i, j int) bool {
		if expired[i].Session != expired[j].Session {
			return expired[i].Session < expired[j].Session
		}
		return expired[i].OwedBy < expired[j].OwedBy
	})
	return open, expired
}

// completionRecipe is the owner message that closes an opener of the kind.
func completionRecipe(openerKind string) threadOpenRecipe {
	kind, labels := thread.ClosingReply(openerKind)
	return threadOpenRecipe{Kind: kind, Labels: labels}
}

func obligationJSON(ob *thread.Obligation, now time.Time) threadOpenObligation {
	opener := ob.Opener
	owedByKind := "agent"
	if ob.Owner.Handle == reservedHumanHandle {
		owedByKind = "human"
	}
	out := threadOpenObligation{
		Key:    ob.Key,
		Thread: opener.Thread,
		Opener: threadOpenOpener{
			ID:           opener.ID,
			Kind:         opener.Kind,
			From:         opener.From,
			To:           nonNil(opener.To),
			ReplyTo:      opener.ReplyTo,
			ReplyProject: opener.ReplyProject,
			FromProject:  opener.FromProject,
			ReplyBy:      opener.ReplyBy,
			Subject:      opener.Subject,
			Created:      opener.Created,
			Priority:     opener.Priority,
			Labels:       nonNil(opener.Labels),
		},
		OwedBy:      ob.Owner,
		OwedByKind:  owedByKind,
		OwedTo:      ob.Requester,
		State:       ob.State,
		NewsBy:      opener.NewsBy,
		Completion:  completionRecipe(opener.Kind),
		Acknowledge: threadOpenRecipe{Kind: format.KindStatus, Labels: []string{}, Notify: format.NotifyPassive},
		AgeSeconds:  int64(now.Sub(opener.RawTime) / time.Second),
	}
	if opener.NewsBy != "" {
		out.OwnerReplied = &ob.OwnerReplied
	}
	if dest, err := thread.ReplyDestination(ob); err != nil {
		out.ReplyDestinationError = err.Error()
	} else {
		out.ReplyDestination = dest
	}
	if ob.Last != nil {
		out.LastActivity = &threadOpenActivity{ID: ob.Last.ID, Kind: ob.Last.Kind, From: ob.Last.From, Created: ob.Last.Created}
	}
	return out
}

// threadOpenPeerFacts reads this root's own .amqrc: the project name, the
// peer names, and the peer names whose configured base root directory does
// not exist. All are local facts; no peer state is read.
func threadOpenPeerFacts(baseRoot string) (project string, peers, gone map[string]bool) {
	peers, gone = map[string]bool{}, map[string]bool{}
	project, peerPaths := envProjectAndPeers(baseRoot)
	for name, path := range peerPaths {
		peers[name] = true
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			gone[name] = true
		}
	}
	return project, peers, gone
}

// requesterUnreachable reports whether an obligation's requester project
// cannot be routed to from this project: the project is absent from the
// peers map, or is a peer whose base root directory is gone. This project's
// own requests and requesters with no project are never unreachable.
func requesterUnreachable(ob *thread.Obligation, project string, peers, gone map[string]bool) bool {
	requester := strings.TrimSpace(ob.Requester.Project)
	if requester == "" {
		requester = strings.TrimSpace(ob.Opener.ReplyProject)
	}
	if requester == "" || requester == project {
		return false
	}
	return !peers[requester] || gone[requester]
}

func writeThreadOpenText(result threadOpenResult) error {
	if len(result.Obligations) == 0 {
		if err := writeStdoutLine("No open obligations."); err != nil {
			return err
		}
	}
	for _, ob := range result.Obligations {
		subject := ob.Opener.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		age := (time.Duration(ob.AgeSeconds) * time.Second).Round(time.Minute)
		line := fmt.Sprintf("%s  %s owes %s  %s  %s", age, participantLabel(ob.OwedBy), participantLabel(ob.OwedTo), ob.Opener.Kind, ob.State)
		if ob.RequesterUnreachable {
			line += "  (requester unreachable)"
		}
		if err := writeStdout("%s  %s\n", line, subject); err != nil {
			return err
		}
	}
	for _, follow := range result.Follow {
		if err := writeStdout("request %s:\n", follow.MessageID); err != nil {
			return err
		}
		if err := writeFollowText(follow); err != nil {
			return err
		}
	}
	cov := result.Coverage
	for _, exp := range cov.Expired {
		if err := writeStdout("expired: %s owes %d older than the cutoff\n", participantLabel(participant{Session: exp.Session, Handle: exp.OwedBy}), exp.Count); err != nil {
			return err
		}
	}
	for _, pruned := range cov.PrunedFiles {
		if err := writeStdout("pruned: %d files in %s older than the cutoff were not read\n", pruned.Count, sessionLabel(pruned.Session)); err != nil {
			return err
		}
	}
	for _, routed := range cov.OutboundRouted {
		if err := writeStdout("routed: %d requests from %s went to a root outside the scan\n", routed.Count, sessionLabel(routed.Session)); err != nil {
			return err
		}
	}
	for _, un := range cov.UnresolvedLineage {
		if err := writeStdout("unresolved: %s from %s refers to missing %s\n", un.ID, un.From, un.MissingRef); err != nil {
			return err
		}
	}
	// Ambiguous replies are one line per (sender, reason) with a count;
	// the JSON expansion carries each reply. See brief thread-settle ruling 1.
	batchAmbiguous := map[string]int{}
	var ambOrder []string
	for _, amb := range cov.Ambiguous {
		if _, seen := batchAmbiguous[amb.From]; !seen {
			ambOrder = append(ambOrder, amb.From)
		}
		batchAmbiguous[amb.From]++
	}
	for _, sender := range ambOrder {
		if err := writeStdout("ambiguous: %d messages from %s without refs (see --json)\n", batchAmbiguous[sender], sender); err != nil {
			return err
		}
	}
	if cov.TruncatedByLimit.Omitted > 0 {
		if err := writeStdout("limit: %d more not shown\n", cov.TruncatedByLimit.Omitted); err != nil {
			return err
		}
	}
	for _, skip := range cov.Skipped {
		if err := writeStderr("warning: skipping unreadable message %s: %s\n", skip.Path, skip.Error); err != nil {
			return err
		}
	}
	return nil
}

func participantLabel(p participant) string {
	label := p.Handle
	if p.Session != "" {
		label += "@" + p.Session
	}
	if p.Project != "" {
		label += " (" + p.Project + ")"
	}
	return label
}

func sessionLabel(session string) string {
	if session == "" {
		return "the base root"
	}
	return session
}

func countsBySession(sessions []string, counts map[string]int) []threadOpenCount {
	out := []threadOpenCount{}
	for _, session := range sessions {
		if counts[session] > 0 {
			out = append(out, threadOpenCount{Session: session, Count: counts[session]})
		}
	}
	return out
}

// projectScanRoots returns the base root first, then every session root.
func projectScanRoots(base string) ([]thread.ScanRoot, error) {
	sessions, err := canonicalSessionRoots(base)
	if err != nil {
		return nil, err
	}
	return append([]thread.ScanRoot{{Root: base}}, sessions...), nil
}

// canonicalSessionRoots lists the canonical sessions under base, sorted by
// name, as amq session list reports them.
func canonicalSessionRoots(base string) ([]thread.ScanRoot, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	roots := []thread.ScanRoot{}
	for _, entry := range entries {
		item, _, skip := classifySessionChild(base, entry.Name())
		if skip || item.Kind != sessionKindCanonical {
			continue
		}
		roots = append(roots, thread.ScanRoot{Session: item.Name, Root: item.Path})
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].Session < roots[j].Session })
	return roots, nil
}

// parseMaxAge accepts a Go duration or a whole number of days ("14d"). Zero
// disables the cutoff.
func parseMaxAge(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "0" {
		return 0, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", raw)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(raw); err != nil {
			return 0, err
		}
	}
	if d < 0 {
		return 0, fmt.Errorf("must be >= 0")
	}
	return d, nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
