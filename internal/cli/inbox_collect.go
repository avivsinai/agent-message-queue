package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

var claimInboxNewToCur = fsq.MoveNewToCur

const receiptSenderUnavailableDetail = "sender unavailable because message metadata could not be parsed"

// drainInboxItems claims inbox/new messages before parsing them, then emits
// output items and receipts only for messages this process actually claimed.
func drainInboxItems(deliveryRoot *fsq.DeliveryRoot, root, me string, includeBody bool, limit int, validator *headerValidator) ([]inboxItem, error) {
	return drainInboxItemsWithClaimHook(deliveryRoot, root, me, includeBody, limit, validator, nil)
}

func drainInboxItemsWithClaimHook(
	deliveryRoot *fsq.DeliveryRoot,
	root, me string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	afterClaim func(string) error,
) ([]inboxItem, error) {
	var items []inboxItem
	// Each batch is one admitted unit. On a closed gate the batch refuses
	// before its first effect.
	admission, err := admitZapGate(root)
	if err != nil {
		return nil, err
	}
	defer admission.Release()
	err = deliveryRoot.WithPinnedBatch(func(batch *fsq.DeliveryRoot) error {
		var err error
		items, err = drainInboxItemsPinned(batch, root, me, includeBody, limit, validator, afterClaim)
		return err
	})
	return items, auditInboxBatch(deliveryRoot, items, err)
}

// drainInboxItemsPinned first delivers due follow-up notices, so this batch
// shows them, and writes receipts that earlier claims still owe, then claims
// new messages. Repair never returns items, so an already claimed message is
// not delivered twice.
func drainInboxItemsPinned(
	deliveryRoot *fsq.DeliveryRoot,
	root, me string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	afterClaim func(string) error,
) ([]inboxItem, error) {
	promoteFollowUps(deliveryRoot, me)
	repairErr := receipt.RepairPending(deliveryRoot, me)
	items, err := claimInboxItemsPinned(deliveryRoot, root, me, includeBody, limit, validator, afterClaim)
	return items, joinOutcomeErr(err, repairErr)
}

// joinOutcomeErr adds a later failure without wrapping a lone primary error,
// so callers that classify the primary error still see it unchanged.
// auditInboxBatch reports a batch whose root moved into a session archive; a
// pinned batch root does not check its path. Other root changes pass.
func auditInboxBatch(root *fsq.DeliveryRoot, items []inboxItem, err error) error {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	var archived *instruction.DeliveredToArchiveError
	if auditErr := instruction.CheckDelivery(root, strings.Join(ids, ",")); errors.As(auditErr, &archived) {
		return joinOutcomeErr(err, auditErr)
	}
	return err
}

func joinOutcomeErr(primary, later error) error {
	if later == nil {
		return primary
	}
	if primary == nil {
		return later
	}
	return errors.Join(primary, later)
}

func claimInboxItemsPinned(
	deliveryRoot *fsq.DeliveryRoot,
	root, me string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	afterClaim func(string) error,
) ([]inboxItem, error) {
	filenames, err := collectInboxFilenames(deliveryRoot, me)
	if err != nil {
		return nil, err
	}
	return claimInboxFilesPinned(deliveryRoot, root, me, filenames, includeBody, limit, validator, afterClaim)
}

