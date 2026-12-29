package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const threadSettleSchema = "amq/thread-settle/v1"

type threadSettleGroup struct {
	Thread       string
	Requester    string
	OwnerProject string
	OwnerSession string
	OwnerHandle  string
	Anchor       *thread.Obligation
	Openers      []*thread.Obligation
}

type threadSettleResult struct {
	Schema           string                  `json:"schema"`
	GeneratedAt      string                  `json:"generated_at"`
	DryRun           bool                    `json:"dry_run"`
	OlderThanSeconds int64                   `json:"older_than_seconds"`
	Settled          []threadSettleEntryJSON `json:"settled"`
	Kept             int                     `json:"kept"`
	Failed           []threadSettleEntryJSON `json:"-"`
}

type threadSettleEntryJSON struct {
	Thread    string               `json:"thread"`
	OwedBy    *reportParticipant   `json:"owed_by"`
	Through   threadOpenObligation `json:"through"`
	Count     int                  `json:"count"`
	OpenerIDs []string             `json:"opener_ids"`
	MessageID string               `json:"message_id"`
}

// runThreadSettle implements `amq thread settle`: the requester sends one
// decision per (thread, owner) named by SettledThrough, closing its own open
// requests to that owner in that thread that are at least --older-than old.
func runThreadSettle(args []string) error {
	return runThreadSettleWithOptions(args, threadSettleOptions{})
}

type threadSettleOptions struct {
	scanAll bool
	collect *threadSettleResult
}

