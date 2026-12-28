package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type listItem struct {
	ID       string   `json:"id"`
	From     string   `json:"from"`
	Subject  string   `json:"subject"`
	Thread   string   `json:"thread"`
	Created  string   `json:"created"`
	ReplyBy  string   `json:"reply_by,omitempty"`
	Box      string   `json:"box"`
	Path     string   `json:"path"`
	Notify   string   `json:"notify,omitempty"`
	Priority string   `json:"priority,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Labels   []string `json:"labels,omitempty"`
	// Body is set only by --include-body; an empty body is an empty string.
	Body    *string   `json:"body,omitempty"`
	SortKey time.Time `json:"-"`
}

func newListItem(header format.Header, box, path string) listItem {
	item := listItem{
		ID:       header.ID,
		From:     header.From,
		Subject:  header.Subject,
		Thread:   header.Thread,
		Created:  header.Created,
		ReplyBy:  header.ReplyBy,
		Box:      box,
		Path:     path,
		Notify:   header.Notify,
		Priority: header.Priority,
		Kind:     header.Kind,
		Labels:   header.Labels,
	}
	if ts, err := time.Parse(time.RFC3339Nano, header.Created); err == nil {
		item.SortKey = ts
	}
	return item
}

func (l listItem) GetCreated() string {
	return l.Created
}

func (l listItem) GetID() string {
	return l.ID
}

func (l listItem) GetRawTime() time.Time {
	return l.SortKey
}

// loadListBodies adds the body to each selected item. It reads the stored file
// again, and a body is kept only when the header read with it still gives the
// same item. A file that another reader claimed since the scan is left out.
func loadListBodies(root *fsq.DeliveryRoot, mailboxDir string, validator *headerValidator, items []listItem) ([]listItem, error) {
	loaded := make([]listItem, 0, len(items))
	for _, item := range items {
		name := filepath.Base(item.Path)
		msg, err := format.ReadMessageFileRoot(root, filepath.Join(mailboxDir, name))
		// A replaced root also reports not-exist, so test for it first.
		if errors.Is(err, fsq.ErrDeliveryRootChanged) {
			return nil, err
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = validator.validate(msg.Header)
		}
		if err == nil && !reflect.DeepEqual(newListItem(msg.Header, item.Box, item.Path), item) {
			err = errors.New("header changed while listing")
		}
		if err != nil {
			if err := writeStderr("warning: skipping message %s: cannot read its body: %v\n", name, err); err != nil {
				return nil, err
			}
			continue
		}
		item.Body = &msg.Body
		loaded = append(loaded, item)
	}
	return loaded, nil
}

func warnListSessionMismatch(allowOwnBase bool, root string) error {
	return warnListSessionMismatchFromRoot(allowOwnBase, root, root)
}

// warnListSessionMismatchFromRoot keeps the original root when a caller
// normalizes a session child to its base for inspection.
func warnListSessionMismatchFromRoot(allowOwnBase bool, root, originalRoot string) error {
	pin, pinErr := loadSessionPin()
	if pinErr != nil {
		if GetExitCode(pinErr) != ExitContextMismatch {
			return pinErr
		}
		decision := sessionGuardDecisionForContext(
			sessionguard.KindList,
			sessionguard.ChannelExit5,
			sessionguard.PinInvalid,
			&SessionContextError{Message: pinErr.Error()},
			sessionguard.Flags{},
		)
		if decision.Verdict != sessionguard.WarnContinue {
			return pinErr
		}
		_ = writeStderr("warning: %v\n", pinErr)
		return nil
	}
	mismatch, checkErr := sessionPinMismatchWithPin(root, pin)
	if checkErr != nil {
		if GetExitCode(checkErr) != ExitContextMismatch {
			return checkErr
		}
		decision := sessionGuardDecisionForContext(
			sessionguard.KindList,
			sessionguard.ChannelExit5,
			sessionguard.PinInvalid,
			&SessionContextError{Message: checkErr.Error()},
			sessionguard.Flags{},
		)
		if decision.Verdict != sessionguard.WarnContinue {
			return checkErr
		}
		_ = writeStderr("warning: %v\n", checkErr)
		return nil
	}
	if mismatch == nil {
		return nil
	}
	if isPinnedBaseRootWithPin(root, pin) && sameTreeIdentity(absPath(resolveRoot(originalRoot)), pin.ExpectedRoot) {
		return nil
	}
	if isPinnedBaseRootWithPin(root, pin) {
		if !allowOwnBase || !sameTreeIdentity(absPath(resolveRoot(originalRoot)), pin.BaseRoot) {
			mismatch = &SessionContextError{Message: fmt.Sprintf(
				"session context mismatch: target root %s differs from pinned root %s (AM_SESSION=%q)",
				absPath(resolveRoot(originalRoot)), pin.ExpectedRoot, pin.Session,
			)}
		} else {
			decision := sessionguard.Decide(sessionguard.Input{
				Kind: sessionguard.KindList,
				Pin:  sessionGuardPinStateFor(pin), Relation: sessionguard.TargetOwnPinnedBase,
				Flags: sessionguard.Flags{ExplicitRoot: true},
			})
			if decision.Verdict != sessionguard.Allow {
				return ContextMismatchError("list pinned-base inspection was not authorized")
			}
			return nil
		}
	}
	decision := sessionGuardDecisionForContext(
		sessionguard.KindList,
		sessionguard.ChannelExit5,
		sessionGuardPinStateFor(pin),
		mismatch,
		sessionguard.Flags{},
	)
	if decision.Verdict != sessionguard.WarnContinue {
		return ContextMismatchError("list context warning was not authorized")
	}
	_ = writeStderr("warning: %s\n", mismatch.Error())
	return nil
}

func runList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	newFlag := fs.Bool("new", false, "List messages in inbox/new")
	curFlag := fs.Bool("cur", false, "List messages in inbox/cur")
	limitFlag := fs.Int("limit", 0, "Limit number of messages (0 = no limit)")
	offsetFlag := fs.Int("offset", 0, "Offset into sorted results (0 = start)")
	includeBodyFlag := fs.Bool("include-body", false, "Show the message bodies of the listed page (read-only: claims nothing, writes no receipt)")
	sessionFlag := fs.String("session", "", "Target session under the resolved base root")

	// Filter flags
	priorityFlag := fs.String("priority", "", "Filter by priority (urgent, normal, low)")
	fromFlag := fs.String("from", "", "Filter by sender handle")
	kindFlag := fs.String("kind", "", "Filter by message kind")
	var labelFlags multiStringFlag
	fs.Var(&labelFlags, "label", "Filter by label (can be repeated)")

	usage := usageWithFlags(fs, "amq list --me <agent> [--session <name>] [--new | --cur] [options]",
		"List messages without claiming them.",
		"",
		"--include-body reads the full text of the messages that remain after the filters, --offset",
		"and --limit. JSON items get a \"body\" string; text output shows the body under its row.",
		"The messages stay where they are and no receipt is written; use amq read or amq drain to",
		"claim them. A message that another reader claims during the listing is left out. A message",
		"whose body cannot be read is left out with a warning.",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	legacyInspection := false
	if err != nil {
		legacy := strings.TrimSpace(common.Me)
		if !strings.HasPrefix(legacy, "-") ||
			fsq.ValidateLegacyHandleForInspection(legacy) != nil {
			return UsageError("--me: %v", err)
		}
		me = legacy
		legacyInspection = true
	}
	common.Me = me
	root, routed, err := resolveMailboxRoot(common, *sessionFlag)
	if err != nil {
		if GetExitCode(err) != ExitContextMismatch || *sessionFlag != "" {
			return err
		}
		pin, pinErr := loadSessionPin()
		pinState := sessionGuardPinStateFor(pin)
		if pinErr != nil {
			pinState = sessionguard.PinInvalid
		}
		decision := sessionGuardDecisionForContext(
			sessionguard.KindList,
			sessionguard.ChannelExit5,
			pinState,
			&SessionContextError{Message: err.Error()},
			sessionguard.Flags{},
		)
		if decision.Verdict != sessionguard.WarnContinue {
			return err
		}
		_ = writeStderr("warning: %v\n", err)
		root, routed = absPath(resolveRoot(common.Root)), false
	}
	if !routed && !common.rootExplicit() {
		localRoot, ok, checkErr := cwdLocalMailboxRoot(root)
		if checkErr != nil && GetExitCode(checkErr) != ExitContextMismatch {
			return checkErr
		}
		if checkErr == nil && ok && !sameBaseTree(localRoot, root) {
			pin, pinErr := loadSessionPin()
			pinState := sessionGuardPinStateFor(pin)
			if pinErr != nil {
				pinState = sessionguard.PinInvalid
			}
			decision := sessionGuardDecisionForContext(
				sessionguard.KindList,
				sessionguard.ChannelExit5,
				pinState,
				&SessionContextError{Message: "active root conflicts with initialized repo-local root"},
				sessionguard.Flags{},
			)
			if decision.Verdict != sessionguard.WarnContinue {
				return ContextMismatchError("list context warning was not authorized")
			}
			if err := writeStderr(
				"warning: active root %s conflicts with initialized repo-local root %s detected from cwd; list is read-only and will inspect the active root. Pass explicit --root %s to confirm it, or repin to the repo-local root.\n",
				absPath(resolveRoot(root)),
				localRoot,
				shellQuotePosix(absPath(resolveRoot(root))),
			); err != nil {
				return err
			}
		}
	}
	if !routed {
		if err := warnListSessionMismatch(common.rootExplicit(), root); err != nil {
			return err
		}
	}
	if err := requireMailbox(root, me); err != nil {
		emitSiblingBacklogHintsIfInboxEmpty(root, me)
		return err
	}

	// Validate handle against config.json
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}
	validator, err := newHeaderValidator(root, common.Strict)
	if err != nil {
		return err
	}
	validator.allowLegacyFlagHandles = legacyInspection

	box := "new"
	if *newFlag && *curFlag {
		return UsageError("use only one of --new or --cur")
	}
	if *curFlag {
		box = "cur"
	}
	if *limitFlag < 0 {
		return UsageError("--limit must be >= 0")
	}
	if *offsetFlag < 0 {
		return UsageError("--offset must be >= 0")
	}

	// Validate filter values (allow empty, but reject invalid non-empty values)
	if *priorityFlag != "" && !format.IsValidPriority(*priorityFlag) {
		return UsageError("--priority must be one of: urgent, normal, low")
	}
	if *kindFlag != "" && !format.IsValidKind(*kindFlag) {
		return UsageError("--kind must be one of: %s", format.ValidKindsList())
	}
	if *fromFlag != "" {
		if _, err := normalizeHandle(*fromFlag); err != nil {
			return UsageError("--from: %v", err)
		}
	}

	var dir string
	leaf := fsq.MailboxInboxNew
	if box == "new" {
		dir = fsq.AgentInboxNew(root, common.Me)
	} else {
		dir = fsq.AgentInboxCur(root, common.Me)
		leaf = fsq.MailboxInboxCur
	}
	// With bodies, headers and bodies come from one opened root.
	var bodyRoot *fsq.DeliveryRoot
	mailboxDir := fsq.MailboxRootRelativePath(common.Me, leaf)
	if *includeBodyFlag {
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			return err
		}
		bodyRoot, err = fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			return err
		}
		defer func() { _ = bodyRoot.Close() }()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return NotFoundError("mailbox for %q disappeared while listing %s", common.Me, dir)
		}
		return err
	}

	items := make([]listItem, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
			continue
		}
		path := filepath.Join(dir, name)
		var header format.Header
		if bodyRoot == nil {
			header, err = format.ReadHeaderFile(path)
		} else {
			header, err = format.ReadHeaderFileRoot(bodyRoot, filepath.Join(mailboxDir, name))
			if errors.Is(err, fsq.ErrDeliveryRootChanged) {
				return err
			}
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			if err := writeStderr("warning: skipping corrupt message %s: %v\n", entry.Name(), err); err != nil {
				return err
			}
			continue
		}
		if err := validator.validate(header); err != nil {
			if err := writeStderr("warning: skipping invalid message %s: %v\n", entry.Name(), err); err != nil {
				return err
			}
			continue
		}
		items = append(items, newListItem(header, box, path))
	}

	// Apply filters
	filterOpts := FilterOptions{
		Priority: *priorityFlag,
		From:     *fromFlag,
		Kind:     *kindFlag,
		Labels:   labelFlags,
	}
	items = FilterMessages(items, filterOpts)

	format.SortByTimestamp(items)

	if *offsetFlag > 0 {
		if *offsetFlag >= len(items) {
			items = []listItem{}
		} else {
			items = items[*offsetFlag:]
		}
	}
	if *limitFlag > 0 && len(items) > *limitFlag {
		items = items[:*limitFlag]
	}
	if bodyRoot != nil {
		items, err = loadListBodies(bodyRoot, mailboxDir, validator, items)
		if err != nil {
			return err
		}
	}

	if len(items) == 0 && box == "new" {
		emitSiblingBacklogHintsIfInboxEmpty(root, common.Me)
	}
	if common.JSON {
		return writeJSON(os.Stdout, items)
	}

	if len(items) == 0 {
		if err := writeStdoutLine("No messages."); err != nil {
			return err
		}
		return nil
	}
	for _, item := range items {
		subject := item.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		priority := item.Priority
		if priority == "" {
			priority = "-"
		}
		if err := writeStdout("%s  %-6s  %s  %s  %s\n", item.Created, priority, item.From, item.ID, strings.TrimSpace(subject)); err != nil {
			return err
		}
		if item.Body == nil || *item.Body == "" {
			continue
		}
		body := *item.Body
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		if err := writeStdout("%s", body); err != nil {
			return err
		}
	}
	return nil
}