// claimInboxFilesPinned claims the named inbox/new files in the given order,
// up to limit (0 = all), and returns them in timestamp order.
func claimInboxFilesPinned(
	deliveryRoot *fsq.DeliveryRoot,
	root, me string,
	filenames []string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	afterClaim func(string) error,
) ([]inboxItem, error) {
	if validator == nil {
		validator = &headerValidator{}
	}

	// A receipt that fails to write is parked and owed; it never stops the
	// batch, so a receipts fault cannot ration mail. Every return reports the
	// owed receipts so the command still fails.
	items := make([]inboxItem, 0, len(filenames))
	var receiptErrs []error
	finish := func(err error) ([]inboxItem, error) {
		return finishInboxBatch(items, joinOutcomeErr(err, errors.Join(receiptErrs...)))
	}
	for _, filename := range filenames {
		if limit > 0 && len(items) >= limit {
			break
		}
		claimErr := claimInboxNewToCur(deliveryRoot, me, filename)
		var committedClaim *fsq.CommittedDurabilityError
		claimCommitted := errors.As(claimErr, &committedClaim)
		if claimErr != nil && !claimCommitted {
			if os.IsNotExist(claimErr) {
				exists, checkErr := claimMailboxDirsExist(deliveryRoot, me)
				if checkErr != nil {
					return finish(checkErr)
				}
				if exists {
					continue
				}
				return finish(NotFoundError("mailbox for %q disappeared while claiming %s at root %s", me, filename, root))
			}
			return finish(claimErr)
		}
		if afterClaim != nil {
			if err := afterClaim(filename); err != nil {
				items = append(items, failedClaimedInboxItem(filename, "processing_error", err))
				if claimCommitted {
					return finish(errors.Join(claimErr, err))
				}
				return finish(err)
			}
		}

		item, err := readInboxItem(
			deliveryRoot,
			filepath.Join(fsq.MailboxRootRelativePath(me, fsq.MailboxInboxCur), filename),
			filename,
			includeBody,
			validator,
		)
		if err != nil {
			// The claim already committed. Preserve that outcome in the batch
			// instead of returning an error that would hide this and all earlier
			// claimed messages from the caller. The existing parse-failure path
			// attempts DLQ placement and reports the retained claim if that
			// placement cannot read the artifact either.
			item.ParseError = err.Error()
			item.FailureReason = "parse_error"
		}

		// Move parse errors to DLQ instead of cur
		if item.ParseError != "" {
			reason := item.FailureReason
			if reason == "" {
				reason = "parse_error"
			}
			var dlqPath string
			var dlqErr error
			if claimCommitted {
				dlqPath, dlqErr = fsq.MoveClaimedCurToDLQ(
					deliveryRoot,
					me,
					item.Filename,
					item.ID,
					reason,
					item.ParseError,
					claimErr,
				)
			} else {
				dlqPath, dlqErr = fsq.MoveCurToDLQ(
					deliveryRoot,
					me,
					item.Filename,
					item.ID,
					reason,
					item.ParseError,
				)
			}
			if dlqErr == nil {
				item.MovedToDLQ = true
				if err := emitReceipt(deliveryRoot, me, &item, receipt.StageDLQ, item.ParseError); err != nil {
					receiptErrs = append(receiptErrs, err)
				}
				items = append(items, item)
				continue
			} else {
				var partial *fsq.DLQTransitionError
				var committed *fsq.CommittedDurabilityError
				switch {
				case errors.As(dlqErr, &partial):
					// The DLQ envelope is visible but the claimed source remains
					// in cur. Surface the item before returning a typed error so
					// callers cannot mistake the duplicate state for completion.
					items = append(items, item)
					return finish(dlqErr)
				case dlqPath != "" && errors.As(dlqErr, &committed):
					// The source transition completed, but its durability is
					// indeterminate. Report the completed logical outcome and
					// still fail the command so operators do not retry blindly.
					item.MovedToDLQ = true
					if err := emitReceipt(deliveryRoot, me, &item, receipt.StageDLQ, item.ParseError); err != nil {
						receiptErrs = append(receiptErrs, err)
					}
					items = append(items, item)
					return finish(dlqErr)
				default:
					// No DLQ envelope is visible and the claimed source remains
					// in cur. Preserve the item, but fail the batch instead of
					// reducing a transport failure to a warning-only success.
					items = append(items, item)
					return finish(dlqErr)
				}
			}
		}

		item.MovedToCur = true
		if err := emitReceipt(deliveryRoot, me, &item, receipt.StageDrained, ""); err != nil {
			receiptErrs = append(receiptErrs, err)
		}
		items = append(items, item)
		if claimCommitted {
			return finish(claimErr)
		}
	}

	return finish(nil)
}

func finishInboxBatch(items []inboxItem, err error) ([]inboxItem, error) {
	format.SortByTimestamp(items)
	return items, err
}

func failedClaimedInboxItem(filename, reason string, err error) inboxItem {
	return inboxItem{
		ID:            strings.TrimSuffix(filename, ".md"),
		Filename:      filename,
		ParseError:    err.Error(),
		FailureReason: reason,
	}
}

func claimMailboxDirsExist(root *fsq.DeliveryRoot, me string) (bool, error) {
	for _, dir := range []string{fsq.MailboxRootRelativePath(me, fsq.MailboxInboxNew), fsq.MailboxRootRelativePath(me, fsq.MailboxInboxCur)} {
		info, err := root.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return false, nil
			}
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return true, nil
}

// emitReceipt records the receipt for an outcome that already committed. A
// non-nil error means the outcome stands but its receipt is still owed.
func emitReceipt(root *fsq.DeliveryRoot, consumer string, item *inboxItem, stage, detail string) error {
	sender := ""
	if _, _, ok := splitPeerFrom(item.From); ok {
		sender = strings.TrimSpace(item.From)
	} else if strings.TrimSpace(item.From) != "" {
		var err error
		sender, err = normalizeHandle(item.From)
		if err != nil {
			sender = ""
			_ = writeStderr("warning: receipt sender normalization failed for %q: %v\n", item.From, err)
		}
	} else if stage == receipt.StageDLQ {
		if strings.TrimSpace(detail) == "" {
			detail = receiptSenderUnavailableDetail
		} else {
			detail += "; " + receiptSenderUnavailableDetail
		}
	}

	r := receipt.New(item.ID, item.Thread, sender, consumer, stage, detail)
	if err := receipt.EmitOwed(root, r); err != nil {
		return fmt.Errorf("%s receipt for %s: %w", stage, item.ID, err)
	}
	return nil
}