func runThreadSettleWithOptions(args []string, options threadSettleOptions) error {
	fs := flag.NewFlagSet("thread settle", flag.ContinueOnError)
	common := addCommonFlags(fs)
	staleResolvedFlag := fs.Bool("stale-resolved", false, "Close requests whose bound tracker work is already done or merged")
	olderThanFlag := fs.String("older-than", "", "")
	owedByFlag := fs.String("owed-by", "", "Restrict to these owner handles (host/handle for an agent on a bridged host)")
	threadFlag := fs.String("thread", "", "Restrict to one thread id")
	dryRunFlag := fs.Bool("dry-run", false, "Report but do not send markers")
	requesterFlag := fs.String("requester", "", "Withdraw this requester's asks; requires --me user")
	allRequestersFlag := fs.Bool("all-requesters", false, "Withdraw every requester's asks to one --owed-by handle; requires --me user")
	yesFlag := fs.Bool("yes", false, "Write the withdrawals selected by --all-requesters; otherwise preview only")
	successorID := fs.String("superseded-by", "", "Newer request or owner chat message replacing the selected request")
	reasonFlag := fs.String("reason", "", "Reason for a withdrawal or replacement")
	jsonSchemaFlag := fs.Int("json-schema", 0, "JSON schema 1")
	// --me is provided by addCommonFlags.
	fsUsage := usageWithFlags(fs, "amq thread settle [--older-than <dur>] [--superseded-by <message-id>] [--owed-by <handles>] [--thread <id>] [--dry-run] [--json] [--me user --requester <h> --reason <text>] [--me user --owed-by <h> --all-requesters --reason <text> [--yes]] [--root <path>] | --stale-resolved [--owed-by <handles>] [--dry-run] [--json]",
		"With --stale-resolved, reply to each board request already resolved by done or merged work, closing only that exact obligation. Other owners' commands are reported as not yours. The published board request projection is read only through the amq-board companion (missing or incompatible amq-board refuses with exit 6); write authorization and delivery remain reply's.",
		"Without --stale-resolved, send one decision labelled settled-through from me to each owner of my open requests older than the bound, per (thread, owner). An explicit --requester requires --me user to withdraw that requester's asks in one --thread. Without --requester, preserve ordinary self-settlement. Selection is one scanned root. A follow-up timer on the anchor cancels with the marker; any other pending true timer still fires. The passive marker does not wake the owner.",
		"Ordinary requesters settle only their own asks; --requester for a different handle requires --me user and otherwise exits 2.",
		"Owner withdrawal: amq thread settle --me user --requester <handle> --thread <id> --older-than 0 --reason 'both seats retired' [--owed-by <owner>].",
		"Bulk owner withdrawal: amq thread settle --me user --owed-by <handle> --all-requesters --reason '<reason>'. This defaults to a dry run listing requester, thread, opener and age; add --yes to write one withdrawal per requester/thread/owner group.",
		"This withdraws the request; it does not answer/complete it or infer seat death. Reason is required (max 1,024 characters). Records are context.settled_for and context.settlement_reason. Withdrawal bodies include the reason; chat-settlement markers keep it in context only; thread and trace display it.",
		"Use --thread <id> --superseded-by <new-request-id> --reason <text> to link a withdrawal to a newer request from the same requester in this root. The successor can have a different thread or recipient. Replacement defaults --older-than to 0.",
		"An owner terminal can settle one question owed to user with --me user --requester <handle> --thread <id> --superseded-by <owner-message-id> --reason <text>. The owner message must be newer than the question and addressed to the requester. The marker records context.settled_in_chat; board and Buzz show 'settled in chat', and a late plain Buzz reply keeps main's answer-linked closing reply.",
		"Reassignment is a new request, not automatic transfer. Only the existing owner-terminal authority may act as user.")
	if handled, err := parseFlags(fs, args, fsUsage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if options.collect != nil {
		common.JSON = true
	}
	if *jsonSchemaFlag != 0 && !common.JSON {
		return UsageError("--json-schema requires --json")
	}
	if *jsonSchemaFlag != 0 && *jsonSchemaFlag != 1 {
		return UsageError("--json-schema must be 1")
	}
	replacing := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "superseded-by" {
			replacing = true
		}
	})
	if *allRequestersFlag {
		if *requesterFlag != "" || *threadFlag != "" || replacing || *staleResolvedFlag || strings.TrimSpace(*owedByFlag) == "" {
			return UsageError("--all-requesters requires exactly one --owed-by handle and cannot be combined with --requester, --thread, --superseded-by or --stale-resolved")
		}
		if *yesFlag && *dryRunFlag {
			return UsageError("--yes cannot be combined with --dry-run")
		}
		if *olderThanFlag == "" {
			*olderThanFlag = "0"
		}
	} else if *yesFlag {
		return UsageError("--yes requires --all-requesters")
	}
	if replacing {
		if *successorID == "" || fsq.ValidateMessageFilename(*successorID+".md") != nil ||
			*threadFlag == "" || strings.TrimSpace(*reasonFlag) == "" || len(strings.TrimSpace(*reasonFlag)) > 1024 {
			return UsageError("--superseded-by requires a message ID, --thread and a non-empty --reason of at most 1024 bytes")
		}
		if *olderThanFlag == "" {
			*olderThanFlag = "0"
		}
	}
	if *staleResolvedFlag {
		if *olderThanFlag != "" || *threadFlag != "" || *requesterFlag != "" || replacing || strings.TrimSpace(*reasonFlag) != "" || *jsonSchemaFlag != 0 {
			return UsageError("--stale-resolved cannot be combined with --older-than, --thread, --requester, --superseded-by, --reason or --json-schema")
		}
		return runStaleResolvedSettlements(common, *owedByFlag, *dryRunFlag)
	}
	if strings.TrimSpace(*olderThanFlag) == "" {
		return UsageError("--older-than is required; 0 means every open request")
	}
	bound, err := parseMaxAge(*olderThanFlag)
	if err != nil {
		return UsageError("--older-than: %v", err)
	}
	allowedOwners := map[string]bool{}
	if *owedByFlag != "" {
		parsed, err := parseParticipants(*owedByFlag)
		if err != nil {
			return UsageError("--owed-by: %v", err)
		}
		if *allRequestersFlag && len(parsed) != 1 {
			return UsageError("--all-requesters requires exactly one --owed-by handle")
		}
		for _, h := range parsed {
			allowedOwners[h] = true
		}
	}
	var threadMatch = func(t string) bool { return true }
	if *threadFlag != "" {
		threadMatch = func(t string) bool { return t == *threadFlag }
	}
	me := common.Me
	if err := requireMe(me); err != nil {
		return err
	}
	me, err = normalizeHandle(me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	if err := guardReservedOwnerHandle(me); err != nil {
		return err
	}
	ownerWrite := !*dryRunFlag && (!*allRequestersFlag || *yesFlag)
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(resolveRoot(common.Root), me); err != nil {
			return err
		}
	}
	requesterHandle := me
	ownerWithdrawal := me == thread.HumanHandle && ((*requesterFlag != "" && *requesterFlag != me) || *allRequestersFlag)
	reason := strings.TrimSpace(*reasonFlag)
	if *requesterFlag != "" && *requesterFlag != me && me != thread.HumanHandle {
		return UsageError("--requester other than --me requires --me user")
	}
	if *allRequestersFlag && me != thread.HumanHandle {
		return UsageError("--all-requesters requires --me user")
	}
	if ownerWithdrawal {
		if !*allRequestersFlag {
			if err := fsq.ValidateHandle(*requesterFlag); err != nil {
				return UsageError("owner withdrawal requires --requester: %v", err)
			}
			if *threadFlag == "" {
				return UsageError("owner withdrawal requires --thread")
			}
			requesterHandle = *requesterFlag
		}
		if len(reason) > 1024 {
			return UsageError("--reason must not exceed 1024 characters")
		}
		if reason == "" {
			return UsageError("owner withdrawal requires non-empty --reason")
		}
	} else if reason != "" && !replacing {
		return UsageError("--reason requires --superseded-by or owner withdrawal with --me user --requester")
	}
	warnAboutSecretText(reason, "reason")
	root := absPath(resolveRoot(common.Root))
	if !dirExists(root) {
		return NotFoundError("root not found at %s", root)
	}
	if me == reservedHumanHandle && ownerWrite {
		if err := guardOwnerProofWrite(root, me); err != nil {
			return err
		}
	}
	// thread settle writes decision markers: admit once for the whole run.
	// --dry-run mutates nothing and skips admission.
	var admission *zapgate.Handle
	if !*dryRunFlag {
		var err error
		admission, err = admitZapGate(root)
		if err != nil {
			return err
		}
		defer admission.Release()
	}
	scanRoots := []thread.ScanRoot{threadOpenScanRoot(root)}
	// The caller as a participant of the scanned root. A request is the
	// caller's only when its requester is this whole value: an agent of
	// another project or session with the same handle is someone else.
	mine := thread.Participant{Session: scanRoots[0].Session, Handle: requesterHandle}
	now := time.Now().UTC()
	// Settle within the default window used by thread open unless an internal
	// lifecycle caller explicitly requests all history.
	cutoff := now.Add(-thread.DefaultObligationMaxAge)
	if options.scanAll {
		cutoff = time.Time{}
	}
	scan, red, err := thread.ScanObligations(scanRoots, cutoff, func(path string, _ error) error { return nil })
	if err != nil {
		return err
	}
	var successor *thread.Entry
	chatSettlement := false
	if replacing {
		for _, ob := range red.Obligations {
			if ob.Opener.ID == *successorID && ob.Requester == mine {
				successor = ob.Opener
				break
			}
		}
		if successor == nil && ownerWithdrawal {
			for i := range scan.Entries {
				if scan.Entries[i].ID == *successorID {
					ownerMessage, readErr := thread.ReadOwnerChatMessage(scanRoots, *successorID)
					if readErr != nil {
						return UsageError("--superseded-by: %v", readErr)
					}
					successor = &ownerMessage
					chatSettlement = true
					break
				}
			}
		}
		if successor == nil {
			return UsageError("--superseded-by must name a request from %s or, for an owner withdrawal, an owner chat message in this root", requesterHandle)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	deliveryFS, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryFS.Close() }()
	pruneOpenRows := func(ob *thread.Obligation) bool {
		if !ob.Open() {
			return false
		}
		// The marker is delivered into this root, so an owner outside it
		// is not reached and its rows are not selected.
		if (!*allRequestersFlag && ob.Requester != mine) || ob.Requester.Project != mine.Project || ob.Requester.Session != mine.Session || ob.Owner.Project != mine.Project || ob.Owner.Session != mine.Session || !threadMatch(ob.Opener.Thread) {
			return false
		}
		if len(allowedOwners) > 0 && !allowedOwners[ob.Owner.Handle] {
			return false
		}
		return true
	}
	// One pass: bucket matching rows by (thread, owner) and count the kept
	// ones (newer than the bound).
	groups := map[string]*threadSettleGroup{}
	var result threadSettleResult
	result.Schema = threadSettleSchema
	result.GeneratedAt = now.Format(time.RFC3339)
	result.DryRun = *dryRunFlag || (*allRequestersFlag && !*yesFlag)
	result.OlderThanSeconds = int64(bound / time.Second)
	result.Settled = []threadSettleEntryJSON{}
	var originalID string
	for _, ob := range red.Obligations {
		if !pruneOpenRows(ob) || (successor != nil && ob.Opener.ID == successor.ID) {
			continue
		}
		if bound > 0 && now.Sub(ob.Opener.RawTime) < bound {
			result.Kept++
			continue
		}
		if successor != nil {
			if chatSettlement && (ob.Owner.Handle != thread.HumanHandle || !thread.ValidChatSettlement(ob.Opener, successor)) {
				return UsageError("--superseded-by must name a newer owner chat message for a question owed to user")
			}
			if !chatSettlement && !thread.ValidSuccessor(ob.Opener, successor) {
				return UsageError("--superseded-by must name a newer request from the same requester")
			}
			if originalID != "" && originalID != ob.Opener.ID {
				return UsageError("replacement matches multiple requests; narrow --thread, --owed-by or --older-than")
			}
			originalID = ob.Opener.ID
		}
		key := ob.Requester.Handle + "\x00" + ob.Opener.Thread + "\x00" + ob.Owner.Project + "\x00" + ob.Owner.Session + "\x00" + ob.Owner.Handle
		if groups[key] == nil {
			groups[key] = &threadSettleGroup{
				Thread:       ob.Opener.Thread,
				Requester:    ob.Requester.Handle,
				OwnerProject: ob.Owner.Project,
				OwnerSession: ob.Owner.Session,
				OwnerHandle:  ob.Owner.Handle,
			}
		}
		g := groups[key]
		if g.Anchor == nil || lessEntries(g.Anchor.Opener, ob.Opener) {
			g.Anchor = ob
		}
		g.Openers = append(g.Openers, ob)
	}
	if replacing && originalID == "" {
		return UsageError("replacement requires an open request distinct from its successor")
	}
	sortingKeys := make([]string, 0, len(groups))
	for key := range groups {
		sortingKeys = append(sortingKeys, key)
	}
	sort.Strings(sortingKeys)
	queue := endpointQueue{root: deliveryFS, decls: roster.For(root, classifyRoot(root))}
	owners := make([]string, 0, len(sortingKeys))
	for _, key := range sortingKeys {
		// As in send, roster peer rules cover local recipients only.
		if _, bridged, _ := parseBridgeRecipient(groups[key].OwnerHandle); !bridged {
			owners = append(owners, groups[key].OwnerHandle)
		}
	}
	if err := checkEndpointSendPeers(queue, me, defaultMe(), queue, false, owners...); err != nil {
		return err
	}
	var firstErr error
	for _, key := range sortingKeys {
		g := groups[key]
		anc := g.Anchor
		// `anc.Opener` is the newest row at least the bound; that's the anchor.
		openerIDs := make([]string, 0, len(g.Openers))
		slices.SortFunc(g.Openers, func(a, b *thread.Obligation) int {
			if lessEntries(a.Opener, b.Opener) {
				return -1
			}
			if lessEntries(b.Opener, a.Opener) {
				return 1
			}
			return 0
		})
		for _, ob := range g.Openers {
			openerIDs = append(openerIDs, ob.Opener.ID)
		}
		subject := fmt.Sprintf("Settled: %d %s through %q", len(g.Openers), pluralRequest(len(g.Openers)), anc.Opener.Subject)
		body := fmt.Sprintf("These requests from %s need nothing more from you; each one in this thread up to and including %s is closed.\n", g.Requester, anc.Opener.ID)
		var context map[string]any
		if ownerWithdrawal {
			if chatSettlement {
				body = fmt.Sprintf("Owner settled in chat.\n\n%s", body)
			} else {
				body = fmt.Sprintf("Owner withdrawn by user: %s\n\n%s", reason, body)
			}
			context = map[string]any{thread.SettledForContextKey: g.Requester, "settlement_reason": reason}
		}
		if chatSettlement {
			context[thread.SettledInChat] = successor.ID
		} else if successor != nil {
			if context == nil {
				context = map[string]any{"settlement_reason": reason}
			}
			context[thread.SupersededBy] = successor.ID
		}
		for _, ob := range g.Openers {
			body += fmt.Sprintf("%s  %s  %s\n", ob.Opener.ID, ob.Opener.Kind, ob.Opener.Subject)
		}
		to := participantLabel(participant{Session: g.OwnerSession, Handle: g.OwnerHandle})
		text := fmt.Sprintf("settled %d %s to %s in %s through %s (%q) as %%s",
			len(g.Openers), pluralRequest(len(g.Openers)), to, anc.Opener.Thread, anc.Opener.ID, anc.Opener.Subject)
		entry := threadSettleEntryJSON{
			Thread:    g.Thread,
			OwedBy:    &reportParticipant{Project: g.OwnerProject, Session: g.OwnerSession, Handle: g.OwnerHandle},
			Through:   obligationJSON(anc, time.Now()),
			Count:     len(g.Openers),
			OpenerIDs: openerIDs,
		}
		if result.DryRun {
			if !common.JSON {
				if *allRequestersFlag {
					for _, ob := range g.Openers {
						_ = writeStdout("would settle request from %s to %s in %s: opener %s, age %s\n", g.Requester, to, ob.Opener.Thread, ob.Opener.ID, time.Duration(now.Sub(ob.Opener.RawTime)).Round(time.Second))
					}
				} else {
					_ = writeStdout("would settle %d %s to %s in %s through %s (%q)\n", len(g.Openers), pluralRequest(len(g.Openers)), to, anc.Opener.Thread, anc.Opener.ID, anc.Opener.Subject)
				}
			}
			result.Settled = append(result.Settled, entry)
			continue
		}
		targetHost, bridged, err := parseBridgeRecipient(anc.Owner.Handle)
		if !bridged || err != nil {
			targetHost = ""
		}
		msgID := ""
		publish := func() error {
			message := outgoingMessage{
				deliveryFS:   deliveryFS,
				sourceFS:     deliveryFS,
				deliveryRoot: root,
				sourceRoot:   root,
				targetHost:   targetHost,
				verb:         "settled",
				me:           me,
				recipients:   []string{anc.Owner.Handle},
				thread:       anc.Opener.Thread,
				subject:      subject,
				body:         body,
				refs:         append(append([]string{}, anc.Opener.Refs...), anc.Opener.ID),
				kind:         format.KindDecision,
				priority:     format.PriorityLow,
				labels:       []string{thread.SettledThrough},
				context:      context,
				notify:       format.NotifyPassive,
				outID:        &msgID,
				silent:       true,
				admission:    admission,
			}
			outcome, err := sendOutgoingAuthorized(message)
			return reportOutgoing(message, outcome, err)
		}
		if ownerWithdrawal {
			beforeThreadSettleReplyLock()
			err = thread.WithObligationReplyLock(deliveryFS, anc.Opener.ID, func() error {
				closedID, checkErr := threadSettleClosedOpener(root, g.Openers, options.scanAll)
				if checkErr != nil {
					return checkErr
				}
				if closedID != "" {
					return UsageError("request %s is already closed", closedID)
				}
				return publish()
			})
		} else {
			err = publish()
		}

		if err != nil {
			result.Failed = append(result.Failed, entry)
			_ = writeStderr("settle %s: %v\n", strings.TrimSuffix(text, " as %s"), err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		entry.MessageID = msgID
		entry.Through = obligationJSON(anc, time.Now())
		result.Settled = append(result.Settled, entry)
		if !common.JSON {
			if *allRequestersFlag {
				for _, ob := range g.Openers {
					_ = writeStdout("settled request from %s to %s in %s: opener %s as %s\n", g.Requester, to, ob.Opener.Thread, ob.Opener.ID, msgID)
				}
			} else {
				_ = writeStdout("%s\n", fmt.Sprintf(text, msgID))
			}
		}
	}
	if len(result.Settled) == 0 && firstErr == nil {
		if !common.JSON {
			_ = writeStdout("Nothing to settle.\n")
		}
	}
	if common.JSON {
		if options.collect != nil {
			*options.collect = result
			return firstErr
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			if firstErr != nil {
				return errors.Join(firstErr, err)
			}
			return err
		}
		return firstErr
	}
	if result.Kept > 0 {
		_ = writeStdout("kept: %d %s newer than %s\n", result.Kept, pluralRequest(result.Kept), *olderThanFlag)
	}
	return firstErr
}

// beforeThreadSettleReplyLock is a crash-point seam for lock-order tests.
// Production leaves it empty.
var beforeThreadSettleReplyLock = func() {}

// threadSettleClosedOpener re-reads one withdrawal group in a single scan
// under the reply lock. A missing record fails closed before any marker.
func threadSettleClosedOpener(root string, anchors []*thread.Obligation, scanAll bool) (string, error) {
	now := time.Now().UTC()
	cutoff := now.Add(-thread.DefaultObligationMaxAge)
	if scanAll {
		cutoff = time.Time{}
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{threadOpenScanRoot(root)}, cutoff, func(path string, _ error) error { return nil })
	if err != nil {
		return "", err
	}
	open := make(map[string]bool, len(reduced.Obligations))
	for _, current := range reduced.Obligations {
		open[current.Key] = current.Open()
	}
	for _, anchor := range anchors {
		isOpen, found := open[anchor.Key]
		if !found {
			return "", UsageError("request %s has no obligation; refusing settlement", anchor.Opener.ID)
		}
		if !isOpen {
			return anchor.Opener.ID, nil
		}
	}
	return "", nil
}

// pluralRequest is `request`/`requests` for the printed case lines.
func pluralRequest(n int) string {
	if n == 1 {
		return "request"
	}
	return "requests"
}

// lessEntries is the (created, id) ordering planner used by Reduction.
func lessEntries(a, b *thread.Entry) bool {
	if !a.RawTime.Equal(b.RawTime) {
		return a.RawTime.Before(b.RawTime)
	}
	return a.ID < b.ID
}

var _ = errors.Is // used where errors.As wraps callers

// reportParticipant mirrors thread.Open's participant shape (only fields we print).
type reportParticipant struct {
	Project string `json:"project,omitempty"`
	Session string `json:"session"`
	Handle  string `json:"handle"`
}