func collectInboxItems(
	deliveryRoot *fsq.DeliveryRoot,
	me string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	revalidateContext func() error,
) ([]inboxItem, error) {
	var items []inboxItem
	err := deliveryRoot.WithPinnedBatch(func(batch *fsq.DeliveryRoot) error {
		var err error
		items, err = collectInboxItemsPinned(batch, me, includeBody, limit, validator, revalidateContext)
		return err
	})
	return items, auditInboxBatch(deliveryRoot, items, err)
}

func collectInboxItemsPinned(
	deliveryRoot *fsq.DeliveryRoot,
	me string,
	includeBody bool,
	limit int,
	validator *headerValidator,
	revalidateContext func() error,
) ([]inboxItem, error) {
	filenames, err := collectInboxFilenames(deliveryRoot, me)
	if err != nil {
		return nil, err
	}

	if validator == nil {
		validator = &headerValidator{}
	}

	items := make([]inboxItem, 0, len(filenames))
	for _, filename := range filenames {
		if revalidateContext != nil {
			if err := revalidateContext(); err != nil {
				return nil, err
			}
		}
		item, err := readInboxItem(
			deliveryRoot,
			filepath.Join(fsq.MailboxRootRelativePath(me, fsq.MailboxInboxNew), filename),
			filename,
			includeBody,
			validator,
		)
		if err != nil {
			// Another consumer may claim the message after this peek enumerates
			// inbox/new. That is a normal race, not a monitor failure.
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		items = append(items, item)
	}

	format.SortByTimestamp(items)

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}

	return items, nil
}

func collectInboxFilenames(root *fsq.DeliveryRoot, me string) ([]string, error) {
	entries, err := root.ReadDir(fsq.MailboxRootRelativePath(me, fsq.MailboxInboxNew))
	if err != nil {
		return nil, err
	}

	filenames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		filename := entry.Name()
		// Skip dotfiles (like .DS_Store) and non-.md files
		if strings.HasPrefix(filename, ".") || !strings.HasSuffix(filename, ".md") {
			continue
		}
		filenames = append(filenames, filename)
	}
	sort.Strings(filenames)
	return filenames, nil
}

func readInboxItem(
	root *fsq.DeliveryRoot,
	path, filename string,
	includeBody bool,
	validator *headerValidator,
) (inboxItem, error) {
	baseID := strings.TrimSuffix(filename, ".md")
	item := inboxItem{
		ID:       baseID, // fallback to filename base if parse fails
		Filename: filename,
	}

	// Try to parse the message
	var header format.Header
	var body string
	var parseErr error

	if includeBody {
		info, err := root.Stat(path)
		if err != nil {
			return item, err
		}
		if info.Size() > format.MaxMessageSize {
			parseErr = fmt.Errorf("%w: %d bytes", format.ErrMessageTooLarge, info.Size())
		} else if data, err := root.ReadRegularNoFollow(path); err != nil {
			return item, err
		} else if len(data) > format.MaxMessageSize {
			parseErr = fmt.Errorf("%w: %d bytes", format.ErrMessageTooLarge, len(data))
		} else if msg, err := format.ParseMessage(data); err != nil {
			parseErr = err
		} else {
			header = msg.Header
			body = msg.Body
		}
	} else {
		file, _, err := root.OpenRegularNoFollow(path)
		if err != nil {
			return item, err
		}
		header, parseErr = format.ReadHeader(file)
		if err := file.Close(); err != nil && parseErr == nil {
			return item, err
		}
	}

	if parseErr != nil {
		item.ParseError = parseErr.Error()
		item.FailureReason = "parse_error"
		// Still move corrupt message to DLQ to avoid reprocessing.
	} else if err := validator.validate(header); err != nil {
		item.From = header.From
		item.Thread = header.Thread
		item.ParseError = "invalid header: " + err.Error()
		item.FailureReason = "invalid_header"
		if safeID, ok := safeHeaderID(header.ID); ok {
			item.ID = safeID
		}
	} else {
		item.ID = header.ID
		item.From = header.From
		item.To = header.To
		item.Thread = header.Thread
		item.Subject = header.Subject
		item.Created = header.Created
		item.Notify = header.Notify
		item.Priority = header.Priority
		item.Kind = header.Kind
		item.Labels = header.Labels
		item.Context = header.Context
		item.ContextError = header.ContextError
		item.FromProject = header.FromProject
		item.ReplyProject = header.ReplyProject
		item.ReplyBy = header.ReplyBy
		item.NewsBy = header.NewsBy
		item.Refs = header.Refs
		item.Passive = !wakeEligible(header)
		if slices.Contains(thread.OpenerKinds, header.Kind) {
			recipe := completionRecipe(header.Kind)
			item.Completion = &recipe
		}
		if includeBody {
			item.Body = body
		}
		if ts, err := time.Parse(time.RFC3339Nano, header.Created); err == nil {
			item.SortKey = ts
		}
	}

	return item, nil
}
